package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
)

const (
	defaultAlicePort = 9875
	maxFrameSize     = 2 << 20
	stateIdle        = 0
	stateListening   = 1
	stateBusy        = 3
	stateCancelled   = 6
	announceTrack    = "announce-track"
)

var stationAliases = map[string]string{
	"nightride": "nightride", "night ride": "nightride", "найтрайд": "nightride", "найт райд": "nightride",
	"chillsynth": "chillsynth", "chill synth": "chillsynth", "чиллсинт": "chillsynth", "чилл синт": "chillsynth",
	"чилсинт": "chillsynth", "чил синт": "chillsynth",
	"datawave": "datawave", "data wave": "datawave", "дата вейв": "datawave", "датавейв": "datawave", "дейта вейв": "datawave",
	"spacesynth": "spacesynth", "space synth": "spacesynth", "спейссинт": "spacesynth", "спейс синт": "spacesynth",
	"darksynth": "darksynth", "dark synth": "darksynth", "дарксинт": "darksynth", "дарк синт": "darksynth",
	"darkseed": "darksynth", "dark seed": "darksynth",
	"horrorsynth": "horrorsynth", "horror synth": "horrorsynth", "хоррорсинт": "horrorsynth", "хоррор синт": "horrorsynth",
	"хорорсинт": "horrorsynth", "хорор синт": "horrorsynth",
	"horror sint": "horrorsynth", "horror sintt": "horrorsynth",
}

func normalize(text string) string {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	return strings.TrimPrefix(strings.Join(words, " "), "алиса ")
}

// The transcript is matched against fixed commands before taking any action.
func voiceAction(phrase string, active bool) string {
	switch phrase {
	case "что играет", "что сейчас играет", "что за трек", "какой трек", "какой трек играет",
		"какой сейчас трек", "какой трек сейчас играет", "как называется трек", "что за песня",
		"назови трек", "назови текущий трек":
		if active {
			return announceTrack
		}
		return ""
	case "стоп", "остановись", "стоп радио", "выключи радио", "останови радио",
		"выключи найтрайд", "выключи радио найтрайд":
		if active {
			return "stop"
		}
		return ""
	}
	verb, name, _ := strings.Cut(phrase, " ")
	if verb != "включи" && verb != "поставь" {
		return ""
	}
	name = strings.TrimPrefix(name, "радио ")
	name = strings.TrimSuffix(strings.TrimSuffix(name, " фм"), " fm")
	// ASR can join or split the letters and syllables in EBSM.
	switch strings.ReplaceAll(name, " ", "") {
	case "ebsm", "bsm", "ibsm", "ebsem", "ibsem", "eebeeesem", "bodysynth", "bodysint", "bodysintt", "бодисинт",
		"ебсм", "эбсм", "ибсм", "ебсэм", "эбсэм", "ибсэм",
		"ебэсэм", "эбэсэм", "ибэсэм", "ибисэм", "ибисм",
		"ебиэсэм", "эбиэсэм", "ибиэсэм", "ибиесэм", "ибиэсм":
		return "ebsm"
	}
	return stationAliases[name]
}

// Quasar uses a little-endian length prefix followed by a protobuf message.
// Event fields and CancelDialog are based on ytm-alice's source/ipc.go.
type field struct {
	number uint64
	data   []byte
}

func decodeFields(raw []byte) (map[uint64]field, error) {
	fields := make(map[uint64]field)
	for len(raw) > 0 {
		key, size := binary.Uvarint(raw)
		if size <= 0 || key>>3 == 0 {
			return nil, errors.New("invalid protobuf key")
		}
		raw = raw[size:]
		var value field
		switch key & 7 {
		case 0:
			value.number, size = binary.Uvarint(raw)
			if size <= 0 {
				return nil, errors.New("invalid protobuf integer")
			}
		case 1:
			size = 8
		case 2:
			count, width := binary.Uvarint(raw)
			if width <= 0 || count > uint64(len(raw)-width) {
				return nil, errors.New("invalid protobuf length")
			}
			size = width + int(count)
			value.data = raw[width:size]
		case 5:
			size = 4
		default:
			return nil, errors.New("unsupported protobuf wire type")
		}
		if size > len(raw) {
			return nil, io.ErrUnexpectedEOF
		}
		fields[key>>3] = value
		raw = raw[size:]
	}
	return fields, nil
}

