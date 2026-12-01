//go:build !linux

package main

import "os/exec"

func stopWithParent(*exec.Cmd) {}

func watchClockWrites([30]string) (<-chan uint32, func(), error) {
	return nil, nil, nil
}
