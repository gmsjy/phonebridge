package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSetMicSinkDeviceValidatesAndSwaps(t *testing.T) {
	names, err := renderDeviceNames()
	if err != nil || len(names) == 0 {
		t.Skipf("no render devices available: %v", err)
	}
	target := names[0]

	dir := t.TempDir()
	bridge := NewBridge("token", dir, false, "", "CABLE Input", nil)
	defer bridge.Shutdown()
	server := httptest.NewServer(newMux(bridge, 8443, "", nil))
	defer server.Close()

	// Invalid device name must be rejected without touching state.
	if err := bridge.setMicSinkDevice("不存在的设备 XYZ"); err == nil {
		t.Fatal("expected error for unknown device name")
	}
	bridge.mu.Lock()
	if bridge.virtualName != "CABLE Input" {
		t.Fatalf("virtualName changed on failed swap: %q", bridge.virtualName)
	}
	bridge.mu.Unlock()

	// With no sink running, only the configured target changes.
	if err := bridge.setMicSinkDevice(target); err != nil {
		t.Fatalf("setMicSinkDevice(%q): %v", target, err)
	}
	bridge.mu.Lock()
	gotVirtual, gotTarget := bridge.virtualName, bridge.micSinkTarget
	bridge.mu.Unlock()
	if gotVirtual != target || gotTarget != target {
		t.Fatalf("virtual=%q target=%q, want both %q", gotVirtual, gotTarget, target)
	}
	if bridge.Status()["virtualSpeaker"] != target {
		t.Fatalf("status virtualSpeaker = %v, want %q", bridge.Status()["virtualSpeaker"], target)
	}

	// Hot-swap with a live sink: mic enabled, sink exists, label reflects it.
	bridge.micEnabled.Store(true)
	bridge.syncAudioState()
	bridge.audioMu.Lock()
	sink := bridge.micSink
	bridge.audioMu.Unlock()
	if sink == nil {
		t.Fatal("micSink missing after enabling mic")
	}
	if err := bridge.setMicSinkDevice("CABLE Input"); err != nil {
		t.Fatalf("hot swap failed: %v", err)
	}
	label := sink.Label()
	if !strings.Contains(label, "接入设备") {
		t.Fatalf("sink label after swap: %q", label)
	}
}