type aliceEvent struct {
	state     uint64
	text      string
	requestID string
	final     bool
}

func decodeEvent(raw []byte) (aliceEvent, bool) {
	envelope, err := decodeFields(raw)
	if err != nil {
		return aliceEvent{}, false
	}
	body := envelope[3].data
	if envelope[253].number == 3 {
		body = envelope[252].data
	}
	fields, err := decodeFields(body)
	if err != nil || body == nil {
		return aliceEvent{}, false
	}
	recognition, _ := decodeFields(fields[15].data)
	text := string(fields[2].data)
	final := recognition[2].number == 1 && recognition[4].number == 1 &&
		string(recognition[1].data) == text
	source, _ := decodeFields(fields[10].data)
	if string(source[6].data) == "command" && recognition[2].number != 0 {
		text = string(recognition[1].data)
	}
	return aliceEvent{fields[1].number, text, string(fields[7].data), final}, true
}

func readFrame(r io.Reader) ([]byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	size := binary.LittleEndian.Uint32(header[:])
	if size == 0 || size > maxFrameSize {
		return nil, errors.New("invalid Alice IPC frame size")
	}
	payload := make([]byte, size)
	_, err := io.ReadFull(r, payload)
	return payload, err
}

func cancelDialog(c net.Conn) error {
	// Field 252 carries AliceCapability and its CancelDialog request; 253 is the message type.
	const cancel = "\xe2\x0f\x15\x3a\x0fAliceCapability\x42\x02\x08\x03\xe8\x0f\xd2\x01"
	return sendAliceMessage(c, []byte(cancel))
}

func sendAliceMessage(c net.Conn, payload []byte) error {
	frame := binary.LittleEndian.AppendUint32(nil, uint32(len(payload)))
	if err := c.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		return err
	}
	_, err := io.Copy(c, bytes.NewReader(append(frame, payload...)))
	return err
}

type playback interface {
	active() bool
	start(string) error
	stop() error
	setAliceIdle(bool)
	announce(context.Context, func(string) error) error
}

type radioPlayer struct {
	script     string
	station    string
	command    *exec.Cmd
	done       chan struct{}
	ring       *plumRing
	clock      *trackClock
	clockLease *clockLease
	aliceIdle  atomic.Bool
	metadata   string
	timeline   *trackTimeline
}

func (p *radioPlayer) setAliceIdle(idle bool) { p.aliceIdle.Store(idle) }

func (p *radioPlayer) active() bool {
	if p.command == nil {
		return false
	}
	select {
	case <-p.done:
		p.command = nil
		return false
	default:
		return true
	}
}

func (p *radioPlayer) stop() error {
	if !p.active() {
		return nil
	}
	if err := p.command.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	select {
	case <-p.done:
		p.command = nil
		return nil
	case <-time.After(12 * time.Second):
		return errors.New("radio player did not stop")
	}
}

func (p *radioPlayer) start(station string) error {
	return p.play(station, &trackTimeline{})
}

