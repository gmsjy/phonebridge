package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	webassets "phonebridge/web"

	"github.com/gorilla/websocket"
)

const (
	wsWriteTimeout     = 3 * time.Second
	wsPongWait         = 45 * time.Second
	wsPingInterval     = 15 * time.Second
	speakerQueueFrames = 16
)

type wsClient struct {
	conn      *websocket.Conn
	mu        sync.Mutex
	closeOnce sync.Once
	audio     *codecSession
}

func (c *wsClient) writeText(text string) error {
	return c.write(websocket.TextMessage, []byte(text))
}

func (c *wsClient) writeBinary(data []byte) error {
	return c.write(websocket.BinaryMessage, data)
}

func (c *wsClient) write(messageType int, data []byte) error {
	if c.conn == nil {
		return fmt.Errorf("websocket is not initialized")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	return c.conn.WriteMessage(messageType, data)
}

func (c *wsClient) ping() error {
	if c.conn == nil {
		return fmt.Errorf("websocket is not initialized")
	}
	return c.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(wsWriteTimeout))
}

func (c *wsClient) close() {
	c.closeOnce.Do(func() {
		if c.conn != nil {
			_ = c.conn.Close()
		}
	})
}

func startWSHeartbeat(client *wsClient) func() {
	return startWSHeartbeatEvery(client, wsPingInterval)
}

func startWSHeartbeatEvery(client *wsClient, interval time.Duration) func() {
	if interval <= 0 {
		interval = wsPingInterval
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if err := client.ping(); err != nil {
					client.close()
					return
				}
			}
		}
	}()
	return func() {
		close(stop)
		<-done
	}
}

// Bridge owns the current phone connection, audio pipelines and shared state.
type Bridge struct {
	token       string
	recordDir   string
	record      bool
	speakerName string
	virtualName string
	denoiser    *Denoiser
	codecMode   string

	mu            sync.Mutex
	ws            *wsClient
	connecting    bool
	connectedFrom string
	connectedUser string

	audioLifecycleMu sync.Mutex
	audioMu          sync.Mutex
	capture          *SpeakerCapture
	micSink          *MicSink
	lastCap          *SpeakerCapture
	lastSink         *MicSink
	queue            chan queuedSpeakerFrame
	pumpStop         chan struct{}
	pumpDone         chan struct{}
	queuedFrames     atomic.Int64
	sentFrames       atomic.Int64
	droppedFrames    atomic.Int64
	opusSentFrames   atomic.Int64
	opusRecvFrames   atomic.Int64
	opusPLCFrames    atomic.Int64
	opusSeqGaps      atomic.Int64
	opusDuplicates   atomic.Int64
	opusErrors       atomic.Int64
}

// NewBridge creates the runtime state.
func NewBridge(token, recordDir string, record bool, speakerName, virtualName string, denoiser *Denoiser) *Bridge {
	return NewBridgeWithCodec(token, recordDir, record, speakerName, virtualName, denoiser, codecModeAuto)
}

// NewBridgeWithCodec creates runtime state with an explicit codec policy.
// "auto" advertises Opus and falls back to PCM per client; "pcm" disables
// Opus entirely.
func NewBridgeWithCodec(token, recordDir string, record bool, speakerName, virtualName string, denoiser *Denoiser, codecMode string) *Bridge {
	return &Bridge{
		token:       token,
		recordDir:   recordDir,
		record:      record,
		speakerName: speakerName,
		virtualName: virtualName,
		denoiser:    denoiser,
		codecMode:   normalizeCodecMode(codecMode),
	}
}

func (b *Bridge) reserveConnection() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ws != nil || b.connecting {
		return false
	}
	b.connecting = true
	return true
}

func (b *Bridge) releaseReservation() {
	b.mu.Lock()
	b.connecting = false
	b.mu.Unlock()
}

