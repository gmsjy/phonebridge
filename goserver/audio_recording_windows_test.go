package main

import (
	"strings"
	"testing"
)

func TestMicSinkSessionRecordingToggleAndReopen(t *testing.T) {
	dir := t.TempDir()
	sink := NewMicSink(dir, false, "", nil)
	sink.Start()
	defer sink.Stop()
	if sink.RecordEnabled() {
		t.Fatal("recordEnabled should be false when record=false")
	}
	if strings.Contains(sink.Label(), "录音文件") {
		t.Fatalf("Label includes recording when disabled: %s", sink.Label())
	}

	// record=false 启动后仍可在会话中开启录音（recordDir 不应被清空）。
	sink.Feed(make([]byte, frameFrames*micChannels*2))
	if !sink.SetRecording(true) || !sink.RecordEnabled() {
		t.Fatal("SetRecording(true) failed")
	}
	if err := sink.writeWAV(make([]byte, frameFrames*micChannels*2)); err != nil {
		t.Fatalf("writeWAV after enable: %v", err)
	}
	if !sink.IsRecording() || sink.WAVPath() == "" {
		t.Fatalf("expected active wav recording, got recording=%v path=%q", sink.IsRecording(), sink.WAVPath())
	}
	firstPath := sink.WAVPath()

	sink.SetRecording(true)
	if sink.WAVPath() != firstPath {
		t.Fatal("SetRecording(true) should be idempotent while already enabled")
	}
	if sink.SetRecording(false) || sink.RecordEnabled() || sink.IsRecording() {
		t.Fatal("SetRecording(false) did not stop recording")
	}
	if strings.Contains(sink.Label(), "录音文件") {
		t.Fatalf("Label still mentions recording after disable: %s", sink.Label())
	}

	// 再次开启应创建新文件而不是写入已关闭句柄。
	if !sink.SetRecording(true) {
		t.Fatal("re-enable recording failed")
	}
	if err := sink.writeWAV(make([]byte, frameFrames*micChannels*2)); err != nil {
		t.Fatalf("writeWAV after re-enable: %v", err)
	}
	if sink.WAVPath() == "" || sink.WAVPath() == firstPath {
		t.Fatalf("expected new wav path after re-enable, got %q (first %q)", sink.WAVPath(), firstPath)
	}

	// 空目录下不可开启录音。
	noDir := NewMicSink("", true, "", nil)
	if noDir.RecordEnabled() || noDir.SetRecording(true) {
		t.Fatal("SetRecording(true) must fail when recordDir is empty")
	}
}