func (p *radioPlayer) play(station string, timeline *trackTimeline) error {
	if p.active() && p.station == station {
		return nil
	}
	clockOwned := p.clockLease != nil
	if clockOwned {
		if err := p.clockLease.acquire(); err != nil {
			log.Printf("hide native clock: %v", err)
		}
		defer func() {
			if clockOwned {
				p.releaseClock()
			}
		}()
	}
	if err := p.stop(); err != nil {
		return err
	}
	cmd := exec.Command("/bin/sh", p.script, station)
	stopWithParent(cmd)
	cmd.Env = append(os.Environ(), "NIGHTRIDE_WAIT_AUDIO=1")
	var pcm, tap *os.File
	if p.ring != nil {
		var err error
		pcm, tap, err = os.Pipe()
		if err != nil {
			log.Printf("equalizer audio tap: %v", err)
		} else {
			cmd.ExtraFiles = []*os.File{tap}
			cmd.Env = append(cmd.Env, "NIGHTRIDE_EQUALIZER_FD=3")
			defer tap.Close()
		}
	}
	if err := cmd.Start(); err != nil {
		if pcm != nil {
			pcm.Close()
		}
		return err
	}
	var equalizerDone chan struct{}
	if pcm != nil {
		equalizerDone = make(chan struct{})
		go func() {
			defer close(equalizerDone)
			runEqualizer(pcm, p.ring, p.aliceIdle.Load, station)
		}()
	}
	var clockDone chan struct{}
	ctx, stopObservers := context.WithCancel(context.Background())
	var metadataDone chan struct{}
	if p.metadata != "" {
		metadataDone = make(chan struct{})
		go func() {
			defer close(metadataDone)
			timeline.follow(ctx, p.metadata, station)
		}()
	}
	if p.clock != nil {
		clockDone = make(chan struct{})
		go func() {
			defer close(clockDone)
			p.clock.run(ctx, timeline, cmd.Process.Pid, p.aliceIdle.Load)
		}()
	}
	done := make(chan struct{})
	p.command, p.done, p.station = cmd, done, station
	p.timeline = timeline
	clockOwned = false
	go func() {
		defer close(done)
		if err := cmd.Wait(); err != nil && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() != 143 {
			log.Printf("player %s: %v", station, err)
		}
		stopObservers()
		if clockDone != nil {
			<-clockDone
		}
		if metadataDone != nil {
			<-metadataDone
		}
		if pcm != nil {
			pcm.Close()
			<-equalizerDone
		}
		p.releaseClock()
	}()
	return nil
}

func (p *radioPlayer) announce(ctx context.Context, speak func(string) error) error {
	if !p.active() {
		return nil
	}
	station := p.station
	timeline := p.timeline
	text := trackAnnouncement(timeline.audible(time.Now()))
	if p.clockLease != nil {
		// Hold the clock setting while giving the speaker back to Quasar.
		if err := p.clockLease.acquire(); err != nil {
			log.Printf("hide native clock: %v", err)
		}
		defer p.releaseClock()
	}
	if err := p.stop(); err != nil {
		return err
	}
	speechErr := speak(text)
	if ctx.Err() != nil {
		return speechErr
	}
	return errors.Join(speechErr, p.play(station, timeline))
}

func (p *radioPlayer) releaseClock() {
	if p.clockLease != nil {
		if err := p.clockLease.release(); err != nil {
			log.Printf("restore native clock: %v", err)
		}
	}
}

type recentRequests struct {
	ids      []string
	action   string
	id       string
	received time.Time
}

func (r *recentRequests) duplicate(id, action string) bool {
	return (id != "" && slices.Contains(r.ids, id)) ||
		((id == "" || r.id == "") && action == r.action && time.Since(r.received) < 3*time.Second)
}

func (r *recentRequests) remember(id, action string) {
	r.id, r.action, r.received = id, action, time.Now()
	if id != "" {
		r.ids = append(r.ids, id)
		if len(r.ids) > 64 {
			r.ids = r.ids[1:]
		}
	}
}

