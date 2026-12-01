package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const pcmStatus = "/proc/asound/card0/pcm0p/sub0/status"
const displaySettings = "/data/quasar/data/clock_display_settings.dat"

var digitSegments = [10]byte{0x3f, 0x06, 0x5b, 0x4f, 0x66, 0x6d, 0x7d, 0x07, 0x7f, 0x6f}

// The Plum clock has four seven-segment digits and two colon dots.
// The separate alarm dot, degree sign, and animation LEDs are left to Quasar.
type clockFrame [30]byte

func (f clockFrame) digits() (int, int, bool) {
	if f[28] == 0 || f[29] == 0 {
		return 0, 0, false
	}
	var value [4]int
	for digit := range value {
		var mask byte
		for segment := range 7 {
			if f[digit*7+segment] != 0 {
				mask |= 1 << segment
			}
		}
		if digit == 0 && mask == 0 {
			continue
		}
		found := false
		for n, pattern := range digitSegments {
			if mask == pattern {
				value[digit], found = n, true
				break
			}
		}
		if !found {
			return 0, 0, false
		}
	}
	a, b := 10*value[0]+value[1], 10*value[2]+value[3]
	return a, b, true
}

func encodeClock(minutes, seconds int, brightness byte, blankLeading bool) clockFrame {
	var frame clockFrame
	for pos, digit := range []int{minutes / 10, minutes % 10, seconds / 10, seconds % 10} {
		if pos == 0 && blankLeading && digit == 0 {
			continue
		}
		for segment := range 7 {
			if digitSegments[digit]&(1<<segment) != 0 {
				frame[pos*7+segment] = brightness
			}
		}
	}
	frame[28], frame[29] = brightness, brightness
	return frame
}

type trackClock struct {
	paths        [30]string
	stock        clockFrame
	last         clockFrame
	savedAt      time.Time
	owns         bool
	timerOnBlank bool
	settingsPath string
}

func openTrackClock(root string) *trackClock {
	clock := &trackClock{settingsPath: displaySettings}
	for pos := range 4 {
		for segment := range 7 {
			name := fmt.Sprintf("plum:white:clock%c%d", 'A'+segment, pos)
			clock.paths[pos*7+segment] = filepath.Join(root, name, "brightness")
		}
	}
	for i, colon := range []string{"DH", "DL"} {
		clock.paths[28+i] = filepath.Join(root, "plum:white:clock"+colon, "brightness")
	}
	for _, path := range clock.paths {
		if _, err := os.Stat(path); err != nil {
			return nil
		}
	}
	return clock
}

func (c *trackClock) read() (clockFrame, error) {
	var result clockFrame
	for i, path := range c.paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return result, err
		}
		value, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 8)
		if err != nil {
			return result, err
		}
		result[i] = byte(value)
	}
	return result, nil
}

func (c *trackClock) paint(current, frame clockFrame) error {
	c.last = current
	for i, value := range frame {
		if current[i] != value {
			if err := os.WriteFile(c.paths[i], []byte(strconv.Itoa(int(value))+"\n"), 0); err != nil {
				return err
			}
			c.last[i] = value
		}
	}
	return nil
}

