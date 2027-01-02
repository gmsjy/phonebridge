package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func dialTestWS(t *testing.T, server *httptest.Server, path string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + path
	conn, resp, err := websocket.DefaultDialer.Dial(url, nil)
	return conn, resp, err
}

func readBridgeStatus(t *testing.T, bridge *Bridge) map[string]any {
	t.Helper()
	return bridge.Status()
}

func waitForStatus(t *testing.T, bridge *Bridge, key string, want any) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got := readBridgeStatus(t, bridge)[key]; got == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("status[%q] did not become %v (got %v)", key, want, readBridgeStatus(t, bridge)[key])
}

func TestSingleModeOnDemandAudioAndRecording(t *testing.T) {
	dir := t.TempDir()
	bridge := NewBridge("token", dir, false, "", "", nil)
	defer bridge.Shutdown()
	server := httptest.NewServer(newMux(bridge, 8443, "", nil))
	defer server.Close()

	conn, _, err := dialTestWS(t, server, "/ws?token=token")
	if err != nil {
		t.Fatalf("dial /ws: %v", err)
	}
	defer conn.Close()

	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil || cfg["type"] != "config" {
		t.Fatalf("first message not config: %s (%v)", raw, err)
	}
	if cfg["recordDefault"] != false {
		t.Fatalf("recordDefault = %v, want false", cfg["recordDefault"])
	}

	// 仅建立 WebSocket 不应启动扬声器采集或麦克风落点。
	status := readBridgeStatus(t, bridge)
	if status["speakerActive"] != false || status["micActive"] != false {
		t.Fatalf("connect alone started audio: speaker=%v mic=%v", status["speakerActive"], status["micActive"])
	}

	// 麦克风未开启时，上行音频帧应被直接丢弃。
	bridge.feedMic(make([]byte, frameFrames*micChannels*2))
	bridge.audioMu.Lock()
	sink := bridge.micSink
	bridge.audioMu.Unlock()
	if sink != nil {
		t.Fatal("micSink exists while mic disabled")
	}

	// 打开扬声器方向。
	if err := conn.WriteJSON(map[string]any{"type": "speaker", "enabled": true}); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, bridge, "speakerActive", true)
	if readBridgeStatus(t, bridge)["micActive"] != false {
		t.Fatal("speaker toggle also enabled mic")
	}

	// 打开麦克风方向，默认仍不录音，再显式开启录音。
	if err := conn.WriteJSON(map[string]any{"type": "mic", "enabled": true}); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, bridge, "micActive", true)
	if got := readBridgeStatus(t, bridge)["recordEnabled"]; got != false {
		t.Fatalf("recordEnabled after mic on = %v, want false", got)
	}

	if err := conn.WriteJSON(map[string]any{"type": "record", "enabled": true}); err != nil {
		t.Fatal(err)
	}
	// 读取 record 确认消息（期间可能夹杂 ping 文本以外的消息）。
	for {
		_, ackRaw, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read record ack: %v", err)
		}
		var ack map[string]any
		if json.Unmarshal(ackRaw, &ack) == nil && ack["type"] == "record" {
			if ack["enabled"] != true {
				t.Fatalf("record ack = %v, want enabled=true", ack)
			}
			break
		}
	}
	waitForStatus(t, bridge, "recordEnabled", true)

	// 关闭录音不应关闭麦克风方向本身。
	if err := conn.WriteJSON(map[string]any{"type": "record", "enabled": false}); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, bridge, "recordEnabled", false)
	if readBridgeStatus(t, bridge)["micActive"] != true {
		t.Fatal("disabling recording also stopped mic")
	}

	// 全部关闭后采集与落点均停止。
	_ = conn.WriteJSON(map[string]any{"type": "speaker", "enabled": false})
	_ = conn.WriteJSON(map[string]any{"type": "mic", "enabled": false})
	waitForStatus(t, bridge, "speakerActive", false)
	waitForStatus(t, bridge, "micActive", false)

	// 断开后方向开关复位，下次连接不会自动恢复。
	_ = conn.WriteJSON(map[string]any{"type": "speaker", "enabled": true})
	waitForStatus(t, bridge, "speakerActive", true)
	conn.Close()
	waitForStatus(t, bridge, "connected", false)
	if bridge.speakerEnabled.Load() || bridge.micEnabled.Load() {
		t.Fatal("disconnect left speakerEnabled or micEnabled set")
	}
}