func handleVoice(ctx context.Context, c net.Conn, player playback, recent *recentRequests) error {
	unregister := context.AfterFunc(ctx, func() { c.Close() })
	defer unregister()
	defer player.setAliceIdle(false)
	pending := ""
	for {
		raw, err := readFrame(c)
		if err != nil {
			if pending != "" {
				return fmt.Errorf("Alice did not return to idle for %s: %w", pending, err)
			}
			return err
		}
		event, ok := decodeEvent(raw)
		if !ok {
			continue
		}
		player.setAliceIdle(event.state == stateIdle)
		if (event.state == stateIdle || event.state == stateCancelled) && pending != "" {
			c.SetReadDeadline(time.Time{})
			if pending == announceTrack {
				if err := player.announce(ctx, func(text string) error { return speakOnStation(ctx, c, text) }); err != nil {
					log.Printf("announce track: %v", err)
				} else {
					log.Print("announced track")
				}
			} else if err := player.start(pending); err != nil {
				log.Printf("start %s: %v", pending, err)
			} else {
				log.Printf("requested %s", pending)
			}
			pending = ""
			continue
		}
		if event.state != stateBusy && !(event.state == stateListening && event.final) {
			continue
		}
		action := voiceAction(normalize(event.text), player.active() || pending != "")
		if action == "" || (action == announceTrack && !player.active()) || recent.duplicate(event.requestID, action) {
			continue
		}
		if err := cancelDialog(c); err != nil {
			return fmt.Errorf("cancel Alice dialog: %w", err)
		}
		recent.remember(event.requestID, action)
		if action == "stop" {
			pending = ""
			c.SetReadDeadline(time.Time{})
			if err := player.stop(); err != nil {
				log.Printf("stop: %v", err)
			}
		} else {
			pending = action
			c.SetReadDeadline(time.Now().Add(3 * time.Second))
		}
	}
}

func serve(ctx context.Context, addr string, player playback) {
	recent := &recentRequests{}
	for ctx.Err() == nil {
		c, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", addr)
		if err == nil {
			err = handleVoice(ctx, c, player, recent)
			c.Close()
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("Alice IPC: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func alicePort(config string) int {
	var value struct {
		Alice struct {
			Port int `json:"port"`
		} `json:"aliced"`
	}
	if data, err := os.ReadFile(config); err == nil && json.Unmarshal(data, &value) == nil &&
		value.Alice.Port > 0 && value.Alice.Port <= 65535 {
		return value.Alice.Port
	}
	return defaultAlicePort
}

func main() {
	port := flag.Int("port", 0, "Alice IPC port override (loopback only)")
	script := flag.String("player", "", "path to the radio player shell script")
	recoverClock := flag.Bool("restore-clock", false, "restore a pending native clock setting")
	flag.Parse()
	if flag.NArg() != 0 || *port < 0 || *port > 65535 {
		flag.Usage()
		os.Exit(2)
	}
	if *port == 0 {
		*port = alicePort("/system/vendor/quasar/quasar.cfg")
	}
	executable, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	directory := filepath.Dir(executable)
	clockLease := newClockLease(directory)
	if *recoverClock {
		if err := clockLease.recover(); err != nil {
			log.Fatalf("restore native clock: %v", err)
		}
		return
	}
	if *script == "" {
		*script = filepath.Join(directory, "nightride-radio.sh")
	}
	if stat, err := os.Stat(*script); err != nil || !stat.Mode().IsRegular() {
		log.Fatalf("radio player script is unavailable: %s", *script)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	player := &radioPlayer{script: *script, metadata: metadataURL}
	if os.Getenv("NIGHTRIDE_TRACK_CLOCK") != "0" {
		player.clock = openTrackClock("/sys/class/leds")
	}
	if player.clock != nil {
		player.clockLease = clockLease
	}
	if os.Getenv("NIGHTRIDE_EQUALIZER") != "0" {
		ring, err := newPlumRing("/sys/class/leds", "/sys/kernel/debug/gpio")
		if err == nil {
			player.ring = ring
		} else {
			log.Printf("equalizer unavailable: %v", err)
		}
	}
	serve(ctx, net.JoinHostPort("127.0.0.1", strconv.Itoa(*port)), player)
	if err := player.stop(); err != nil {
		log.Fatal(err)
	}
}
