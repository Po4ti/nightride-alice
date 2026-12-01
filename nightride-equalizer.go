package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const equalizerRate = 48000
const equalizerFrameBytes = equalizerRate / 10 * 2 * 2 // 100 ms of stereo S16LE

type biquad struct {
	b0, b1, b2, a1, a2 float64
	z1, z2             float64
}

func newBiquad(hz float64, highpass bool) biquad {
	// Butterworth response, using the W3C Audio EQ Cookbook coefficients.
	sine, cosine := math.Sincos(2 * math.Pi * hz / equalizerRate)
	alpha := sine / math.Sqrt2
	a0 := 1 + alpha
	b0 := (1 - cosine) / (2 * a0)
	b1 := 2 * b0
	if highpass {
		b0 = (1 + cosine) / (2 * a0)
		b1 = -2 * b0
	}
	return biquad{b0: b0, b1: b1, b2: b0, a1: -2 * cosine / a0, a2: (1 - alpha) / a0}
}

func (f *biquad) next(sample float64) float64 {
	out := f.b0*sample + f.z1
	f.z1 = f.b1*sample - f.a1*out + f.z2
	f.z2 = f.b2*sample - f.a2*out
	return out
}

type equalizer struct {
	filters [2][4]biquad
	colors  [3][3]int
	levels  [3]float64
	average [3]float64
	ready   [3]bool
}

// Site gradients, from bottom to top, as defined in
// https://nightride.fm/static/css/main.css?v=21 .
var stationGradients = map[string][]uint32{
	"nightride":   {0x7f00ff, 0xcc00ff},
	"chillsynth":  {0x375c77, 0x6f5b76, 0xc76c7f, 0xff747b, 0xffd6ae},
	"datawave":    {0x000000, 0xffe696},
	"spacesynth":  {0x240027, 0x006d52},
	"darksynth":   {0x2c0000, 0xfd0090},
	"horrorsynth": {0x200000, 0x00ff00},
	"ebsm":        {0x666666, 0xffffff},
}

func stationColors(station string) [3][3]int {
	stops := stationGradients[station]
	if len(stops) == 0 {
		stops = stationGradients["nightride"]
	}
	var colors [3][3]int
	for zone, position := range []float64{0, 0.5, 1} {
		if position == 0 && stops[0] == 0 {
			// Use a dark tint of the gradient so this band can light up.
			position = 0.25
		}
		index := position * float64(len(stops)-1)
		lower := int(index)
		fraction := index - float64(lower)
		upper := min(lower+1, len(stops)-1)
		var rgb [3]float64
		for channel, shift := range []uint{16, 8, 0} {
			a, b := float64(stops[lower]>>shift&255), float64(stops[upper]>>shift&255)
			rgb[channel] = a + fraction*(b-a)
		}
		// Keep the color ratios while making very dark colors visible.
		// All channels remain within the existing 160/255 LED limit.
		peak := max(rgb[0], rgb[1], rgb[2])
		gain := 160.0 / 255.0
		if peak > 0 && peak < 96 {
			gain *= 96 / peak
		}
		for channel, value := range rgb {
			colors[zone][channel] = int(math.Round(value * gain))
		}
	}
	return colors
}

func newEqualizer(station string) equalizer {
	channel := [4]biquad{
		newBiquad(250, false), newBiquad(250, true),
		newBiquad(2500, false), newBiquad(2500, true),
	}
	return equalizer{filters: [2][4]biquad{channel, channel}, colors: stationColors(station)}
}

func (e *equalizer) frame(pcm []byte) [9]int {
	var energy [3]float64
	for i := 0; i+3 < len(pcm); i += 4 {
		for channel := range e.filters {
			sample := float64(int16(binary.LittleEndian.Uint16(pcm[i+2*channel:]))) / 32768
			f := &e.filters[channel]
			bass, mid, treble := f[0].next(sample), f[2].next(f[1].next(sample)), f[3].next(sample)
			energy[0] += bass * bass
			energy[1] += mid * mid
			energy[2] += treble * treble
		}
	}
	var frame [9]int
	for band, sum := range energy {
		meanSquare := sum / float64(len(pcm)/2)
		db := 10 * math.Log10(max(meanSquare, 1e-12))
		absolute := max(0.0, min(1.0, (db+46)/34))
		var level float64
		if absolute > 0 {
			if !e.ready[band] {
				e.average[band], e.ready[band] = db, true
			}
			change := db - e.average[band]
			e.average[band] += 0.08 * change
			// Expand changes that would be barely visible on a mastered stream.
			contrast := max(0.18, min(1.30, 0.58+0.22*change))
			level = min(1, absolute*contrast)
		}
		if level < e.levels[band] {
			level = 0.48*e.levels[band] + 0.52*level
		}
		e.levels[band] = level
		for color, peak := range e.colors[band] {
			frame[band*3+color] = int(math.Round(float64(peak) * level * level))
		}
	}
	return frame
}

type plumRing struct {
	paths      [9]string
	muteGPIO   string
	claimed    [9]bool
	fullyOwned bool
	saved      [9]int
	last       [9]int
}