func (c *trackClock) repaintChanged(changed uint32) error {
	for i, path := range c.paths {
		if changed&(1<<i) == 0 {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		expected := strconv.Itoa(int(c.last[i]))
		if strings.TrimSpace(string(data)) != expected {
			if err := os.WriteFile(path, []byte(expected+"\n"), 0); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *trackClock) show(elapsed int, now time.Time) error {
	if c.timerOnBlank {
		if err := c.release(now); err != nil {
			return err
		}
	}
	current, err := c.read()
	if err != nil {
		return err
	}
	if !c.owns {
		hours, minutes, valid := current.digits()
		if !valid || hours >= 24 || minutes >= 60 {
			return nil
		}
		c.stock, c.savedAt, c.owns = current, now, true
	} else if current == (clockFrame{}) {
		// For example, the firmware just turned off the display for night mode.
		c.owns = false
		return nil
	} else if current != c.last {
		hour, minute, valid := current.digits()
		expected := c.currentStock(now)
		stockHour, stockMinute, _ := expected.digits()
		if valid && hour == stockHour && minute == stockMinute {
			// Keep the latest brightness and time the firmware drew.
			c.stock, c.savedAt = current, now
		}
	}
	brightness := max(c.stock[28], c.stock[29])
	elapsed = max(0, min(5999, elapsed))
	return c.paint(current, encodeClock(elapsed/60, elapsed%60, brightness, false))
}

func (c *trackClock) blankDisplayBrightness() (byte, bool) {
	data, err := os.ReadFile(c.settingsPath)
	if err != nil {
		return 0, false
	}
	var config struct {
		Brightness   float64 `json:"brightness"`
		ClockEnabled *bool   `json:"clockEnabled"`
	}
	if json.Unmarshal(data, &config) != nil || config.Brightness <= 0 ||
		config.ClockEnabled == nil || *config.ClockEnabled {
		return 0, false
	}
	return byte(max(1, min(255, int(config.Brightness*255+0.5)))), true
}

func (c *trackClock) showOnBlank(elapsed int, brightness byte, now time.Time) error {
	if c.owns && !c.timerOnBlank {
		if err := c.release(now); err != nil {
			return err
		}
	}
	current, err := c.read()
	if err != nil {
		return err
	}
	if current != (clockFrame{}) && (!c.timerOnBlank || current != c.last) {
		// A nonempty frame that the mod did not write belongs to the firmware.
		c.owns, c.timerOnBlank = false, false
		return nil
	}
	c.owns, c.timerOnBlank = true, true
	return c.paint(current, encodeClock(elapsed/60, elapsed%60, brightness, false))
}

func (c *trackClock) currentStock(now time.Time) clockFrame {
	minutesPassed := now.Unix()/60 - c.savedAt.Unix()/60
	if minutesPassed <= 0 {
		return c.stock
	}
	hours, minutes, _ := c.stock.digits()
	total := (60*hours + minutes + int(minutesPassed)) % 1440
	blankLeading := true
	for _, segment := range c.stock[:7] {
		blankLeading = blankLeading && segment == 0
	}
	return encodeClock(total/60, total%60, max(c.stock[28], c.stock[29]), blankLeading)
}

func (c *trackClock) release(now time.Time) error {
	if !c.owns {
		return nil
	}
	c.owns = false
	wasBlank := c.timerOnBlank
	c.timerOnBlank = false
	current, err := c.read()
	if err != nil || current != c.last {
		// The firmware has already drawn a different frame.
		return err
	}
	if wasBlank {
		return c.paint(current, clockFrame{})
	}
	return c.paint(current, c.currentStock(now))
}

func radioPCMPlaying(playerPID int) bool {
	data, err := os.ReadFile(pcmStatus)
	if err != nil {
		return false
	}
	status := string(data)
	if !strings.HasPrefix(status, "state: RUNNING\n") {
		return false
	}
	_, tail, ok := strings.Cut(status, "owner_pid")
	if !ok {
		return false
	}
	line, _, _ := strings.Cut(tail, "\n")
	_, pid, _ := strings.Cut(line, ":")
	owner, err := strconv.Atoi(strings.TrimSpace(pid))
	if err != nil || owner <= 0 {
		return false
	}
	process, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(owner), "status"))
	if err != nil {
		return false
	}
	for _, row := range strings.Split(string(process), "\n") {
		if value, found := strings.CutPrefix(row, "PPid:"); found {
			return strings.TrimSpace(value) == strconv.Itoa(playerPID)
		}
	}
	return false
}

func trackClockRefresh(now time.Time, owns bool) time.Duration {
	if !owns {
		return 250 * time.Millisecond
	}
	// Quasar redraws HH:MM at the minute boundary even while radio is playing.
	// Check densely around that redraw, and less often the rest of the time.
	if stockMinuteRedraw(now) {
		return 12 * time.Millisecond
	}
	return 80 * time.Millisecond
}

func stockMinuteRedraw(now time.Time) bool {
	return now.Second() >= 59 || now.Second() < 2
}

func (c *trackClock) run(ctx context.Context, timeline *trackTimeline, playerPID int, aliceIdle func() bool) {
	defer func() {
		if err := c.release(time.Now()); err != nil {
			log.Printf("restore clock: %v", err)
		}
	}()
	timer := time.NewTimer(0)
	defer timer.Stop()
	writes, stopWatching, watchErr := watchClockWrites(c.paths)
	if watchErr != nil {
		log.Printf("clock write notifications unavailable: %v", watchErr)
	}
	if stopWatching != nil {
		defer stopWatching()
	}
	var loggedErr bool
	logError := func(err error) {
		if err != nil && !loggedErr {
			log.Printf("track clock: %v", err)
			loggedErr = true
		}
	}
	refresh := func(now time.Time) {
		var err error
		elapsed, known := timeline.elapsed(now)
		if !known || !aliceIdle() || !radioPCMPlaying(playerPID) {
			err = c.release(now)
		} else if level, hidden := c.blankDisplayBrightness(); hidden {
			err = c.showOnBlank(elapsed, level, now)
		} else {
			err = c.show(elapsed, now)
		}
		logError(err)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case changed, ok := <-writes:
			if !ok {
				writes = nil
				continue
			}
			if c.owns && !c.timerOnBlank {
				now := time.Now()
				if _, known := timeline.elapsed(now); known && aliceIdle() && stockMinuteRedraw(now) {
					// Native minute redraws touch one segment at a time.
					// Repaint those segments first, with a regular refresh still pending.
					logError(c.repaintChanged(changed))
				} else {
					refresh(now)
				}
			}
		case <-timer.C:
			refresh(time.Now())
			timer.Reset(trackClockRefresh(time.Now(), c.owns))
		}
	}
}
