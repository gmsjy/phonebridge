package main

import (
	"net"
	"sort"
	"strings"
	"time"
)

type networkAddress struct {
	Interface   string `json:"interface"`
	Description string `json:"description,omitempty"`
	IP          string `json:"ip"`
	Kind        string `json:"kind"`
	Preferred   bool   `json:"preferred,omitempty"`
}

type rawNetworkAdapter struct {
	Name        string
	Description string
	Up          bool
	Loopback    bool
	IPs         []string
}

// networkAddresses returns all usable local IPv4 addresses, preferring USB
// tethering first, then the default-route adapter, then other physical links.
func networkAddresses(advertiseIP string) []networkAddress {
	list := listNetworkAddresses()
	advertiseIP = strings.TrimSpace(advertiseIP)
	for i := range list {
		list[i].Preferred = false
	}
	if advertiseIP != "" {
		matched := -1
		for i := range list {
			if list[i].IP == advertiseIP {
				matched = i
				break
			}
		}
		if matched >= 0 {
			item := list[matched]
			item.Preferred = true
			reordered := make([]networkAddress, 0, len(list))
			reordered = append(reordered, item)
			reordered = append(reordered, list[:matched]...)
			reordered = append(reordered, list[matched+1:]...)
			list = reordered
		} else if ip := net.ParseIP(advertiseIP).To4(); ip != nil && !ip.IsLoopback() && !ip.IsUnspecified() {
			item := networkAddress{
				Interface: "手动指定",
				IP:        ip.String(),
				Kind:      "manual",
				Preferred: true,
			}
			list = append([]networkAddress{item}, list...)
		}
	} else if len(list) > 0 {
		list[0].Preferred = true
	}
	if len(list) == 0 {
		return []networkAddress{{
			Interface: "本机",
			IP:        "127.0.0.1",
			Kind:      "loopback",
			Preferred: true,
		}}
	}
	return list
}

func listNetworkAddresses() []networkAddress {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	descriptions := adapterDescriptions()
	raw := make([]rawNetworkAdapter, 0, len(ifaces))
	for _, iface := range ifaces {
		item := rawNetworkAdapter{
			Name:        iface.Name,
			Description: descriptions[iface.Name],
			Up:          iface.Flags&net.FlagUp != 0,
			Loopback:    iface.Flags&net.FlagLoopback != 0,
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			if ip4 := usableIPv4(ipNet.IP); ip4 != nil {
				item.IPs = append(item.IPs, ip4.String())
			}
		}
		raw = append(raw, item)
	}
	return buildNetworkAddresses(raw, defaultRouteIP())
}

func buildNetworkAddresses(adapters []rawNetworkAdapter, defaultIP string) []networkAddress {
	var usable, virtual []networkAddress
	seen := make(map[string]bool)
	for _, adapter := range adapters {
		if !adapter.Up || adapter.Loopback {
			continue
		}
		kind := classifyAdapter(adapter.Name, adapter.Description)
		for _, ip := range adapter.IPs {
			parsed := net.ParseIP(ip).To4()
			if parsed == nil || seen[parsed.String()] {
				continue
			}
			seen[parsed.String()] = true
			item := networkAddress{
				Interface:   adapter.Name,
				Description: adapter.Description,
				IP:          parsed.String(),
				Kind:        kind,
			}
			if kind == "virtual" {
				virtual = append(virtual, item)
			} else {
				usable = append(usable, item)
			}
		}
	}
	if len(usable) == 0 {
		usable = virtual
	}
	sort.SliceStable(usable, func(i, j int) bool {
		left, right := usable[i], usable[j]
		leftUSB := left.Kind == "usb"
		rightUSB := right.Kind == "usb"
		if leftUSB != rightUSB {
			return leftUSB
		}
		if left.IP == defaultIP && right.IP != defaultIP {
			return true
		}
		if right.IP == defaultIP && left.IP != defaultIP {
			return false
		}
		leftRank, rightRank := networkKindRank(left.Kind), networkKindRank(right.Kind)
		if leftRank != rightRank {
			return leftRank < rightRank
		}
		return left.IP < right.IP
	})
	return usable
}

func usableIPv4(ip net.IP) net.IP {
	ip4 := ip.To4()
	if ip4 == nil || ip4.IsLoopback() || ip4.IsUnspecified() ||
		ip4.IsMulticast() || ip4.IsLinkLocalUnicast() {
		return nil
	}
	return ip4
}

func defaultRouteIP() string {
	conn, err := net.DialTimeout("udp4", "8.8.8.8:80", 800*time.Millisecond)
	if err != nil {
		return ""
	}
	defer conn.Close()
	addr, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok {
		return ""
	}
	ip4 := addr.IP.To4()
	if ip4 == nil || ip4.IsUnspecified() {
		return ""
	}
	return ip4.String()
}

func classifyAdapter(name, description string) string {
	value := strings.ToLower(strings.TrimSpace(name + " " + description))
	if containsAny(value,
		"hyper-v", "vethernet", "virtual switch", "vswitch", "default switch",
		"virtualbox", "vmware", "vmnet", "wsl", "docker", "loopback",
		"tap-windows", "openvpn", "tailscale", "zerotier", "wireguard",
		"npcap", "wan miniport",
	) {
		return "virtual"
	}
	if containsAny(value,
		"rndis", "remote ndis", "usb tether", "android", "iphone", "ipad",
		"apple mobile device ethernet", "usb ethernet", "usb gbe", "usb lan",
		"usb 10/100", "usb to", "usb-to",
	) {
		return "usb"
	}
	if containsAny(value, "wi-fi", "wifi", "wlan", "wireless", "802.11") {
		return "wifi"
	}
	if containsAny(value, "ethernet", "以太网", "gbe", "gigabit", "802.3") {
		return "ethernet"
	}
	return "other"
}

func containsAny(value string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(value, needle) {
			return true
		}
	}
	return false
}

func networkKindRank(kind string) int {
	switch kind {
	case "usb":
		return 0
	case "ethernet":
		return 1
	case "wifi":
		return 2
	default:
		return 3
	}
}

func networkKindLabel(kind string) string {
	switch kind {
	case "usb":
		return "USB 网络共享"
	case "ethernet":
		return "有线局域网"
	case "wifi":
		return "Wi-Fi"
	case "manual":
		return "手动指定"
	case "loopback":
		return "本机"
	default:
		return "其他网络"
	}
}

func networkIPList(addresses []networkAddress) []string {
	out := make([]string, 0, len(addresses))
	for _, address := range addresses {
		out = append(out, address.IP)
	}
	return out
}

func interfaceNameForIP(ip string) string {
	for _, address := range listNetworkAddresses() {
		if address.IP == ip {
			return address.Interface
		}
	}
	return ""
}