// finishClientSession keeps the connection slot reserved until its audio
// pipeline has stopped, preventing a reconnect from racing with old cleanup.
func (b *Bridge) finishClientSession(client *wsClient, cleanup func()) {
	cleanup()
	b.mu.Lock()
	if b.ws == client {
		b.ws = nil
		b.connectedFrom = ""
		b.connectedUser = ""
	}
	b.mu.Unlock()
}

func (b *Bridge) currentClient() *wsClient {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ws
}

func (b *Bridge) startAudio() {
	b.audioLifecycleMu.Lock()
	defer b.audioLifecycleMu.Unlock()

	b.audioMu.Lock()
	if b.capture != nil {
		b.audioMu.Unlock()
		return
	}
	queue := make(chan queuedSpeakerFrame, speakerQueueFrames)
	stop := make(chan struct{})
	done := make(chan struct{})
	var captureSeq atomic.Uint32
	capture := NewSpeakerCapture(func(pcm []byte) {
		b.enqueue(queue, queuedSpeakerFrame{pcm: pcm, seq: captureSeq.Add(1)})
	}, b.speakerName)
	sink := NewMicSink(b.recordDir, b.record, b.virtualName, b.denoiser)
	b.capture = capture
	b.micSink = sink
	b.queue = queue
	b.pumpStop = stop
	b.pumpDone = done
	b.queuedFrames.Store(0)
	b.sentFrames.Store(0)
	b.droppedFrames.Store(0)
	b.opusSentFrames.Store(0)
	b.opusRecvFrames.Store(0)
	b.opusPLCFrames.Store(0)
	b.opusSeqGaps.Store(0)
	b.opusDuplicates.Store(0)
	b.opusErrors.Store(0)
	b.audioMu.Unlock()

	capture.Start()
	sink.Start()
	go b.pump(queue, stop, done)
}

func (b *Bridge) enqueue(queue chan queuedSpeakerFrame, frame queuedSpeakerFrame) {
	select {
	case queue <- frame:
		b.queuedFrames.Add(1)
	default:
		select {
		case <-queue:
			b.droppedFrames.Add(1)
		default:
		}
		select {
		case queue <- frame:
			b.queuedFrames.Add(1)
		default:
			b.droppedFrames.Add(1)
		}
	}
}

func (b *Bridge) pump(queue chan queuedSpeakerFrame, stop chan struct{}, done chan struct{}) {
	defer close(done)
	for {
		select {
		case <-stop:
			return
		case frame := <-queue:
			client := b.currentClient()
			if client == nil {
				b.droppedFrames.Add(1)
				continue
			}
			audio := client.audio
			if audio == nil {
				audio = newCodecSession()
			}
			message, usedOpus, encodeErr := audio.encodeSpeaker(frame)
			if encodeErr != nil {
				b.opusErrors.Add(1)
				log.Printf("Opus 发送降级：%v", encodeErr)
			}
			if err := client.writeBinary(message); err != nil {
				b.droppedFrames.Add(1)
				log.Printf("发送音频失败：%v", err)
				client.close()
				continue
			}
			b.sentFrames.Add(1)
			if usedOpus {
				b.opusSentFrames.Add(1)
			}
		}
	}
}

func (b *Bridge) stopAudio() {
	b.audioLifecycleMu.Lock()
	defer b.audioLifecycleMu.Unlock()

	b.audioMu.Lock()
	if b.capture == nil {
		b.audioMu.Unlock()
		return
	}
	capture, sink := b.capture, b.micSink
	stop, done := b.pumpStop, b.pumpDone
	b.lastCap = capture
	b.lastSink = sink
	b.capture = nil
	b.micSink = nil
	b.queue = nil
	b.pumpStop = nil
	b.pumpDone = nil
	b.audioMu.Unlock()

	close(stop)
	<-done
	capture.Stop()
	sink.Stop()
}

// Shutdown closes the active phone transport and stops all audio resources.
func (b *Bridge) Shutdown() {
	b.mu.Lock()
	client := b.ws
	b.mu.Unlock()
	if client != nil {
		client.close()
		b.finishClientSession(client, b.stopAudio)
		return
	}
	b.stopAudio()
}

