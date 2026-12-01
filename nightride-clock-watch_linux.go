package main

import (
	"encoding/binary"
	"os"
	"os/exec"
	"syscall"
)

func stopWithParent(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}

func watchClockWrites(paths [30]string) (<-chan uint32, func(), error) {
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		return nil, nil, err
	}
	indexes := make(map[uint32]int, len(paths))
	for i, path := range paths {
		watch, err := syscall.InotifyAddWatch(fd, path, syscall.IN_MODIFY)
		if err != nil {
			syscall.Close(fd)
			return nil, nil, err
		}
		indexes[uint32(watch)] = i
	}
	file := os.NewFile(uintptr(fd), "clock brightness changes")
	events := make(chan uint32, 1)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		defer close(events)
		var buffer [4096]byte
		for {
			n, err := file.Read(buffer[:])
			if err != nil {
				return
			}
			var changed uint32
			for data := buffer[:n]; len(data) >= syscall.SizeofInotifyEvent; {
				watch := binary.NativeEndian.Uint32(data)
				mask := binary.NativeEndian.Uint32(data[4:])
				if index, ok := indexes[watch]; ok && mask&syscall.IN_MODIFY != 0 {
					changed |= 1 << index
				}
				if mask&syscall.IN_Q_OVERFLOW != 0 {
					changed = 1<<len(paths) - 1
				}
				size := syscall.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(data[12:]))
				if size > len(data) {
					break
				}
				data = data[size:]
			}
			if changed == 0 {
				continue
			}
			select {
			case pending := <-events:
				changed |= pending
			default:
			}
			events <- changed
		}
	}()
	return events, func() {
		file.Close()
		<-stopped
	}, nil
}
