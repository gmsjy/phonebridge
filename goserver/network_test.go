package main

import "testing"

func TestClassifyAdapter(t *testing.T) {
	cases := []struct {
		name        string
		description string
		want        string
	}{
		{"以太网 2", "Remote NDIS Compatible Device", "usb"},
		{"以太网 3", "Realtek USB GbE Family Controller", "usb"},
		{"iPhone 网络", "Apple Mobile Device Ethernet", "usb"},
		{"以太网", "Realtek PCIe GbE Family Controller", "ethernet"},
		{"WLAN", "Intel(R) Wi-Fi 6 AX201 160MHz", "wifi"},
		{"vEthernet (Default Switch)", "Hyper-V Virtual Ethernet Adapter", "virtual"},
		{"VirtualBox Host-Only Network", "VirtualBox Host-Only Ethernet Adapter", "virtual"},
	}
	for _, tc := range cases {
		if got := classifyAdapter(tc.name, tc.description); got != tc.want {
			t.Fatalf("classifyAdapter(%q, %q) = %q, want %q", tc.name, tc.description, got, tc.want)
		}
	}
}

func TestBuildNetworkAddressesPrefersUSBTethering(t *testing.T) {
	adapters := []rawNetworkAdapter{
		{
			Name:        "以太网",
			Description: "Realtek PCIe GbE Family Controller",
			Up:          true,
			IPs:         []string{"192.168.0.120"},
		},
		{
			Name:        "以太网 2",
			Description: "Remote NDIS Compatible Device",
			Up:          true,
			IPs:         []string{"192.168.42.100"},
		},
		{
			Name:        "vEthernet (Default Switch)",
			Description: "Hyper-V Virtual Ethernet Adapter",
			Up:          true,
			IPs:         []string{"172.20.0.1"},
		},
		{
			Name:        "WLAN",
			Description: "Intel(R) Wi-Fi 6 AX201 160MHz",
			Up:          true,
			IPs:         []string{"192.168.0.150"},
		},
	}
	got := buildNetworkAddresses(adapters, "192.168.0.120")
	if len(got) != 3 {
		t.Fatalf("got %d addresses, want 3 (virtual adapter excluded): %#v", len(got), got)
	}
	if got[0].IP != "192.168.42.100" || got[0].Kind != "usb" {
		t.Fatalf("first address = %#v, want USB tethering first", got[0])
	}
	if got[1].IP != "192.168.0.120" || got[1].Kind != "ethernet" {
		t.Fatalf("second address = %#v, want default-route ethernet", got[1])
	}
	for _, address := range got {
		if address.IP == "172.20.0.1" {
			t.Fatalf("virtual adapter address should not be advertised: %#v", got)
		}
	}
}

func TestBuildNetworkAddressesFallsBackWhenOnlyVirtualAdaptersExist(t *testing.T) {
	adapters := []rawNetworkAdapter{{
		Name:        "vEthernet (Default Switch)",
		Description: "Hyper-V Virtual Ethernet Adapter",
		Up:          true,
		IPs:         []string{"172.20.0.1"},
	}}
	got := buildNetworkAddresses(adapters, "")
	if len(got) != 1 || got[0].IP != "172.20.0.1" {
		t.Fatalf("fallback addresses = %#v, want the virtual adapter", got)
	}
}

func TestNetworkAddressesManualOverrideComesFirst(t *testing.T) {
	got := networkAddresses("203.0.113.77")
	if len(got) == 0 {
		t.Fatal("networkAddresses returned no addresses")
	}
	if got[0].IP != "203.0.113.77" || got[0].Kind != "manual" || !got[0].Preferred {
		t.Fatalf("first address = %#v, want manual preferred address", got[0])
	}
}