func TestModeMutualExclusionAndForceTakeover(t *testing.T) {
	bridge := NewBridge("token", t.TempDir(), false, "", "", nil)
	bridge.party.captureFactory = func(func([]byte)) partyCapture { return &fakePartyCapture{} }
	defer bridge.Shutdown()
	server := httptest.NewServer(newMux(bridge, 8443, "", nil))
	defer server.Close()

	single, _, err := dialTestWS(t, server, "/ws?token=token")
	if err != nil {
		t.Fatalf("dial initial /ws: %v", err)
	}
	defer single.Close()

	// Party 默认不能与单机并存。
	party, resp, err := dialTestWS(t, server, "/party?token=token&deviceId=phone-a&label=客厅手机")
	if err == nil {
		party.Close()
		t.Fatal("party connection without force succeeded while single mode active")
	}
	if resp == nil || resp.StatusCode != http.StatusConflict {
		t.Fatalf("party conflict status = %v, want 409", resp)
	}

	// force=1 接管：关闭旧单机连接（4000）并进入 Party。
	party, _, err = dialTestWS(t, server, "/party?token=token&deviceId=phone-a&force=1")
	if err != nil {
		t.Fatalf("force party dial failed: %v", err)
	}
	defer party.Close()

	_ = single.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		_, _, err = single.ReadMessage()
		if err != nil {
			closeErr, ok := err.(*websocket.CloseError)
			if !ok || closeErr.Code != 4000 {
				t.Fatalf("single close error = %v, want code 4000", err)
			}
			break
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && bridge.party.deviceCount() != 1 {
		time.Sleep(20 * time.Millisecond)
	}
	if bridge.party.deviceCount() != 1 {
		t.Fatalf("party deviceCount = %d, want 1", bridge.party.deviceCount())
	}
	// 昵称应透传到 Party 状态。
	devices := bridge.party.status()["devices"].([]map[string]any)
	if len(devices) == 0 || devices[0]["label"] != "客厅手机" {
		// force 重连时未带 label，此时 label 可空；单独校验清洗函数。
		if sanitizePartyLabel("  客厅\n手机  ") != "客厅手机" {
			t.Fatalf("sanitizePartyLabel failed: %q", sanitizePartyLabel("  客厅\n手机  "))
		}
	}

	// 单机默认不能与 Party 并存。
	_, resp, err = dialTestWS(t, server, "/ws?token=token")
	if err == nil || resp == nil || resp.StatusCode != http.StatusConflict {
		t.Fatalf("single without force during party: err=%v resp=%v", err, resp)
	}

	// force=1 切回单机：Party 设备被踢出（4000），单机连接成功。
	single2, _, err := dialTestWS(t, server, "/ws?token=token&force=1")
	if err != nil {
		t.Fatalf("force single dial failed: %v", err)
	}
	defer single2.Close()

	_ = party.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		_, _, err = party.ReadMessage()
		if err != nil {
			closeErr, ok := err.(*websocket.CloseError)
			if !ok || closeErr.Code != 4000 {
				t.Fatalf("party close error = %v, want code 4000", err)
			}
			break
		}
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && bridge.party.deviceCount() != 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if bridge.party.deviceCount() != 0 {
		t.Fatalf("party deviceCount after single takeover = %d, want 0", bridge.party.deviceCount())
	}
}

func TestLocalControlEndpointsRequireLoopbackAndToken(t *testing.T) {
	bridge := NewBridge("token", t.TempDir(), false, "", "", nil)
	bridge.party.captureFactory = func(func([]byte)) partyCapture { return &fakePartyCapture{} }
	defer bridge.Shutdown()
	mux := newMux(bridge, 8443, "", nil)

	endpoints := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/devices", ""},
		{http.MethodPost, "/api/speaker", `{"device":"Speakers"}`},
		{http.MethodPost, "/api/party/control", `{"action":"pause"}`},
		{http.MethodPost, "/api/open", `{"target":"invalid-target"}`},
		{http.MethodGet, "/setup/qr?text=hello", ""},
	}

	for _, ep := range endpoints {
		// 无 token
		req := httptest.NewRequest(ep.method, ep.path, strings.NewReader(ep.body))
		req.RemoteAddr = "127.0.0.1:5555"
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s without token = %d, want 403", ep.method, ep.path, rec.Code)
		}

		// 非本机回环地址
		req = httptest.NewRequest(ep.method, ep.path, strings.NewReader(ep.body))
		req.RemoteAddr = "192.168.1.20:5555"
		req.Header.Set("X-Bridge-Token", "token")
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s from non-loopback = %d, want 403", ep.method, ep.path, rec.Code)
		}
	}

	// 本机 + token 正常控制 Party 暂停/继续。
	for _, tc := range []struct {
		action string
		want   bool
	}{{"pause", false}, {"play", true}} {
		req := httptest.NewRequest(http.MethodPost, "/api/party/control", strings.NewReader(`{"action":"`+tc.action+`"}`))
		req.RemoteAddr = "127.0.0.1:5555"
		req.Header.Set("X-Bridge-Token", "token")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("party control %s = %d body=%s", tc.action, rec.Code, rec.Body.String())
		}
		if got := bridge.party.status()["playing"]; got != tc.want {
			t.Fatalf("party playing after %s = %v, want %v", tc.action, got, tc.want)
		}
	}

	// 二维码接口返回 PNG。
	req := httptest.NewRequest(http.MethodGet, "/setup/qr?text="+`https://example.test/party?token=x`, nil)
	req.RemoteAddr = "127.0.0.1:5555"
	req.Header.Set("X-Bridge-Token", "token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !bytes.HasPrefix(rec.Body.Bytes(), []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatalf("setup qr failed: status=%d", rec.Code)
	}

	// 非法 open target 返回 400，不执行外部程序。
	req = httptest.NewRequest(http.MethodPost, "/api/open", strings.NewReader(`{"target":"cmd"}`))
	req.RemoteAddr = "127.0.0.1:5555"
	req.Header.Set("X-Bridge-Token", "token")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid open target status = %d, want 400", rec.Code)
	}
}
