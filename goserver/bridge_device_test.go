package main

import "testing"

func TestDescribeClientDevice(t *testing.T) {
	tests := []struct {
		name      string
		userAgent string
		want      string
	}{
		{
			name:      "android chrome",
			userAgent: "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36",
			want:      "Android 手机 · Chrome",
		},
		{
			name:      "iphone safari",
			userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1",
			want:      "iPhone · Safari",
		},
		{
			name:      "windows edge",
			userAgent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0",
			want:      "Windows 电脑 · Edge",
		},
		{
			name:      "empty",
			userAgent: "",
			want:      "未知设备",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := describeClientDevice(test.userAgent); got != test.want {
				t.Fatalf("describeClientDevice() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestBridgeStatusIncludesConnectedDevice(t *testing.T) {
	bridge := NewBridge("token", "", false, "", "", nil)
	bridge.mu.Lock()
	bridge.ws = &wsClient{}
	bridge.connectedFrom = "192.0.2.20:38326"
	bridge.connectedUser = "Android 手机 · Chrome"
	bridge.mu.Unlock()

	status := bridge.Status()
	if status["connected"] != true {
		t.Fatalf("connected = %v, want true", status["connected"])
	}
	if status["client"] != "192.0.2.20:38326" {
		t.Fatalf("client = %v", status["client"])
	}
	if status["clientDevice"] != "Android 手机 · Chrome" {
		t.Fatalf("clientDevice = %v", status["clientDevice"])
	}
}
