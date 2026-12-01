package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

const metadataURL = "https://nightride.fm/meta"
const trackAudioDelay = 15 * time.Second

type radioTrack struct {
	Station string `json:"station"`
	At      int64  `json:"at"`
	Title   string `json:"title"`
	Artist  string `json:"artist"`
}

func readTracks(ctx context.Context, client *http.Client, url, station string, publish func(radioTrack)) error {
	stream, cancel := context.WithCancel(ctx)
	defer cancel()
	timeout := time.AfterFunc(45*time.Second, cancel)
	defer timeout.Stop()
	request, err := http.NewRequestWithContext(stream, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "text/event-stream")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("metadata HTTP %d", response.StatusCode)
	}
	lines := bufio.NewScanner(response.Body)
	for lines.Scan() {
		timeout.Reset(45 * time.Second)
		payload, ok := strings.CutPrefix(lines.Text(), "data:")
		if !ok {
			continue
		}
		var events []radioTrack
		if json.Unmarshal([]byte(payload), &events) != nil {
			continue
		}
		for _, event := range events {
			if event.Station == station && event.At > 0 {
				publish(event)
			}
		}
	}
	return lines.Err()
}

type trackTimeline struct {
	mu      sync.Mutex
	current radioTrack
	pending radioTrack
}

func (t *trackTimeline) advance(now time.Time) {
	if t.pending.At != 0 && now.UnixMilli()-t.pending.At >= trackAudioDelay.Milliseconds() {
		t.current, t.pending = t.pending, radioTrack{}
	}
}

func (t *trackTimeline) update(track radioTrack, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if track.At == 0 {
		t.current, t.pending = radioTrack{}, radioTrack{}
		return
	}
	t.advance(now)
	// A new metadata record is received before the track reaches the speaker.
	if track.At > max(t.current.At, t.pending.At) {
		t.pending = track
	} else if track.At == t.pending.At {
		t.pending = track
	} else if track.At == t.current.At {
		t.current = track
	}
}

func (t *trackTimeline) audible(now time.Time) radioTrack {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.advance(now)
	return t.current
}

func (t *trackTimeline) elapsed(now time.Time) (int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.advance(now)
	if t.current.At == 0 {
		return 0, t.pending.At != 0
	}
	ms := now.UnixMilli() - t.current.At - trackAudioDelay.Milliseconds()
	return int(min(int64(5999), max(int64(0), ms/1000))), true
}

func (t *trackTimeline) follow(ctx context.Context, url, station string) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 7 * time.Second
	client := &http.Client{Transport: transport}
	defer client.CloseIdleConnections()
	for logged := false; ctx.Err() == nil; {
		err := readTracks(ctx, client, url, station, func(track radioTrack) { t.update(track, time.Now()) })
		if ctx.Err() != nil {
			return
		}
		if err != nil && !logged {
			log.Printf("track time metadata: %v", err)
			logged = true
		}
		t.update(radioTrack{}, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}