func newPlumRing(root, muteGPIO string) (*plumRing, error) {
	r := &plumRing{muteGPIO: muteGPIO}
	for zone := range 3 {
		for color, name := range []string{"red", "green", "blue"} {
			path := filepath.Join(root, fmt.Sprintf("plum:%s:ring%d", name, zone+1))
			for _, attribute := range []string{"trigger", "brightness"} {
				if _, err := os.Stat(filepath.Join(path, attribute)); err != nil {
					return nil, err
				}
			}
			r.paths[zone*3+color] = path
		}
	}
	if _, err := os.Stat(muteGPIO); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *plumRing) micEnabled() bool {
	body, err := os.ReadFile(r.muteGPIO)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(body), "\n") {
		label, tail, ok := strings.Cut(line, ")")
		if !ok || !strings.HasSuffix(strings.TrimSpace(label), "|mute-switch") {
			continue
		}
		fields := strings.Fields(tail)
		// The Plum microphone switch is active-low.
		return len(fields) >= 2 && fields[0] == "in" && fields[1] == "hi"
	}
	return false
}

func (r *plumRing) read(index int, attribute string) (string, error) {
	body, err := os.ReadFile(filepath.Join(r.paths[index], attribute))
	value := strings.TrimSpace(string(body))
	if attribute == "trigger" {
		if _, rest, ok := strings.Cut(value, "["); ok {
			value, _, _ = strings.Cut(rest, "]")
		}
	}
	return value, err
}

func (r *plumRing) write(index int, attribute, value string) error {
	return os.WriteFile(filepath.Join(r.paths[index], attribute), []byte(value+"\n"), 0)
}

func (r *plumRing) release(restoreBrightness bool) error {
	r.fullyOwned = false
	var result error
	for i, claimed := range r.claimed {
		if !claimed {
			continue
		}
		trigger, err := r.read(i, "trigger")
		if err != nil {
			result = errors.Join(result, err)
			continue
		}
		if trigger == "none" {
			if restoreBrightness && r.last[i] != r.saved[i] {
				current, _ := r.read(i, "brightness")
				if current == strconv.Itoa(r.last[i]) {
					result = errors.Join(result, r.write(i, "brightness", strconv.Itoa(r.saved[i])))
				}
			}
			// A zero brightness write can detach a trigger, so restore it last.
			if err := r.write(i, "trigger", "led_ring_fb"); err != nil {
				result = errors.Join(result, err)
				continue
			}
		}
		r.claimed[i] = false
	}
	return result
}

func (r *plumRing) paint(frame [9]int) error {
	if !r.fullyOwned {
		if err := r.release(true); err != nil {
			return err
		}
		if frame == ([9]int{}) {
			return nil
		}
		for i := range r.paths {
			trigger, err := r.read(i, "trigger")
			if err != nil || trigger != "led_ring_fb" {
				return err
			}
			brightness, err := r.read(i, "brightness")
			if err != nil {
				return err
			}
			value, err := strconv.Atoi(brightness)
			if err != nil || value < 0 || value > 255 {
				return fmt.Errorf("invalid LED brightness %q", brightness)
			}
			r.saved[i] = value
		}
		r.last = r.saved
		for i := range r.paths {
			if err := r.write(i, "trigger", "none"); err != nil {
				return errors.Join(err, r.release(true))
			}
			r.claimed[i] = true
			// Detaching a trigger can clear the hardware brightness.
			if brightness, err := r.read(i, "brightness"); err == nil {
				if value, err := strconv.Atoi(brightness); err == nil {
					r.last[i] = value
				}
			}
		}
		r.fullyOwned = true
		log.Print("radio equalizer acquired LED ring")
	}
	for i, level := range frame {
		trigger, err := r.read(i, "trigger")
		if err != nil || trigger != "none" {
			return errors.Join(err, r.release(true))
		}
		if r.last[i] == level {
			continue
		}
		if err := r.write(i, "brightness", strconv.Itoa(level)); err != nil {
			return errors.Join(err, r.release(true))
		}
		r.last[i] = level
	}
	return nil
}

func runEqualizer(pcm *os.File, ring *plumRing, aliceIdle func() bool, station string) {
	defer func() {
		if err := ring.release(ring.micEnabled()); err != nil {
			log.Printf("restore LED ring: %v", err)
		}
	}()
	frames := make(chan [9]int, 1)
	go func() {
		defer close(frames)
		eq := newEqualizer(station)
		var pcmFrame [equalizerFrameBytes]byte
		for {
			if _, err := io.ReadFull(pcm, pcmFrame[:]); err != nil {
				return
			}
			frame := eq.frame(pcmFrame[:])
			select {
			case <-frames:
			default:
			}
			frames <- frame
		}
	}()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	var lastFrame time.Time
	var latest, painted [9]int
	var loggedError bool
	for {
		select {
		case frame, ok := <-frames:
			if !ok {
				return
			}
			latest, lastFrame = frame, time.Now()
		case <-ticker.C:
			micEnabled := ring.micEnabled()
			age := time.Since(lastFrame)
			var err error
			if !micEnabled || !aliceIdle() || age >= 2500*time.Millisecond {
				err = ring.release(micEnabled)
				painted = [9]int{}
			} else {
				// Live streams can deliver PCM in bursts. Keep the frame dimly
				// visible between bursts and hand the ring back on a real stall.
				dim := max(0.25, min(1, 1-float64(age-200*time.Millisecond)/float64(time.Second)))
				for i, level := range latest {
					painted[i] = int(math.Round(0.35*float64(painted[i]) + 0.65*dim*float64(level)))
				}
				err = ring.paint(painted)
			}
			if err != nil && !loggedError {
				log.Printf("radio equalizer: %v", err)
				loggedError = true
			}
		}
	}
}