func (b *Bridge) feedMic(pcm []byte) {
	b.audioMu.Lock()
	sink := b.micSink
	b.audioMu.Unlock()
	if sink != nil {
		sink.Feed(pcm)
	}
}

// Status returns the same runtime status shape as the original server, plus
// denoise information for diagnostics.
func (b *Bridge) Status() map[string]any {
	b.mu.Lock()
	connected := b.ws != nil
	client := b.connectedFrom
	clientDevice := b.connectedUser
	activeClient := b.ws
	b.mu.Unlock()

	speakerCodec, micCodec := codecPCM, codecPCM
	if activeClient != nil && activeClient.audio != nil {
		speakerCodec, micCodec = activeClient.audio.codecs()
	}

	b.audioMu.Lock()
	running := b.capture != nil
	capture := b.capture
	sink := b.micSink
	if capture == nil {
		capture = b.lastCap
	}
	if sink == nil {
		sink = b.lastSink
	}
	b.audioMu.Unlock()

	var captureDevice, captureError, micSinkLabel, micSinkError, recordFile string
	var capturedFrames, micFrames, micWritten int64
	if capture != nil {
		captureDevice = capture.DeviceLabel()
		captureError = capture.Err()
		capturedFrames = capture.Stats().FramesCaptured
	}
	if sink != nil {
		micSinkLabel = sink.Label()
		micSinkError = sink.Err()
		recordFile = sink.WAVPath()
		stats := sink.Stats()
		micFrames = stats.FramesReceived
		micWritten = stats.FramesWritten
	}
	strength := 0.0
	if b.denoiser != nil {
		strength = b.denoiser.Strength()
	}
	return map[string]any{
		"connected":       connected,
		"audioRunning":    running,
		"client":          client,
		"clientDevice":    clientDevice,
		"codecMode":       b.codecMode,
		"codecs":          b.advertisedCodecs(),
		"speakerCodec":    speakerCodec,
		"micCodec":        micCodec,
		"sampleRate":      sampleRate,
		"channels":        speakerChannels,
		"frameFrames":     frameFrames,
		"micChannels":     micChannels,
		"captureDevice":   captureDevice,
		"captureError":    nullableString(captureError),
		"micSink":         micSinkLabel,
		"micSinkError":    nullableString(micSinkError),
		"recordFile":      nullableString(recordFile),
		"virtualSpeaker":  b.virtualName,
		"capturedFrames":  capturedFrames,
		"queuedFrames":    b.queuedFrames.Load(),
		"sentFrames":      b.sentFrames.Load(),
		"droppedFrames":   b.droppedFrames.Load(),
		"opusSentFrames":  b.opusSentFrames.Load(),
		"opusRecvFrames":  b.opusRecvFrames.Load(),
		"opusPLCFrames":   b.opusPLCFrames.Load(),
		"opusSeqGaps":     b.opusSeqGaps.Load(),
		"opusDuplicates":  b.opusDuplicates.Load(),
		"opusErrors":      b.opusErrors.Load(),
		"micFrames":       micFrames,
		"micWritten":      micWritten,
		"denoiseEnabled":  b.denoiser != nil,
		"denoiseStrength": strength,
	}
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func newMux(b *Bridge, port int) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		data, err := webassets.Files.ReadFile("index.html")
		if err != nil {
			http.Error(w, "index not found", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(data)
	})
	staticFS, err := fs.Sub(webassets.Files, ".")
	if err != nil {
		panic(err)
	}
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticFS))))
	mux.HandleFunc("/sw.js", func(w http.ResponseWriter, r *http.Request) {
		data, err := webassets.Files.ReadFile("sw.js")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Service-Worker-Allowed", "/")
		_, _ = w.Write(data)
	})
	mux.HandleFunc("/manifest.json", func(w http.ResponseWriter, r *http.Request) {
		data, err := webassets.Files.ReadFile("manifest.json")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/manifest+json")
		_, _ = w.Write(data)
	})
	mux.HandleFunc("/setup", func(w http.ResponseWriter, r *http.Request) {
		if !isLoopback(r.RemoteAddr) {
			http.Error(w, "setup is available only on the PC", http.StatusForbidden)
			return
		}
		host := "127.0.0.1"
		if q := r.URL.Query().Get("host"); validHost(q) {
			host = q
		} else if ip := primaryLANIP(); ip != "" {
			host = ip
		}
		pagePort := port
		if q := r.URL.Query().Get("port"); q != "" {
			if n, err := strconv.Atoi(q); err == nil && n > 0 && n < 65536 {
				pagePort = n
			}
		}
		hostPort := net.JoinHostPort(host, strconv.Itoa(pagePort))
		url := fmt.Sprintf("https://%s/?token=%s", hostPort, b.token)
		html, err := renderSetupPage(url, b.token)
		if err != nil {
			http.Error(w, "failed to render QR", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
	})
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		if !tokenMatches(r, b.token) {
			http.Error(w, "forbidden: bad token", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(b.Status())
	})
	mux.HandleFunc("/ws", b.handleWebSocket)
	return mux
}

func isLoopback(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func validHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return true
	}
	for _, r := range host {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '.') {
			return false
		}
	}
	return !strings.Contains(host, "..")
}

