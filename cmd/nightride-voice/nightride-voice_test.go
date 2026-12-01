package main

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestVoiceAction(t *testing.T) {
	for _, test := range []struct {
		phrase string
		active bool
		want   string
	}{
		{"АЛИСА, включи радио Найт-Райд!", false, "nightride"},
		{"включи радио CHILLSYNTH FM", false, "chillsynth"},
		{"поставь радио дата вейв", false, "datawave"},
		{"включи спейс синт", false, "spacesynth"},
		{"включи радио дарксинт", false, "darksynth"},
		{"Включи darkseed", false, "darksynth"},
		{"Алиса, поставь радио Dark Seed", false, "darksynth"},
		{"включи игру Dark Seed", false, ""},
		{"включи радио хорорсинт", false, "horrorsynth"},
		{"включи horror sintt", false, "horrorsynth"},
		{"поставь радио Horror Sint", false, "horrorsynth"},
		{"Алиса, включи радио И Би Эс Эм!", false, "ebsm"},
		{"включи радио E. B. S. M. FM", false, "ebsm"},
		{"включи радио EBSEM", false, "ebsm"},
		{"Включи ibsm", false, "ebsm"},
		{"Включи bsm", false, "ebsm"},
		{"поставь радио I B S M", false, "ebsm"},
		{"поставь э би эс-эм", false, "ebsm"},
		{"включи е б эс эм", false, "ebsm"},
		{"включи радио е б с м", false, "ebsm"},
		{"включи радио ебсэм", false, "ebsm"},
		{"включи радио ибисэм", false, "ebsm"},
		{"включи радио э б с м", false, "ebsm"},
		{"включи радио body synth", false, "ebsm"},
		{"Включи body sintt", false, "ebsm"},
		{"поставь радио Body Sint FM", false, "ebsm"},
		{"включи радио боди-синт", false, "ebsm"},
		{"включи IBM", false, ""},
		{"включи песню боди синт", false, ""},
		{"включи радио ебсэм и свет", true, ""},
		{"алиса, стоп", true, "stop"},
		{"выключи радио", false, ""},
		{"выключи радио", true, "stop"},
		{"Алиса, что сейчас играет?", true, announceTrack},
		{"Алиса, какой трек играет?", false, ""},
		{"назови текущий трек", true, announceTrack},
		{"включи ролик про радио найтрайд", true, ""},
		{"включи радио найтрайд и свет", false, ""},
		{"включи свет", true, ""},
	} {
		if got := voiceAction(normalize(test.phrase), test.active); got != test.want {
			t.Errorf("%q (active=%t): got %q, want %q", test.phrase, test.active, got, test.want)
		}
	}
}

// Assemble test notifications independently of the production decoder.
func integer(id, value uint64) []byte {
	return binary.AppendUvarint(binary.AppendUvarint(nil, id<<3), value)
}

func message(id uint64, body []byte) []byte {
	key := binary.AppendUvarint(nil, id<<3|2)
	return append(binary.AppendUvarint(key, uint64(len(body))), body...)
}

func sendEvent(t *testing.T, c net.Conn, state uint64, text, id string, final, legacy bool) {
	t.Helper()
	body := append(integer(1, state), message(2, []byte(text))...)
	body = append(body, message(7, []byte(id))...)
	if final {
		rec := append(message(1, []byte(text)), integer(2, 1)...)
		rec = append(rec, integer(4, 1)...)
		body = append(body, message(15, rec)...)
	}
	frame := message(3, body)
	if !legacy {
		frame = append(message(252, body), integer(253, 3)...)
	}
	if _, err := c.Write(append(binary.LittleEndian.AppendUint32(nil, uint32(len(frame))), frame...)); err != nil {
		t.Fatal(err)
	}
}

func expectCancel(t *testing.T, c net.Conn) {
	t.Helper()
	frame, err := readFrame(c)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := decodeFields(frame)
	if err != nil {
		t.Fatal(err)
	}
	capability, err := decodeFields(envelope[252].data)
	if err != nil {
		t.Fatal(err)
	}
	if envelope[253].number != 210 || string(capability[7].data) != "AliceCapability" ||
		string(capability[8].data) != "\x08\x03" {
		t.Fatalf("unexpected cancel frame: %x", frame)
	}
}

func testConnection(t *testing.T, player playback) net.Conn {
	t.Helper()
	c, server := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer server.Close()
		handleVoice(ctx, server, player, &recentRequests{})
	}()
	t.Cleanup(func() {
		cancel()
		c.Close()
		<-done
	})
	c.SetDeadline(time.Now().Add(8 * time.Second))
	return c
}

type recordedPlayer struct {
	station string
	events  chan string
}

func (p *recordedPlayer) active() bool      { return p.station != "" }
func (p *recordedPlayer) setAliceIdle(bool) {}
func (p *recordedPlayer) announce(context.Context, func(string) error) error {
	p.events <- announceTrack
	return nil
}
func (p *recordedPlayer) start(station string) error {
	p.station = station
	p.events <- station
	return nil
}
func (p *recordedPlayer) stop() error {
	p.station = ""
	p.events <- "stop"
	return nil
}

