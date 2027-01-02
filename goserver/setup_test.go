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
		`id="partyBadge"`,
		`id="partyDevices"`,
		`id="recordState"`,
		`id="speakerSelect"`,
		`id="qrModeParty"`,
		`renderParty(party)`,
		`apiFetch('/api/status')`,
		`setInterval(refreshStatus, 2000)`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("setup page is missing %q", want)
		}
	}
	for _, placeholder := range []string{"__QR__", "__URL__", "__TOKEN__", "__ADDRESS_LIST__", "__NETWORK_IPS__"} {
		if strings.Contains(page, placeholder) {
			t.Fatalf("setup page still contains unreplaced placeholder %q", placeholder)
		}
	}
}

func TestRenderSetupPageListsMultipleNetworkAddresses(t *testing.T) {
	page, err := renderSetupPageWithAddresses([]setupAddress{
		{
			URL:         "https://192.168.42.100:8443/?token=test-token",
			Label:       "USB 网络共享",
			Interface:   "以太网 2",
			Description: "Remote NDIS Compatible Device",
			IP:          "192.168.42.100",
			Kind:        "usb",
		},
		{
			URL:         "https://192.168.0.120:8443/?token=test-token",
			Label:       "有线局域网",
			Interface:   "以太网",
			Description: "Realtek PCIe GbE Family Controller",
			IP:          "192.168.0.120",
			Kind:        "ethernet",
		},
	}, "test-token")
	if err != nil {
		t.Fatalf("renderSetupPageWithAddresses() error = %v", err)
	}

	for _, want := range []string{
		"USB 网络共享",
		"Remote NDIS Compatible Device",
		"192.168.42.100",
		"192.168.0.120",
		"data-qr=",
		"address-item active",
		`const initialNetworkIPs = ["192.168.42.100","192.168.0.120"];`,
		"networkNotice",
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("multi-address setup page is missing %q", want)
		}
	}
}
