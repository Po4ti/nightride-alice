package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"strings"
	"time"
)

func protobufBytes(dst []byte, field uint64, body []byte) []byte {
	dst = binary.AppendUvarint(dst, field<<3|2)
	dst = binary.AppendUvarint(dst, uint64(len(body)))
	return append(dst, body...)
}

func vocalizeMessage(text string) []byte {
	// AliceCapability START_VOCALIZE with a TVocalizeDirective.
	directive := protobufBytes(nil, 1, []byte(text))
	directive = append(directive, 0x10, 1)
	request := protobufBytes([]byte{0x08, 18, 0x18, 1}, 13, directive)
	capability := protobufBytes(nil, 7, []byte("AliceCapability"))
	capability = protobufBytes(capability, 8, request)
	envelope := protobufBytes(nil, 252, capability)
	return append(envelope, 0xe8, 0x0f, 0xd2, 0x01) // field 253, RPC 210
}

func trackAnnouncement(track radioTrack) string {
	clean := func(value string) string {
		runes := []rune(strings.Join(strings.Fields(value), " "))
		return string(runes[:min(len(runes), 120)])
	}
	title, artist := clean(track.Title), clean(track.Artist)
	switch {
	case title != "" && artist != "":
		return "Сейчас играет " + title + ". Исполнитель — " + artist + "."
	case title != "":
		return "Сейчас играет " + title + "."
	case artist != "":
		return "Сейчас играет " + artist + ". Название трека неизвестно."
	default:
		return "Не удалось определить текущий трек."
	}
}

func waitSpeaker(ctx context.Context, timeout time.Duration, wantFree bool) error {
	poll, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		status, err := os.ReadFile(pcmStatus)
		if err != nil {
			return err
		}
		if wantFree && strings.TrimSpace(string(status)) == "closed" ||
			!wantFree && strings.HasPrefix(string(status), "state: RUNNING\n") {
			return nil
		}
		select {
		case <-poll.Done():
			return poll.Err()
		case <-ticker.C:
		}
	}
}

func speakOnStation(ctx context.Context, conn net.Conn, text string) error {
	if err := waitSpeaker(ctx, time.Second, true); err != nil {
		return fmt.Errorf("wait for a free speaker: %w", err)
	}
	if err := sendAliceMessage(conn, vocalizeMessage(text)); err != nil {
		return err
	}
	// Plum accepts the request but may not publish TTS completion events.
	// Wait for the shared ALSA output to play the speech and close again.
	if err := waitSpeaker(ctx, 6*time.Second, false); err != nil {
		return fmt.Errorf("wait for Alice speech to start: %w", err)
	}
	if err := waitSpeaker(ctx, 20*time.Second, true); err != nil {
		return fmt.Errorf("wait for Alice speech to finish: %w", err)
	}
	return nil
}
