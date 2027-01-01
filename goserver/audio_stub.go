//go:build !windows

package main

import (
	"fmt"
	"runtime"
)

// SpeakerCapture is a non-Windows placeholder.
type SpeakerCapture struct {
	stats AudioStats
}

func NewSpeakerCapture(sink func([]byte), deviceName string) *SpeakerCapture {
	return &SpeakerCapture{}
}

func (c *SpeakerCapture) Start() {}
func (c *SpeakerCapture) Stop()  {}
func (c *SpeakerCapture) Stats() AudioStatsSnapshot {
	return c.stats.Snapshot()
}
func (c *SpeakerCapture) Err() string {
	return fmt.Sprintf("音频采集仅支持 Windows（当前 %s）", runtime.GOOS)
}
func (c *SpeakerCapture) DeviceLabel() string { return "" }

// MicSink is a non-Windows placeholder.
type MicSink struct {
	stats AudioStats
	agc   *MicAGC
}

func NewMicSink(recordDir string, record bool, virtualName string, denoiser *Denoiser) *MicSink {
	return &MicSink{}
}
func (s *MicSink) SetAGC(agc *MicAGC) { s.agc = agc }
func (s *MicSink) Start()             {}
func (s *MicSink) Stop()              {}
func (s *MicSink) Feed(pcm []byte) {
	s.stats.Dropped.Add(1)
}
func (s *MicSink) Stats() AudioStatsSnapshot { return s.stats.Snapshot() }
func (s *MicSink) WAVPath() string           { return "" }
func (s *MicSink) Label() string             { return "仅支持 Windows" }
func (s *MicSink) Err() string {
	return fmt.Sprintf("音频落点仅支持 Windows（当前 %s）", runtime.GOOS)
}

func findVirtualSpeakerName() string { return "" }
func listAudioDevices() {
	fmt.Printf("音频设备仅支持 Windows（当前 %s）\n", runtime.GOOS)
}
