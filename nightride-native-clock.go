package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

const clockRestoreFile = "clock-restore.pending"

// Keep one lease per player. Taking the next lease before stopping the old
// player keeps the native clock disabled through a station switch.
type clockLease struct {
	mu       sync.Mutex
	holders  int
	settings string
	journal  string
	set      func(bool) error
}

func readNativeClockEnabled(path string) (bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	var state struct {
		Enabled *bool `json:"clockEnabled"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return false, err
	}
	if state.Enabled == nil {
		return false, errors.New("native clock setting is unavailable")
	}
	return *state.Enabled, nil
}

func newClockLease(directory string) *clockLease {
	clock := &clockLease{settings: displaySettings, journal: filepath.Join(directory, clockRestoreFile)}
	clock.set = func(enabled bool) error {
		return requestNativeClock(clock.settings, enabled)
	}
	return clock
}

func (c *clockLease) acquire() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.holders++
	if c.holders > 1 {
		return nil
	}
	if err := c.restoreLocked(); err != nil {
		return err
	}
	enabled, err := readNativeClockEnabled(c.settings)
	if err != nil || !enabled {
		return err
	}
	// A crash can happen as soon as the command is sent. Commit the intent
	// to restore the previous enabled state before sending it.
	f, err := os.OpenFile(c.journal, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := io.WriteString(f, "enabled\n")
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(c.journal))
	if err != nil {
		return err
	}
	if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
		return err
	}
	return c.set(false)
}

func (c *clockLease) release() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.holders--
	if c.holders > 0 {
		return nil
	}
	return c.restoreLocked()
}

func (c *clockLease) recover() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.restoreLocked()
}

func (c *clockLease) restoreLocked() error {
	if _, err := os.Stat(c.journal); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	enabled, err := readNativeClockEnabled(c.settings)
	if err != nil {
		return err
	}
	if !enabled {
		if err := c.set(true); err != nil {
			return err
		}
	}
	return clearClockJournal(c.journal)
}

func clearClockJournal(path string) error {
	if err := os.Remove(path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func requestNativeClock(settings string, enabled bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	const quasar = "/system/vendor/quasar"
	cmd := exec.CommandContext(ctx, quasar+"/maind", "--cli")
	stopWithParent(cmd)
	cmd.Dir = quasar
	cmd.Env = append(os.Environ(), "LD_LIBRARY_PATH="+quasar+":libs")
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		input.Close()
		return err
	}
	defer func() {
		io.WriteString(input, "x\n")
		input.Close()
		cmd.Wait()
	}()
	send := func(delay time.Duration, text string) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
			_, err := io.WriteString(input, text+"\n")
			return err
		}
	}
	phrase := "выключи часы"
	if enabled {
		phrase = "включи часы"
	}
	if err := send(time.Second, "q"); err != nil {
		return err
	}
	if err := send(500*time.Millisecond, phrase); err != nil {
		return err
	}

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if actual, err := readNativeClockEnabled(settings); err == nil && actual == enabled {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("native clock command was not confirmed: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}
