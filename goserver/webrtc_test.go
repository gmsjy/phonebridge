package main

import (
	"sync"
	"testing"
	"time"
)

func TestWebRTCConfigFollowsCodecMode(t *testing.T) {
	autoBridge := NewBridgeWithCodec("token", "", false, "", "", nil, codecModeAuto)
	config := autoBridge.configMessage()
	webrtcConfig, ok := config["webrtc"].(map[string]any)
	if !ok {
		t.Fatalf("config webrtc = %#v, want capability map", config["webrtc"])
	}
	if webrtcConfig["enabled"] != true {
		t.Fatalf("webrtc enabled = %v, want true", webrtcConfig["enabled"])
	}

	pcmBridge := NewBridgeWithCodec("token", "", false, "", "", nil, codecModePCM)
	config = pcmBridge.configMessage()
	if _, exists := config["webrtc"]; exists {
		t.Fatal("PCM-only config must not advertise WebRTC")
	}
}

func TestWebRTCReorderBufferPreservesOrderAcrossWrap(t *testing.T) {
	var mu sync.Mutex
	var received []reorderedPacket
	buffer := newRTPReorderBuffer(20*time.Millisecond, func(seq uint32, payload []byte) {
		mu.Lock()
		received = append(received, reorderedPacket{seq: seq, payload: append([]byte(nil), payload...)})
		mu.Unlock()
	})
	defer buffer.Close()

	buffer.Push(65535, []byte("a"))
	buffer.Push(1, []byte("c"))
	buffer.Push(0, []byte("b"))

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 3 {
		t.Fatalf("received %d packets, want 3", len(received))
	}
	want := []uint32{65535, 0, 1}
	for i, seq := range want {
		if received[i].seq != seq {
			t.Fatalf("packet %d seq = %d, want %d", i, received[i].seq, seq)
		}
	}
}

func TestWebRTCReorderBufferFlushesTimedGap(t *testing.T) {
	received := make(chan uint32, 4)
	buffer := newRTPReorderBuffer(15*time.Millisecond, func(seq uint32, _ []byte) {
		received <- seq
	})
	defer buffer.Close()

	buffer.Push(10, []byte("first"))
	buffer.Push(12, []byte("after-gap"))
	if seq := <-received; seq != 10 {
		t.Fatalf("first seq = %d, want 10", seq)
	}

	select {
	case seq := <-received:
		if seq != 12 {
			t.Fatalf("flushed seq = %d, want 12", seq)
		}
	case <-time.After(time.Second):
		t.Fatal("reorder buffer did not flush a missing packet gap")
	}
}