func expectPlayerEvent(t *testing.T, events chan string, want string) {
	t.Helper()
	select {
	case got := <-events:
		if got != want {
			t.Fatalf("got action %q; want %q", got, want)
		}
	case <-time.After(time.Second):
		t.Fatalf("no player action %q", want)
	}
}

func TestVoiceWaitsForCancellationAndDeduplicates(t *testing.T) {
	player := &recordedPlayer{events: make(chan string, 4)}
	server := testConnection(t, player)
	phrase := "включи радио чиллсинт"
	sendEvent(t, server, stateListening, phrase, "request-1", false, false)
	sendEvent(t, server, stateListening, phrase, "request-1", true, false)
	expectCancel(t, server)
	sendEvent(t, server, stateBusy, phrase, "request-1", true, true)
	select {
	case got := <-player.events:
		t.Fatalf("started during Alice's dialog: %s", got)
	default:
	}
	sendEvent(t, server, stateIdle, "", "", false, false)
	expectPlayerEvent(t, player.events, "chillsynth")

	sendEvent(t, server, stateBusy, "включи свет", "request-2", true, true)
	sendEvent(t, server, stateBusy, "включи horror sintt", "request-3", true, true)
	expectCancel(t, server)
	sendEvent(t, server, stateCancelled, "", "", false, false)
	expectPlayerEvent(t, player.events, "horrorsynth")
	sendEvent(t, server, stateBusy, "стоп", "request-4", true, true)
	expectCancel(t, server)
	expectPlayerEvent(t, player.events, "stop")
}

func TestVoiceDoesNotPlayWithoutConfirmation(t *testing.T) {
	player := &recordedPlayer{events: make(chan string, 1)}
	server := testConnection(t, player)
	sendEvent(t, server, stateBusy, "включи радио дата вейв", "request-1", true, false)
	expectCancel(t, server)
	var extra [1]byte
	if _, err := server.Read(extra[:]); err != io.EOF {
		t.Fatalf("expected connection close after unconfirmed cancellation, got %v", err)
	}
	select {
	case got := <-player.events:
		t.Fatalf("played without confirmation: %s", got)
	default:
	}
}

func TestVoiceAnnouncesOnlyAfterDialogCancellation(t *testing.T) {
	player := &recordedPlayer{station: "darksynth", events: make(chan string, 1)}
	server := testConnection(t, player)
	sendEvent(t, server, stateBusy, "что сейчас играет", "announce-1", true, false)
	expectCancel(t, server)
	select {
	case <-player.events:
		t.Fatal("announced before cancellation")
	default:
	}
	sendEvent(t, server, stateCancelled, "", "", false, false)
	expectPlayerEvent(t, player.events, announceTrack)
	sendEvent(t, server, stateBusy, "что сейчас играет", "announce-1", true, false)
	sendEvent(t, server, stateIdle, "", "", false, false)
	select {
	case <-player.events:
		t.Fatal("duplicate announcement")
	default:
	}
}

func waitLog(t *testing.T, path, expected string) {
	t.Helper()
	until := time.Now().Add(2 * time.Second)
	for time.Now().Before(until) {
		body, _ := os.ReadFile(path)
		if string(body) == expected {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	body, _ := os.ReadFile(path)
	t.Fatalf("player trace: got %q, want %q", body, expected)
}

func TestVoiceSwitchesAndStopsShellPlayer(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux shell lifecycle")
	}
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace")
	t.Setenv("RADIO_TEST_TRACE", trace)
	script := filepath.Join(dir, "player.sh")
	stub := `trap 'printf "stop:%s\n" "$1" >>"$RADIO_TEST_TRACE"; exit 143' TERM
printf "start:%s\n" "$1" >>"$RADIO_TEST_TRACE"
while :; do sleep 0.05; done
`
	if err := os.WriteFile(script, []byte(stub), 0600); err != nil {
		t.Fatal(err)
	}
	player := &radioPlayer{script: script}
	t.Cleanup(func() {
		if err := player.stop(); err != nil {
			t.Error(err)
		}
	})
	server := testConnection(t, player)
	for i, test := range []struct{ phrase, trace string }{
		{"включи радио спейссинт", "start:spacesynth\n"},
		{"Включи ibsm", "start:spacesynth\nstop:spacesynth\nstart:ebsm\n"},
		{"стоп", "start:spacesynth\nstop:spacesynth\nstart:ebsm\nstop:ebsm\n"},
		{"поставь радио EBSM", "start:spacesynth\nstop:spacesynth\nstart:ebsm\nstop:ebsm\nstart:ebsm\n"},
	} {
		sendEvent(t, server, stateBusy, test.phrase, strings.Repeat("a", i+1), true, false)
		expectCancel(t, server)
		sendEvent(t, server, stateIdle, "", "", false, false)
		waitLog(t, trace, test.trace)
	}
}
