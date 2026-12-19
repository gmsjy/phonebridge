package main

import (
	"strings"
	"testing"
)

func TestRenderSetupPageIncludesDeviceStatus(t *testing.T) {
	page, err := renderSetupPage("https://192.0.2.10:8443/?token=test-token", "test-token")
	if err != nil {
		t.Fatalf("renderSetupPage() error = %v", err)
	}

	for _, want := range []string{
		`id="connectionBadge"`,
		`id="clientName"`,
		`id="captureDevice"`,
		`id="micSink"`,
		`id="virtualSpeaker"`,
		`fetch('/api/status'`,
		`setInterval(refreshStatus, 2000)`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("setup page is missing %q", want)
		}
	}
	for _, placeholder := range []string{"__QR__", "__URL__", "__TOKEN__"} {
		if strings.Contains(page, placeholder) {
			t.Fatalf("setup page still contains unreplaced placeholder %q", placeholder)
		}
	}
}
