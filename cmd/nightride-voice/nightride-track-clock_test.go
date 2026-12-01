package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"
)

func trackClockFixture(t *testing.T, frame clockFrame) *trackClock {
	t.Helper()
	clock := &trackClock{}
	root := t.TempDir()
	for i, segment := range frame {
		clock.paths[i] = filepath.Join(root, strconv.Itoa(i))
		if err := os.WriteFile(clock.paths[i], []byte(fmt.Sprintln(segment)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return clock
}

func TestTrackClockShowsElapsedAndRestoresCurrentTime(t *testing.T) {
	clock := trackClockFixture(t, encodeClock(23, 59, 79, false))
	now := time.Date(2026, time.November, 30, 23, 59, 50, 0, time.UTC)
	if err := clock.show(84, now); err != nil {
		t.Fatal(err)
	}
	if got, err := clock.read(); err != nil || got != encodeClock(1, 24, 79, false) {
		t.Fatalf("expected 01:24, got %v (%v)", got, err)
	}
	if err := clock.release(now.Add(70 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if got, err := clock.read(); err != nil || got != encodeClock(0, 1, 79, false) {
		t.Fatalf("expected corrected 00:01, got %v (%v)", got, err)
	}
}

func TestTrackClockRespectsFirmwareFrameAndDarkDisplay(t *testing.T) {
	for _, stock := range []clockFrame{encodeClock(20, 50, 79, false), {}} {
		clock := trackClockFixture(t, stock)
		now := time.Now()
		if err := clock.show(60, now); err != nil {
			t.Fatal(err)
		}
		if stock != (clockFrame{}) {
			// Reproduce a native animation starting just before the release.
			if err := os.WriteFile(clock.paths[0], []byte("42\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		before, err := clock.read()
		if err != nil {
			t.Fatal(err)
		}
		if stock == (clockFrame{}) && before != stock {
			t.Fatal("a dark stock display should remain off")
		}
		if err := clock.release(now); err != nil {
			t.Fatal(err)
		}
		if got, err := clock.read(); err != nil || got != before {
			t.Fatalf("release overwrote the native frame: %v (%v)", got, err)
		}
	}
}

func TestTrackClockCorrectsStockRedrawAndPreservesNewBrightness(t *testing.T) {
	now := time.Date(2026, time.November, 30, 20, 50, 59, 0, time.UTC)
	clock := trackClockFixture(t, encodeClock(20, 50, 79, false))
	if err := clock.show(60, now); err != nil {
		t.Fatal(err)
	}
	stock := encodeClock(20, 51, 48, false)
	now = now.Add(time.Second)
	for i, level := range stock {
		if err := os.WriteFile(clock.paths[i], []byte(fmt.Sprintln(level)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := clock.show(61, now); err != nil {
		t.Fatal(err)
	}
	if got, err := clock.read(); err != nil || got != encodeClock(1, 1, 48, false) {
		t.Fatalf("expected timer with the new brightness, got %v (%v)", got, err)
	}
	if err := clock.release(now); err != nil {
		t.Fatal(err)
	}
	if got, err := clock.read(); err != nil || got != stock {
		t.Fatalf("expected the latest firmware frame, got %v (%v)", got, err)
	}
	if trackClockRefresh(now, true) >= trackClockRefresh(now.Add(10*time.Second), true) {
		t.Fatal("expected faster refresh while the firmware is changing the minute")
	}
}

func TestReadTracksUsesOnlyActiveStation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "text/event-stream" {
			t.Error("missing event-stream request header")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: keepalive\n\n"+
			"data: [{\"station\":\"chillsynth\",\"at\":55},{\"station\":\"darksynth\",\"at\":100}]\n\n"+
			"data: [{\"station\":\"darksynth\",\"at\":0}]\n\n"+
			"data: [{\"station\":\"darksynth\",\"at\":220,\"title\":\"Signal\",\"artist\":\"Example\"}]\n\n")
	}))
	defer server.Close()
	var tracks []radioTrack
	err := readTracks(context.Background(), server.Client(), server.URL, "darksynth", func(track radioTrack) {
		tracks = append(tracks, track)
	})
	if err != nil || !slices.Equal(tracks, []radioTrack{
		{Station: "darksynth", At: 100},
		{Station: "darksynth", At: 220, Title: "Signal", Artist: "Example"},
	}) {
		t.Fatalf("got tracks %v, error %v", tracks, err)
	}
}

func TestTrackTimelineResetsAtDelayedAudioTransition(t *testing.T) {
	var timeline trackTimeline
	first := time.Unix(1_800_000_000, 0)
	second := first.Add(3 * time.Minute)
	expect := func(now time.Time, want int, known bool) {
		t.Helper()
		if got, ok := timeline.elapsed(now); got != want || ok != known {
			t.Fatalf("at %v got (%d, %t), want (%d, %t)", now.Sub(first), got, ok, want, known)
		}
	}

	expect(first, 0, false)
	firstTrack := radioTrack{At: first.UnixMilli(), Title: "First"}
	secondTrack := radioTrack{At: second.UnixMilli(), Title: "Second"}
	timeline.update(firstTrack, first)
	expect(first.Add(10*time.Second), 0, true)
	expect(first.Add(24*time.Second), 9, true)

	timeline.update(secondTrack, second)
	expect(second, 165, true)
	expect(second.Add(15*time.Second-time.Millisecond), 179, true)
	if got := timeline.audible(second.Add(15*time.Second - time.Millisecond)); got != firstTrack {
		t.Fatalf("before transition got %v, want %v", got, firstTrack)
	}
	expect(second.Add(15*time.Second), 0, true)
	if got := timeline.audible(second.Add(15 * time.Second)); got != secondTrack {
		t.Fatalf("after transition got %v, want %v", got, secondTrack)
	}
	timeline.update(firstTrack, second.Add(15*time.Second))
	expect(second.Add(16*time.Second), 1, true)

	timeline.update(radioTrack{}, second.Add(17*time.Second))
	expect(second.Add(17*time.Second), 0, false)
}

func TestClockWriteNotification(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux brightness notifications")
	}
	clock := trackClockFixture(t, encodeClock(20, 50, 79, false))
	events, stop, err := watchClockWrites(clock.paths)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if err := os.WriteFile(clock.paths[0], []byte("0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case changed, ok := <-events:
		if !ok || changed != 1 {
			t.Fatalf("expected a notification for the first segment, got %032b", changed)
		}
	case <-time.After(time.Second):
		t.Fatal("expected a brightness change notification")
	}
}

func TestTrackClockRepaintsOnlyChangedSegments(t *testing.T) {
	clock := trackClockFixture(t, encodeClock(20, 50, 79, false))
	if err := clock.show(64, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{0, 1} {
		if err := os.WriteFile(clock.paths[i], []byte("0\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := clock.repaintChanged(1); err != nil {
		t.Fatal(err)
	}
	if got, err := clock.read(); err != nil || got[0] != 79 || got[1] != 0 {
		t.Fatalf("expected just the first segment restored, got %v (%v)", got, err)
	}
}

func TestTrackClockReturnsDisabledNativeDisplayToBlank(t *testing.T) {
	clock := trackClockFixture(t, clockFrame{})
	clock.settingsPath = filepath.Join(t.TempDir(), "settings")
	now := time.Now()
	if err := os.WriteFile(clock.settingsPath, []byte(`{"clockEnabled":false,"brightness":0.3}`), 0600); err != nil {
		t.Fatal(err)
	}
	level, hidden := clock.blankDisplayBrightness()
	if !hidden || level != 77 {
		t.Fatalf("display brightness = %d, hidden = %t", level, hidden)
	}
	if err := clock.showOnBlank(84, level, now); err != nil {
		t.Fatal(err)
	}
	if got, err := clock.read(); err != nil || got != encodeClock(1, 24, 77, false) {
		t.Fatalf("expected 01:24 while playing, got %v (%v)", got, err)
	}
	if err := clock.release(now); err != nil {
		t.Fatal(err)
	}
	if got, err := clock.read(); err != nil || got != (clockFrame{}) {
		t.Fatalf("expected a blank display after stopping, got %v (%v)", got, err)
	}
	if err := os.WriteFile(clock.settingsPath, []byte(`{"clockEnabled":true,"isClockOn":false,"brightness":0.3}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, hidden := clock.blankDisplayBrightness(); hidden {
		t.Fatal("enabled native display should keep control of a blank frame")
	}
}
