package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestFinishClientSessionKeepsSlotReservedUntilCleanupCompletes(t *testing.T) {
	bridge := NewBridge("token", "", false, "", "", nil)
	client := &wsClient{}
	bridge.mu.Lock()
	bridge.ws = client
	bridge.mu.Unlock()

	cleaned := false
	bridge.finishClientSession(client, func() {
		cleaned = true
		if bridge.reserveConnection() {
			t.Fatal("connection slot was released before audio cleanup completed")
		}
	})

	if !cleaned {
		t.Fatal("cleanup callback was not called")
	}
	if !bridge.reserveConnection() {
		t.Fatal("connection slot was not released after cleanup")
	}
}

func TestFinishClientSessionDoesNotClearNewerClient(t *testing.T) {
	bridge := NewBridge("token", "", false, "", "", nil)
	oldClient := &wsClient{}
	newClient := &wsClient{}
	bridge.mu.Lock()
	bridge.ws = newClient
	bridge.mu.Unlock()

	bridge.finishClientSession(oldClient, func() {})

	if got := bridge.currentClient(); got != newClient {
		t.Fatal("cleanup of an old client cleared the active client")
	}
}

func TestWSHeartbeatSendsProtocolPings(t *testing.T) {
	pings := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		conn.SetPingHandler(func(data string) error {
			select {
			case pings <- struct{}{}:
			default:
			}
			return conn.WriteControl(websocket.PongMessage, []byte(data), time.Now().Add(time.Second))
		})
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer server.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &wsClient{conn: conn}

	stop := startWSHeartbeatEvery(client, 10*time.Millisecond)
	select {
	case <-pings:
	case <-time.After(time.Second):
		stop()
		client.close()
		t.Fatal("heartbeat did not send a protocol ping")
	}
	stop()
	client.close()
}

func TestBridgeShutdownClearsClientAfterAudioCleanup(t *testing.T) {
	bridge := NewBridge("token", "", false, "", "", nil)
	client := &wsClient{}
	bridge.mu.Lock()
	bridge.ws = client
	bridge.mu.Unlock()

	bridge.Shutdown()

	if got := bridge.currentClient(); got != nil {
		t.Fatal("shutdown did not clear the active client")
	}
}
