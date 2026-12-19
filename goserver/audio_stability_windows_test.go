//go:build windows

package main

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakePlaybackStream struct {
	writeErr error
	writes   chan []byte
	closed   chan struct{}
	closeOne sync.Once
}

func newFakePlaybackStream(writeErr error) *fakePlaybackStream {
	return &fakePlaybackStream{
		writeErr: writeErr,
		writes:   make(chan []byte, 8),
		closed:   make(chan struct{}),
	}
}

func (s *fakePlaybackStream) Write(pcm []byte) (int, error) {
	if s.writeErr != nil {
		return 0, s.writeErr
	}
	copyOfPCM := append([]byte(nil), pcm...)
	select {
	case s.writes <- copyOfPCM:
	default:
	}
	return len(pcm), nil
}

func (s *fakePlaybackStream) Close() error {
	s.closeOne.Do(func() {
		close(s.closed)
	})
	return nil
}

func waitFor(t *testing.T, timeout time.Duration, condition func() bool, message string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(message)
}

func TestMicSinkRetriesUntilVirtualDeviceAppears(t *testing.T) {
	sink := NewMicSink("", false, "CABLE Input", nil)
	sink.retryDelay = 5 * time.Millisecond
	sink.maxRetryDelay = 20 * time.Millisecond

	var attempts atomic.Int32
	stream := newFakePlaybackStream(nil)
	sink.openPlayback = func(string) (playbackStream, int, string, error) {
		if attempts.Add(1) < 3 {
			return nil, 0, "", errors.New("virtual cable is not ready")
		}
		return stream, micChannels, "CABLE Input", nil
	}

	sink.Start()
	waitFor(t, time.Second, func() bool {
		return attempts.Load() >= 3 && sink.Err() == "" && strings.Contains(sink.Label(), "虚拟声卡")
	}, "virtual playback did not recover after the device appeared")

	sink.Stop()
	if got := attempts.Load(); got < 3 {
		t.Fatalf("open attempts = %d, want at least 3", got)
	}
}

func TestMicSinkRecoversAfterPlaybackWriteFailure(t *testing.T) {
	sink := NewMicSink("", false, "CABLE Input", nil)
	sink.retryDelay = 5 * time.Millisecond
	sink.maxRetryDelay = 20 * time.Millisecond

	first := newFakePlaybackStream(errors.New("device disconnected"))
	second := newFakePlaybackStream(nil)
	firstOpened := make(chan struct{})
	secondOpened := make(chan struct{})
	var secondOpenOnce sync.Once
	var attempts atomic.Int32
	sink.openPlayback = func(string) (playbackStream, int, string, error) {
		if attempts.Add(1) == 1 {
			close(firstOpened)
			return first, micChannels, "CABLE Input", nil
		}
		secondOpenOnce.Do(func() {
			close(secondOpened)
		})
		return second, micChannels, "CABLE Input", nil
	}

	sink.Start()
	select {
	case <-firstOpened:
	case <-time.After(time.Second):
		t.Fatal("first playback stream was not opened")
	}
	sink.Feed(make([]byte, micFrameBytes))

	select {
	case <-secondOpened:
	case <-time.After(time.Second):
		t.Fatal("playback stream was not reopened after write failure")
	}

	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(time.Second)
	for {
		select {
		case got := <-second.writes:
			if len(got) != micFrameBytes {
				t.Fatalf("written frame length = %d, want %d", len(got), micFrameBytes)
			}
			sink.Stop()
			return
		case <-ticker.C:
			sink.Feed(make([]byte, micFrameBytes))
		case <-deadline:
			sink.Stop()
			t.Fatal("recovered playback stream did not receive microphone audio")
		}
	}
}

func TestNextRetryDelayBacksOffAndCaps(t *testing.T) {
	if got := nextRetryDelay(500*time.Millisecond, 2*time.Second); got != time.Second {
		t.Fatalf("first backoff = %v, want 1s", got)
	}
	if got := nextRetryDelay(2*time.Second, 2*time.Second); got != 2*time.Second {
		t.Fatalf("capped backoff = %v, want 2s", got)
	}
}

func TestMicSinkDropsOldestFrameWhenInputQueueIsFull(t *testing.T) {
	sink := NewMicSink("", false, "", nil)
	sink.feedCh = make(chan []byte, 2)

	for _, marker := range []byte{0x11, 0x22, 0x33} {
		frame := make([]byte, micFrameBytes)
		frame[0] = marker
		sink.Feed(frame)
	}

	stats := sink.Stats()
	if stats.FramesReceived != 3 || stats.Dropped != 1 {
		t.Fatalf("stats received=%d dropped=%d, want received=3 dropped=1", stats.FramesReceived, stats.Dropped)
	}
	for _, want := range []byte{0x22, 0x33} {
		got := <-sink.feedCh
		if got[0] != want {
			t.Fatalf("queued frame marker = %#x, want %#x", got[0], want)
		}
	}
}
