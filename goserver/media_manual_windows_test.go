//go:build windows && (amd64 || arm64)

package main

import (
	"os"
	"testing"
)

func TestMediaControlManual(t *testing.T) {
	if os.Getenv("TEST_MEDIA") != "1" {
		t.Skip("set TEST_MEDIA=1 to send a real media key")
	}
	ok, message := togglePlayPause()
	if !ok {
		t.Fatalf("togglePlayPause failed: %s", message)
	}
	t.Log(message)
}