func (b *Bridge) configMessage() map[string]any {
	message := map[string]any{
		"type":            "config",
		"protocolVersion": 2,
		"codecs":          b.advertisedCodecs(),
		"sampleRate":      sampleRate,
		"channels":        speakerChannels,
		"frameFrames":     frameFrames,
		"micChannels":     micChannels,
	}
	if b.opusEnabled() {
		message["opus"] = map[string]any{
			"frameMS":        frameMS,
			"speakerBitrate": opusSpeakerBitrate,
			"micBitrate":     opusMicBitrate,
		}
	}
	return message
}

func (b *Bridge) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	if !tokenMatches(r, b.token) {
		log.Printf("令牌无效，拒绝连接：%s", r.RemoteAddr)
		http.Error(w, "forbidden: bad token", http.StatusForbidden)
		return
	}
	if !b.reserveConnection() {
		log.Printf("已有手机连接，拒绝新连接：%s", r.RemoteAddr)
		http.Error(w, "conflict: another phone is connected", http.StatusConflict)
		return
	}
	upgrader := websocket.Upgrader{
		ReadBufferSize:  4096,
		WriteBufferSize: 4096,
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		b.releaseReservation()
		log.Printf("WebSocket 升级失败：%v", err)
		return
	}

	client := &wsClient{conn: conn, audio: newCodecSession()}
	b.mu.Lock()
	b.ws = client
	b.connecting = false
	b.connectedFrom = r.RemoteAddr
	b.connectedUser = describeClientDevice(r.UserAgent())
	b.mu.Unlock()

	stopHeartbeat := startWSHeartbeat(client)
	defer func() {
		client.close()
		stopHeartbeat()
		b.finishClientSession(client, b.stopAudio)
		log.Printf("手机已断开")
	}()
	b.startAudio()
	log.Printf("手机已连接：%s", r.RemoteAddr)

	conn.SetReadLimit(4096)
	_ = conn.SetReadDeadline(time.Now().Add(wsPongWait))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(wsPongWait))
	})
	cfg, _ := json.Marshal(b.configMessage())
	if err := client.writeText(string(cfg)); err != nil {
		return
	}

	for {
		messageType, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		_ = conn.SetReadDeadline(time.Now().Add(wsPongWait))
		switch messageType {
		case websocket.BinaryMessage:
			if len(data) >= 2 && data[0] == audioMessagePCMToServer {
				payload := data[1:]
				if len(payload) != micFrameBytes {
					log.Printf("丢弃异常麦克风帧：%d 字节", len(payload))
					continue
				}
				b.feedMic(payload)
			} else if len(data) >= opusHeaderBytes+1 && data[0] == audioMessageOpusToServer {
				b.handleOpusMicFrame(client, data)
			}
		case websocket.TextMessage:
			b.handleTextMessage(client, data)
		}
	}
}

