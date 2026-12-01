//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestClockLeasePreservesSettingAcrossStations(t *testing.T) {
	for _, initiallyEnabled := range []bool{false, true} {
		t.Run(fmt.Sprint(initiallyEnabled), func(t *testing.T) {
			lease := newClockLease(t.TempDir())
			lease.settings = filepath.Join(filepath.Dir(lease.journal), "settings.json")
			writeClockSetting(t, lease.settings, initiallyEnabled)
			var changes []bool
			lease.set = func(enabled bool) error {
				if _, err := os.Stat(lease.journal); err != nil {
					t.Fatalf("recovery marker missing before setting change: %v", err)
				}
				changes = append(changes, enabled)
				writeClockSetting(t, lease.settings, enabled)
				return nil
			}
			for _, step := range []func() error{lease.acquire, lease.acquire, lease.release} {
				if err := step(); err != nil {
					t.Fatal(err)
				}
				if enabled, err := readNativeClockEnabled(lease.settings); err != nil || enabled {
					t.Fatalf("during playback clockEnabled = %t, %v", enabled, err)
				}
			}
			if err := lease.release(); err != nil {
				t.Fatal(err)
			}
			want := []bool(nil)
			if initiallyEnabled {
				want = []bool{false, true}
			}
			if !slices.Equal(changes, want) {
				t.Fatalf("clock commands = %v, want %v", changes, want)
			}
			if _, err := os.Stat(lease.journal); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected recovery marker after stop: %v", err)
			}
		})
	}
}

func TestClockLeaseRetriesFailedRestoreAfterRestart(t *testing.T) {
	directory := t.TempDir()
	lease := newClockLease(directory)
	lease.settings = filepath.Join(directory, "settings.json")
	writeClockSetting(t, lease.settings, true)
	unavailable := errors.New("clock command unavailable")
	lease.set = func(enabled bool) error {
		if enabled {
			return unavailable
		}
		writeClockSetting(t, lease.settings, false)
		return nil
	}
	if err := lease.acquire(); err != nil {
		t.Fatal(err)
	}
	if err := lease.release(); !errors.Is(err, unavailable) {
		t.Fatalf("expected restore to fail, got %v", err)
	}
	restarted := newClockLease(directory)
	restarted.settings = lease.settings
	restarted.set = func(enabled bool) error {
		writeClockSetting(t, restarted.settings, enabled)
		return nil
	}
	if err := restarted.recover(); err != nil {
		t.Fatal(err)
	}
	if enabled, err := readNativeClockEnabled(lease.settings); err != nil || !enabled {
		t.Fatalf("after recovery clockEnabled = %t, %v", enabled, err)
	}
	if _, err := os.Stat(lease.journal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected recovery marker: %v", err)
	}
}

func writeClockSetting(t *testing.T, path string, enabled bool) {
	t.Helper()
	if err := os.WriteFile(path, fmt.Appendf(nil, `{"clockEnabled":%t}`, enabled), 0600); err != nil {
		t.Fatal(err)
	}
}
