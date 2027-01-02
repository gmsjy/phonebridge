package main

import (
	"testing"
)

func TestLocalSilenceToggleWithoutCapture(t *testing.T) {
	bridge := NewBridge("token", t.TempDir(), false, "", "", nil)
	defer bridge.Shutdown()

	// With no capture running the refresh must not mute anything.
	bridge.setLocalMute(true)
	muted, skipped, enabled := bridge.localSilenceSnapshot()
	if !enabled || len(muted) != 0 || skipped {
		t.Fatalf("unexpected state: muted=%v skipped=%v enabled=%v", muted, skipped, enabled)
	}

	bridge.setLocalMute(false)
	_, _, enabled = bridge.localSilenceSnapshot()
	if enabled {
		t.Fatal("local mute should be disabled after setLocalMute(false)")
	}

	bridge.setLocalMute(true)
	if _, _, enabled = bridge.localSilenceSnapshot(); !enabled {
		t.Fatal("local mute should be re-enabled")
	}
}

func TestApplyLocalSilenceStaleGenerationAndContains(t *testing.T) {
	bridge := NewBridge("token", t.TempDir(), false, "", "", nil)
	defer bridge.Shutdown()

	gen := bridge.captureGeneration.Load()
	// With a stale generation the reconciler must exit without keeping a loop alive.
	if keepGoing := bridge.applyLocalSilenceOnce(gen + 99); keepGoing {
		t.Fatal("stale generation must not schedule periodic re-application")
	}
	// Current generation without active capture should also settle immediately.
	if keepGoing := bridge.applyLocalSilenceOnce(gen); keepGoing {
		t.Fatal("no capture running should not schedule periodic re-application")
	}
	if !containsString([]string{"A", "B"}, "B") || containsString([]string{"A"}, "C") {
		t.Fatal("containsString mismatch")
	}
}