func (b *Bridge) handleOpusMicFrame(client *wsClient, message []byte) {
	if client.audio == nil {
		return
	}
	if !b.opusEnabled() {
		b.opusErrors.Add(1)
		return
	}
	frames, stats, err := client.audio.decodeMicOpus(message)
	for _, frame := range frames {
		b.feedMic(frame)
	}
	b.opusSeqGaps.Add(int64(stats.gaps))
	b.opusPLCFrames.Add(int64(stats.plcFrames))
	b.opusDuplicates.Add(int64(stats.duplicates))
	if err != nil {
		b.opusErrors.Add(1)
		log.Printf("接收 Opus 麦克风帧失败：%v", err)
		return
	}
	if stats.duplicates == 0 {
		b.opusRecvFrames.Add(1)
	}
}

func describeClientDevice(userAgent string) string {
	ua := strings.ToLower(userAgent)
	device := "未知设备"
	switch {
	case strings.Contains(ua, "iphone"):
		device = "iPhone"
	case strings.Contains(ua, "ipad"):
		device = "iPad"
	case strings.Contains(ua, "android"):
		device = "Android 手机"
	case strings.Contains(ua, "windows"):
		device = "Windows 电脑"
	case strings.Contains(ua, "macintosh") || strings.Contains(ua, "mac os x"):
		device = "Mac"
	case strings.Contains(ua, "linux"):
		device = "Linux 设备"
	}

	browser := ""
	switch {
	case strings.Contains(ua, "edg/"):
		browser = "Edge"
	case strings.Contains(ua, "opr/") || strings.Contains(ua, "opera"):
		browser = "Opera"
	case strings.Contains(ua, "firefox/"):
		browser = "Firefox"
	case strings.Contains(ua, "chrome/") || strings.Contains(ua, "crios/"):
		browser = "Chrome"
	case strings.Contains(ua, "safari/"):
		browser = "Safari"
	}
	if browser == "" {
		return device
	}
	return device + " · " + browser
}

func (b *Bridge) handleTextMessage(client *wsClient, data []byte) {
	var msg struct {
		Type    string          `json:"type"`
		Action  string          `json:"action"`
		Speaker string          `json:"speaker"`
		Mic     string          `json:"mic"`
		T       json.RawMessage `json:"t"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		return
	}
	switch msg.Type {
	case "negotiate":
		if client.audio == nil {
			client.audio = newCodecSession()
		}
		speaker, mic := client.audio.negotiate(msg.Speaker, msg.Mic, b.opusEnabled())
		reply, _ := json.Marshal(map[string]any{
			"type":    "negotiated",
			"speaker": speaker,
			"mic":     mic,
		})
		_ = client.writeText(string(reply))
	case "ping":
		var t any
		if len(msg.T) > 0 {
			t = msg.T
		}
		reply, _ := json.Marshal(map[string]any{"type": "pong", "t": t})
		_ = client.writeText(string(reply))
	case "media-control":
		if msg.Action != "toggle" {
			return
		}
		ack, _ := json.Marshal(map[string]any{
			"type":    "media-control",
			"action":  "toggle",
			"ok":      false,
			"message": "媒体控制执行中",
		})
		_ = client.writeText(string(ack))
		ok, message := togglePlayPause()
		if !ok {
			log.Printf("媒体控制失败：%s", message)
		}
		result, _ := json.Marshal(map[string]any{
			"type":    "media-control",
			"action":  "toggle",
			"ok":      ok,
			"message": message,
		})
		_ = client.writeText(string(result))
	}
}
