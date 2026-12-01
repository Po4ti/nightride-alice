package main

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func testTone(hz float64) []byte {
	pcm := make([]byte, equalizerFrameBytes)
	for i := 0; i < len(pcm)/4; i++ {
		sample := int16(10000 * math.Sin(2*math.Pi*hz*float64(i)/equalizerRate))
		binary.LittleEndian.PutUint16(pcm[4*i:], uint16(sample))
		binary.LittleEndian.PutUint16(pcm[4*i+2:], uint16(-sample))
	}
	return pcm
}

func TestEqualizerSeparatesBands(t *testing.T) {
	for band, hz := range []float64{100, 1000, 8000} {
		eq := newEqualizer("nightride")
		if got := eq.frame(make([]byte, equalizerFrameBytes)); got != ([9]int{}) {
			t.Fatalf("silence produced a frame: %v", got)
		}
		pcm := testTone(hz)
		eq.frame(pcm)
		eq.frame(pcm)
		for other := range eq.levels {
			if other != band && eq.levels[band] < eq.levels[other]+0.12 {
				t.Errorf("%.0f Hz does not favor band %d: %v", hz, band, eq.levels)
			}
		}
	}
}

func TestEqualizerEmphasizesSmallChanges(t *testing.T) {
	eq := newEqualizer("nightride")
	pcm := testTone(100)
	quiet := make([]byte, len(pcm))
	for i := 0; i < len(pcm); i += 2 {
		sample := int32(int16(binary.LittleEndian.Uint16(pcm[i:])))
		binary.LittleEndian.PutUint16(quiet[i:], uint16(sample*4/5))
	}
	var steady, peak, falling [9]int
	for range 8 {
		steady = eq.frame(quiet)
	}
	peak = eq.frame(pcm)
	falling = eq.frame(quiet)
	if peak[0]-steady[0] < eq.colors[0][0]/5 || peak[0]-falling[0] < eq.colors[0][0]/10 {
		t.Fatalf("small bass change gave weak contrast: steady=%d peak=%d falling=%d",
			steady[0], peak[0], falling[0])
	}
}

func TestStationColors(t *testing.T) {
	seen := make(map[[3][3]int]bool)
	for _, station := range []string{"nightride", "chillsynth", "datawave", "spacesynth", "darksynth", "horrorsynth", "ebsm"} {
		colors := stationColors(station)
		if seen[colors] {
			t.Errorf("%s duplicated another station palette", station)
		}
		seen[colors] = true
		for _, rgb := range colors {
			if rgb == ([3]int{}) || max(rgb[0], rgb[1], rgb[2]) > 160 {
				t.Errorf("%s has an unusable LED color: %v", station, rgb)
			}
		}
	}
	if got := stationColors("chillsynth"); got != ([3][3]int{{35, 58, 75}, {125, 68, 80}, {160, 134, 109}}) {
		t.Errorf("ChillSynth does not use its custom gradient: %v", got)
	}
	if got := stationColors("horrorsynth")[2]; got != ([3]int{0, 160, 0}) {
		t.Errorf("Horrorsynth is missing its green accent: %v", got)
	}
	for _, rgb := range stationColors("ebsm") {
		if rgb[0] != rgb[1] || rgb[1] != rgb[2] {
			t.Errorf("EBSM is not monochrome: %v", rgb)
		}
	}
}

func fakePlumRing(t *testing.T) *plumRing {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("Linux sysfs ring fixture")
	}
	root := t.TempDir()
	for _, color := range []string{"red", "green", "blue"} {
		for _, zone := range []string{"1", "2", "3"} {
			dir := filepath.Join(root, "plum:"+color+":ring"+zone)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			for attr, value := range map[string]string{"trigger": "none [led_ring_fb]\n", "brightness": "0\n"} {
				if err := os.WriteFile(filepath.Join(dir, attr), []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	mute := filepath.Join(root, "gpio")
	if err := os.WriteFile(mute, []byte(" gpio-505 (  |mute-switch  ) in  hi\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ring, err := newPlumRing(root, mute)
	if err != nil {
		t.Fatal(err)
	}
	return ring
}

func waitLED(t *testing.T, ring *plumRing, index int, attr, want string) {
	t.Helper()
	for until := time.Now().Add(4 * time.Second); time.Now().Before(until); {
		if got, _ := ring.read(index, attr); got == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	got, err := ring.read(index, attr)
	t.Fatalf("LED %d %s = %q (%v), want %q", index, attr, got, err, want)
}

func TestEqualizerYieldsRingOnStallAndMute(t *testing.T) {
	ring := fakePlumRing(t)
	input, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer output.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		runEqualizer(input, ring, func() bool { return true }, "nightride")
	}()
	t.Cleanup(func() {
		input.Close()
		<-done
	})
	pcm := testTone(100)
	if _, err := output.Write(pcm); err != nil {
		t.Fatal(err)
	}
	waitLED(t, ring, 0, "trigger", "none")
	time.Sleep(450 * time.Millisecond)
	if trigger, _ := ring.read(0, "trigger"); trigger != "none" {
		t.Fatalf("short gap released the ring: %s", trigger)
	}
	waitLED(t, ring, 0, "trigger", "led_ring_fb")
	if _, err := output.Write(pcm); err != nil {
		t.Fatal(err)
	}
	waitLED(t, ring, 0, "trigger", "none")
	if err := os.WriteFile(ring.muteGPIO, []byte(" gpio-505 (  |mute-switch  ) in  lo\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := output.Write(pcm); err != nil {
		t.Fatal(err)
	}
	waitLED(t, ring, 0, "trigger", "led_ring_fb")
}

func TestEqualizerPreservesNewTriggerOwner(t *testing.T) {
	ring := fakePlumRing(t)
	frame := [9]int{42, 17, 31, 61, 42, 3, 0, 22, 34}
	if err := ring.paint(frame); err != nil {
		t.Fatal(err)
	}
	if err := ring.write(0, "trigger", "heartbeat"); err != nil {
		t.Fatal(err)
	}
	if err := ring.release(true); err != nil {
		t.Fatal(err)
	}
	waitLED(t, ring, 0, "trigger", "heartbeat")
	waitLED(t, ring, 0, "brightness", "42")
	for i := 1; i < len(frame); i++ {
		waitLED(t, ring, i, "trigger", "led_ring_fb")
		waitLED(t, ring, i, "brightness", "0")
	}
}

func TestEqualizerReplacesAndRestoresStockBlue(t *testing.T) {
	ring := fakePlumRing(t)
	for _, blue := range []int{2, 5, 8} {
		if err := ring.write(blue, "brightness", "204"); err != nil {
			t.Fatal(err)
		}
	}
	frame := [9]int{29, 0, 0, 8, 35, 0, 0, 120, 0}
	if err := ring.paint(frame); err != nil {
		t.Fatal(err)
	}
	waitLED(t, ring, 7, "trigger", "none")
	waitLED(t, ring, 7, "brightness", "120")
	waitLED(t, ring, 8, "brightness", "0")
	if err := ring.release(true); err != nil {
		t.Fatal(err)
	}
	for _, blue := range []int{2, 5, 8} {
		waitLED(t, ring, blue, "brightness", "204")
		waitLED(t, ring, blue, "trigger", "led_ring_fb")
	}
}
