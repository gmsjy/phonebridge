package main

import "sync/atomic"

const (
	sampleRate      = 48000
	speakerChannels = 2
	micChannels     = 1
	frameMS         = 20
	frameFrames     = sampleRate * frameMS / 1000

	speakerFrameBytes = frameFrames * speakerChannels * 2
	micFrameBytes     = frameFrames * micChannels * 2
)

// AudioStats holds counters shared by the capture and microphone sink paths.
type AudioStats struct {
	FramesCaptured atomic.Int64
	FramesQueued   atomic.Int64
	FramesSent     atomic.Int64
	FramesReceived atomic.Int64
	FramesWritten  atomic.Int64
	Underruns      atomic.Int64
	Dropped        atomic.Int64
}

// AudioStatsSnapshot is a point-in-time copy of AudioStats.
type AudioStatsSnapshot struct {
	FramesCaptured int64
	FramesQueued   int64
	FramesSent     int64
	FramesReceived int64
	FramesWritten  int64
	Underruns      int64
	Dropped        int64
}

// Snapshot returns a point-in-time copy of the counters.
func (s *AudioStats) Snapshot() AudioStatsSnapshot {
	return AudioStatsSnapshot{
		FramesCaptured: s.FramesCaptured.Load(),
		FramesQueued:   s.FramesQueued.Load(),
		FramesSent:     s.FramesSent.Load(),
		FramesReceived: s.FramesReceived.Load(),
		FramesWritten:  s.FramesWritten.Load(),
		Underruns:      s.Underruns.Load(),
		Dropped:        s.Dropped.Load(),
	}
}
