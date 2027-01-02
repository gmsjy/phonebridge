package main

import (
	"encoding/json"
	"errors"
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
	qrcode "github.com/skip2/go-qrcode"
)

const (
	wsWriteTimeout     = 3 * time.Second
	wsPongWait         = 45 * time.Second
	wsPingInterval     = 15 * time.Second
	wsReadLimit        = 64 * 1024
	speakerQueueFrames = 6
	maxSpeakerFrameAge = 120 * time.Millisecond
)

type wsClient struct {
	conn       *websocket.Conn
	mu         sync.Mutex
	closeOnce  sync.Once
	audio      *codecSession
	rtcMu      sync.Mutex
	rtc        *webrtcSession
	rtcOfferMu sync.Mutex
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

// closeWithReason sends a WebSocket close frame before closing the underlying
// transport, so browsers can distinguish a deliberate mode takeover (4000)
// from a transient network drop.
func (c *wsClient) closeWithReason(code int, reason string) {
	c.closeOnce.Do(func() {
		if c.conn != nil {
			_ = c.conn.WriteControl(
				websocket.CloseMessage,
				websocket.FormatCloseMessage(code, reason),
				time.Now().Add(time.Second),
			)
		}
		rtc := c.detachRTC()
		if rtc != nil {
			rtc.Close()
		}
		if c.conn != nil {
			_ = c.conn.Close()
		}
	})
}

func (c *wsClient) close() {
	c.closeOnce.Do(func() {
		rtc := c.detachRTC()
		if rtc != nil {
			rtc.Close()
		}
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
	// micSinkTarget mirrors the virtualName value the running micSink was
	// created with, so setMicSinkDevice knows when the playback loop needs a
	// full rebuild instead of a hot swap. Guarded by mu.
	micSinkTarget string
	denoiser      *Denoiser
	agc           *MicAGC
	opusLossRate  int
	codecMode     string
	advertiseIP   string

	mu                  sync.Mutex
	browserNS           bool
	baseDenoiseStrength float64
	ws                  *wsClient
	connecting          bool
	connectedFrom       string
	connectedUser       string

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
	staleFrames      atomic.Int64
	opusSentFrames   atomic.Int64
	opusRecvFrames   atomic.Int64
	opusPLCFrames    atomic.Int64
	opusFECFrames    atomic.Int64
	opusSeqGaps      atomic.Int64
	opusDuplicates   atomic.Int64
	opusErrors       atomic.Int64
	rtcSpeakerFrames atomic.Int64
	rtcMicFrames     atomic.Int64
	rtcErrors        atomic.Int64
	party            *PartyHub

	speakerEnabled atomic.Bool
	micEnabled     atomic.Bool
	sessionRecord  atomic.Bool

	// Local silence: while the phone plays computer audio, mute every active
	// render endpoint, including the loopback capture source. Endpoint mute
	// only silences physical speaker output; WASAPI loopback and VB-Cable
	// pass-through both tap pre-mute audio and keep working while muted
	// (verified empirically on Realtek and CABLE Input). localMuted holds the
	// IDs this feature muted (for exact restore); localMutedNames is its
	// display form. localMuteSkipped is retained for API compatibility and
	// is always false.
	localMuteEnabled atomic.Bool
	localMuteMu      sync.Mutex
	localMuted       map[string]bool
	localMutedNames  []string
	localMuteSkipped bool

	captureGeneration atomic.Uint32
}

// NewBridge creates the runtime state.
func NewBridge(token, recordDir string, record bool, speakerName, virtualName string, denoiser *Denoiser) *Bridge {
	return NewBridgeWithCodec(token, recordDir, record, speakerName, virtualName, denoiser, codecModeAuto)
}

// NewBridgeWithCodec creates runtime state with an explicit codec policy.
// "auto" advertises Opus and falls back to PCM per client; "pcm" disables
// Opus entirely.
func NewBridgeWithCodec(token, recordDir string, record bool, speakerName, virtualName string, denoiser *Denoiser, codecMode string) *Bridge {
	bridge := &Bridge{
		token:       token,
		recordDir:   recordDir,
		record:      record,
		speakerName: speakerName,
		virtualName: virtualName,
		denoiser:    denoiser,
		codecMode:   normalizeCodecMode(codecMode),
	}
	bridge.sessionRecord.Store(record)
	bridge.localMuteEnabled.Store(true)
	if denoiser != nil {
		bridge.baseDenoiseStrength = denoiser.Strength()
	}
	bridge.party = newPartyHub(partyHubConfig{
		token:       token,
		speakerName: speakerName,
		opusEnabled: bridge.opusEnabled(),
	})
	return bridge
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
	b.setBrowserNoiseSuppression(false)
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

// syncAudioState reconciles the single-client capture and microphone sink with
// the explicit speaker/mic switches reported by the phone. Mere WebSocket or
// WebRTC connectivity never starts capture or recording by itself.
func (b *Bridge) syncAudioState() {
	b.audioLifecycleMu.Lock()
	defer b.audioLifecycleMu.Unlock()

	if b.speakerEnabled.Load() {
		b.startCaptureLocked()
	} else {
		b.stopCaptureLocked()
	}
	if b.micEnabled.Load() {
		b.startMicSinkLocked()
	} else {
		b.stopMicSinkLocked()
	}
}

func (b *Bridge) startCaptureLocked() {
	b.audioMu.Lock()
	if b.capture != nil {
		b.audioMu.Unlock()
		return
	}
	b.audioMu.Unlock()

	b.mu.Lock()
	speakerName := b.speakerName
	b.mu.Unlock()

	queue := make(chan queuedSpeakerFrame, speakerQueueFrames)
	stop := make(chan struct{})
	done := make(chan struct{})
	var captureSeq atomic.Uint32
	capture := NewSpeakerCapture(func(pcm []byte) {
		if !b.speakerEnabled.Load() {
			return
		}
		frame := queuedSpeakerFrame{
			pcm:        pcm,
			seq:        captureSeq.Add(1),
			capturedAt: time.Now(),
		}
		if b.sendSpeakerOverWebRTC(frame) {
			return
		}
		b.enqueue(queue, frame)
	}, speakerName)

	b.audioMu.Lock()
	if b.capture != nil {
		b.audioMu.Unlock()
		capture.Stop()
		return
	}
	b.capture = capture
	b.queue = queue
	b.pumpStop = stop
	b.pumpDone = done
	b.queuedFrames.Store(0)
	b.sentFrames.Store(0)
	b.droppedFrames.Store(0)
	b.staleFrames.Store(0)
	b.opusSentFrames.Store(0)
	b.rtcSpeakerFrames.Store(0)
	b.audioMu.Unlock()

	capture.Start()
	go b.pump(queue, stop, done)
	gen := b.captureGeneration.Add(1)
	go b.refreshLocalSilence(gen)
}

func (b *Bridge) stopCaptureLocked() {
	b.audioMu.Lock()
	if b.capture == nil {
		b.audioMu.Unlock()
		return
	}
	capture := b.capture
	stop, done := b.pumpStop, b.pumpDone
	b.lastCap = capture
	b.capture = nil
	b.queue = nil
	b.pumpStop = nil
	b.pumpDone = nil
	b.audioMu.Unlock()

	close(stop)
	<-done
	capture.Stop()
	gen := b.captureGeneration.Add(1)
	go b.refreshLocalSilence(gen)
}

// applyLocalSilenceOnce reconciles local-silence state once for generation gen
// and reports whether the caller should keep periodically re-applying it.
// Muting covers every active render endpoint including the loopback source:
// endpoint mute cuts speaker output only, so the phone keeps receiving audio
// and virtual-cable meeting output keeps flowing. b.localMuted accumulates
// across generations and is only cleared after a real restore.
func (b *Bridge) applyLocalSilenceOnce(gen uint32) bool {
	b.localMuteMu.Lock()
	defer b.localMuteMu.Unlock()

	if b.captureGeneration.Load() != gen {
		return false
	}

	b.audioMu.Lock()
	capture := b.capture
	b.audioMu.Unlock()
	active := b.localMuteEnabled.Load() && b.speakerEnabled.Load() && capture != nil

	if !active {
		if len(b.localMuted) > 0 {
			if err := restoreMutedEndpoints(b.localMuted); err != nil {
				log.Printf("恢复本机播放设备静音状态失败：%v", err)
			}
			b.localMuted = nil
			b.localMutedNames = nil
		}
		b.localMuteSkipped = false
		return false
	}

	b.localMuteSkipped = false
	previous, names, err := muteEndpointsExcept(nil)
	if err != nil {
		log.Printf("静音本机播放设备失败：%v", err)
		return true
	}
	if b.captureGeneration.Load() != gen {
		// A newer generation now owns b.localMuted; merge instead of undoing
		// so the newer capture's state stays consistent.
		for id, state := range previous {
			if _, exists := b.localMuted[id]; !exists {
				if b.localMuted == nil {
					b.localMuted = map[string]bool{}
				}
				b.localMuted[id] = state
			}
		}
		return false
	}
	if b.localMuted == nil && len(previous) > 0 {
		b.localMuted = map[string]bool{}
	}
	for id, state := range previous {
		b.localMuted[id] = state
	}
	for _, name := range names {
		if !containsString(b.localMutedNames, name) {
			b.localMutedNames = append(b.localMutedNames, name)
		}
	}
	if len(names) > 0 {
		log.Printf("已静音本机播放设备（含采集声源）：%s", strings.Join(names, "、"))
	}
	return true
}

// refreshLocalSilence applies local silence immediately and keeps it applied
// (every 2s) for as long as capture generation gen remains active, so newly
// connected Bluetooth speakers or manually unmuted endpoints are covered.
func (b *Bridge) refreshLocalSilence(gen uint32) {
	if !b.applyLocalSilenceOnce(gen) {
		return
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		if !b.applyLocalSilenceOnce(gen) {
			return
		}
	}
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

// setLocalMute toggles the local-silence feature and re-evaluates immediately.
func (b *Bridge) setLocalMute(enabled bool) {
	b.localMuteEnabled.Store(enabled)
	b.refreshLocalSilence(b.captureGeneration.Load())
}

// localSilenceSnapshot copies the current local-silence state for Status().
func (b *Bridge) localSilenceSnapshot() (muted []string, skipped bool, enabled bool) {
	b.localMuteMu.Lock()
	defer b.localMuteMu.Unlock()
	return append([]string(nil), b.localMutedNames...), b.localMuteSkipped, b.localMuteEnabled.Load()
}

func (b *Bridge) startMicSinkLocked() {
	b.audioMu.Lock()
	if b.micSink != nil {
		b.audioMu.Unlock()
		return
	}
	b.audioMu.Unlock()

	sink := NewMicSink(b.recordDir, b.sessionRecord.Load(), b.virtualName, b.denoiser)
	sink.SetAGC(b.agc)

	b.audioMu.Lock()
	if b.micSink != nil {
		b.audioMu.Unlock()
		sink.Stop()
		return
	}
	b.mu.Lock()
	b.micSinkTarget = b.virtualName
	b.mu.Unlock()
	b.micSink = sink
	b.opusRecvFrames.Store(0)
	b.opusPLCFrames.Store(0)
	b.opusFECFrames.Store(0)
	b.opusSeqGaps.Store(0)
	b.opusDuplicates.Store(0)
	b.opusErrors.Store(0)
	b.rtcMicFrames.Store(0)
	b.audioMu.Unlock()

	sink.Start()
}

func (b *Bridge) stopMicSinkLocked() {
	b.audioMu.Lock()
	if b.micSink == nil {
		b.audioMu.Unlock()
		return
	}
	sink := b.micSink
	b.lastSink = sink
	b.micSink = nil
	b.audioMu.Unlock()

	sink.Stop()
}

func (b *Bridge) setSpeakerDevice(name string) {
	b.audioLifecycleMu.Lock()
	defer b.audioLifecycleMu.Unlock()

	name = strings.TrimSpace(name)
	b.mu.Lock()
	b.speakerName = name
	b.mu.Unlock()

	if b.party != nil {
		b.party.setSpeakerName(name)
	}
	if b.speakerEnabled.Load() {
		b.stopCaptureLocked()
		b.startCaptureLocked()
	}
}

// setMicSinkDevice switches the render endpoint that phone-mic audio plays to.
// It validates the device exists first, then either hot-swaps the running
// sink's playback endpoint (recording keeps writing to the open WAV file) or
// recreates the sink when the playback loop was never started.
func (b *Bridge) setMicSinkDevice(name string) error {
	b.audioLifecycleMu.Lock()
	defer b.audioLifecycleMu.Unlock()

	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("设备名不能为空")
	}
	if err := validateRenderDeviceName(name); err != nil {
		return err
	}

	b.mu.Lock()
	b.virtualName = name
	sink := b.micSink
	previous := b.micSinkTarget
	b.micSinkTarget = name
	b.mu.Unlock()

	if sink == nil {
		return nil
	}
	if previous == "" && name != "" {
		// The playback loop never started (no target at startup); rebuild so
		// the new device actually begins playing.
		b.stopMicSinkLocked()
		b.startMicSinkLocked()
		return nil
	}
	sink.SetPlaybackDevice(name)
	return nil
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
			b.queuedFrames.Add(-1)
			if !frame.capturedAt.IsZero() && time.Since(frame.capturedAt) > maxSpeakerFrameAge {
				b.droppedFrames.Add(1)
				b.staleFrames.Add(1)
				continue
			}
			client := b.currentClient()
			if client == nil {
				b.droppedFrames.Add(1)
				continue
			}
			if client.webRTCReady() {
				b.droppedFrames.Add(1)
				b.staleFrames.Add(1)
				continue
			}
			audio := client.audio
			if audio == nil {
				// handleWebSocket 建立连接时已初始化 codecSession，
				// 正常不会到这里；避免每帧新建会话丢失 Opus 编码器状态。
				b.droppedFrames.Add(1)
				continue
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
	b.speakerEnabled.Store(false)
	b.micEnabled.Store(false)
	b.audioLifecycleMu.Lock()
	defer b.audioLifecycleMu.Unlock()

	b.stopCaptureLocked()
	b.stopMicSinkLocked()
}

// Shutdown closes the active phone transport and stops all audio resources.
func (b *Bridge) Shutdown() {
	if b.party != nil {
		b.party.Shutdown()
	}
	b.mu.Lock()
	client := b.ws
	b.mu.Unlock()
	if client != nil {
		client.close()
		b.finishClientSession(client, b.stopAudio)
	} else {
		b.stopAudio()
	}
	// Undo any endpoint muting from the local-silence feature so shutdowns
	// never leave the computer silent.
	b.localMuteMu.Lock()
	if len(b.localMuted) > 0 {
		if err := restoreMutedEndpoints(b.localMuted); err != nil {
			log.Printf("退出时恢复本机播放设备失败：%v", err)
		}
		b.localMuted = nil
		b.localMutedNames = nil
	}
	b.localMuteMu.Unlock()
}

func (b *Bridge) feedMic(pcm []byte) {
	if !b.micEnabled.Load() {
		return
	}
	b.audioMu.Lock()
	sink := b.micSink
	b.audioMu.Unlock()
	if sink != nil {
		sink.Feed(pcm)
	}
}

func (b *Bridge) setSessionRecording(enabled bool) bool {
	b.sessionRecord.Store(enabled)
	b.audioMu.Lock()
	sink := b.micSink
	b.audioMu.Unlock()
	if sink != nil {
		return sink.SetRecording(enabled)
	}
	return enabled
}

func (b *Bridge) configuredMicSinkLabel() string {
	parts := make([]string, 0, 2)
	b.mu.Lock()
	virtual := b.virtualName
	b.mu.Unlock()
	if virtual != "" {
		parts = append(parts, "接入设备 "+virtual)
	}
	if b.sessionRecord.Load() {
		parts = append(parts, "录音文件")
	}
	if len(parts) == 0 {
		return "未配置落点"
	}
	return strings.Join(parts, " + ")
}

// disconnectClientForModeSwitch stops the active single-mode client and waits
// for its session cleanup so the next mode cannot overlap its audio pipelines.
func (b *Bridge) disconnectClientForModeSwitch(reason string) {
	b.mu.Lock()
	client := b.ws
	b.mu.Unlock()
	if client == nil {
		return
	}
	client.closeWithReason(4000, reason)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if b.currentClient() != client {
			return
		}
		time.Sleep(10 * time.Millisecond)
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
	transport := "wss"
	if activeClient != nil && activeClient.webRTCReady() {
		transport = "webrtc"
		speakerCodec, micCodec = codecOpus, codecOpus
	}

	b.audioMu.Lock()
	capture := b.capture
	sink := b.micSink
	running := capture != nil && b.speakerEnabled.Load()
	b.audioMu.Unlock()

	micActive := b.micEnabled.Load() && sink != nil
	micSinkLabel := b.configuredMicSinkLabel()
	var captureDevice, captureError, micSinkError, recordFile string
	var capturedFrames, micFrames, micWritten int64
	recordEnabled := b.sessionRecord.Load()
	recording := false
	if capture != nil && running {
		captureDevice = capture.DeviceLabel()
		captureError = capture.Err()
		capturedFrames = capture.Stats().FramesCaptured
	}
	if sink != nil {
		micSinkLabel = sink.Label()
		micSinkError = sink.Err()
		recordFile = sink.WAVPath()
		recordEnabled = sink.RecordEnabled()
		recording = sink.IsRecording()
		stats := sink.Stats()
		micFrames = stats.FramesReceived
		micWritten = stats.FramesWritten
	}
	strength := 0.0
	if b.denoiser != nil {
		strength = b.denoiser.Strength()
	}
	b.mu.Lock()
	browserNS := b.browserNS
	virtualSpeaker := b.virtualName
	micTarget := b.micSinkTarget
	if micTarget == "" {
		micTarget = b.virtualName
	}
	b.mu.Unlock()
	// If phone-mic playback lands on the exact endpoint loopback is capturing,
	// the phone's own mic audio is looped back to the phone (self-echo).
	micLoopWarning := false
	if running && micActive && strings.TrimSpace(micTarget) != "" && captureDevice != "" {
		if strings.Contains(strings.ToLower(captureDevice), strings.ToLower(strings.TrimSpace(micTarget))) {
			micLoopWarning = true
		}
	}
	mutedDevices, muteSkipped, localMute := b.localSilenceSnapshot()
	status := map[string]any{
		"agcEnabled":              b.agc != nil && b.agc.Enabled(),
		"browserNoiseSuppression": browserNS,
		"connected":               connected,
		"audioRunning":            running,
		"speakerActive":           running,
		"micActive":               micActive,
		"recordEnabled":           recordEnabled,
		"recording":               recording,
		"client":                  client,
		"clientDevice":            clientDevice,
		"codecMode":               b.codecMode,
		"codecs":                  b.advertisedCodecs(),
		"speakerCodec":            speakerCodec,
		"micCodec":                micCodec,
		"transport":               transport,
		"sampleRate":              sampleRate,
		"channels":                speakerChannels,
		"frameFrames":             frameFrames,
		"micChannels":             micChannels,
		"captureDevice":           captureDevice,
		"captureError":            nullableString(captureError),
		"micSink":                 micSinkLabel,
		"micSinkError":            nullableString(micSinkError),
		"recordFile":              nullableString(recordFile),
		"recordDir":               b.recordDir,
		"virtualSpeaker":          virtualSpeaker,
		"micLoopWarning":          micLoopWarning,
		"localMute":               localMute,
		"localMutedDevices":       mutedDevices,
		"localMuteSkipped":        muteSkipped,
		"capturedFrames":          capturedFrames,
		"queuedFrames":            b.queuedFrames.Load(),
		"sentFrames":              b.sentFrames.Load(),
		"droppedFrames":           b.droppedFrames.Load(),
		"staleFrames":             b.staleFrames.Load(),
		"opusSentFrames":          b.opusSentFrames.Load(),
		"opusRecvFrames":          b.opusRecvFrames.Load(),
		"opusPLCFrames":           b.opusPLCFrames.Load(),
		"opusFECFrames":           b.opusFECFrames.Load(),
		"opusSeqGaps":             b.opusSeqGaps.Load(),
		"opusDuplicates":          b.opusDuplicates.Load(),
		"opusErrors":              b.opusErrors.Load(),
		"rtcSpeakerFrames":        b.rtcSpeakerFrames.Load(),
		"rtcMicFrames":            b.rtcMicFrames.Load(),
		"rtcErrors":               b.rtcErrors.Load(),
		"micFrames":               micFrames,
		"micWritten":              micWritten,
		"denoiseEnabled":          b.denoiser != nil,
		"denoiseStrength":         strength,
		"networkIPs":              networkIPList(networkAddresses(b.advertiseIP)),
	}
	if b.party != nil {
		status["party"] = b.party.status()
	}
	return status
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func newMux(b *Bridge, port int, advertiseIP string, certMgr *certManager) *http.ServeMux {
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
	mux.Handle("/static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		http.StripPrefix("/static/", http.FileServer(http.FS(staticFS))).ServeHTTP(w, r)
	}))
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
		if certMgr != nil {
			if err := certMgr.refresh(); err != nil {
				log.Printf("刷新 HTTPS 证书失败：%v", err)
			}
		}
		pagePort := port
		if q := r.URL.Query().Get("port"); q != "" {
			if n, err := strconv.Atoi(q); err == nil && n > 0 && n < 65536 {
				pagePort = n
			}
		}
		var addresses []setupAddress
		if q := r.URL.Query().Get("host"); validHost(q) {
			addresses = []setupAddress{{
				URL:   fmt.Sprintf("https://%s/?token=%s", net.JoinHostPort(q, strconv.Itoa(pagePort)), b.token),
				Label: "手动指定",
				IP:    q,
				Kind:  "manual",
			}}
		} else {
			for _, addr := range networkAddresses(advertiseIP) {
				addresses = append(addresses, setupAddress{
					URL:         fmt.Sprintf("https://%s/?token=%s", net.JoinHostPort(addr.IP, strconv.Itoa(pagePort)), b.token),
					Label:       networkKindLabel(addr.Kind),
					Interface:   addr.Interface,
					Description: addr.Description,
					IP:          addr.IP,
					Kind:        addr.Kind,
				})
			}
		}
		html, err := renderSetupPageWithAddresses(addresses, b.token)
		if err != nil {
			http.Error(w, "failed to render QR", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write([]byte(html))
	})
	mux.HandleFunc("/setup/qr", func(w http.ResponseWriter, r *http.Request) {
		if !isLoopback(r.RemoteAddr) || !tokenMatches(r, b.token) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		text := r.URL.Query().Get("text")
		if text == "" || len(text) > 512 {
			http.Error(w, "invalid text", http.StatusBadRequest)
			return
		}
		png, err := qrcode.Encode(text, qrcode.High, 320)
		if err != nil {
			http.Error(w, "failed to encode QR", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(png)
	})
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		if !tokenMatches(r, b.token) {
			http.Error(w, "forbidden: bad token", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(b.Status())
	})
	mux.HandleFunc("/api/devices", func(w http.ResponseWriter, r *http.Request) {
		if !b.requireLocalControl(w, r) {
			return
		}
		names, err := renderDeviceNames()
		if names == nil {
			names = []string{}
		}
		b.mu.Lock()
		speakerName := b.speakerName
		virtualName := b.virtualName
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"speakers":        names,
			"selectedSpeaker": speakerName,
			"micSinkTarget":   virtualName,
			"virtualSpeaker":  virtualName,
			"recordDir":       b.recordDir,
			"error":           nullableString(errString(err)),
		})
	})
	mux.HandleFunc("/api/micsink", func(w http.ResponseWriter, r *http.Request) {
		if !b.requireLocalControl(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Device string `json:"device"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body) != nil || len(body.Device) > 200 {
			http.Error(w, "invalid device", http.StatusBadRequest)
			return
		}
		if err := b.setMicSinkDevice(body.Device); err != nil {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "device": strings.TrimSpace(body.Device)})
	})
	mux.HandleFunc("/api/speaker", func(w http.ResponseWriter, r *http.Request) {
		if !b.requireLocalControl(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Device string `json:"device"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body) != nil || len(body.Device) > 200 {
			http.Error(w, "invalid device", http.StatusBadRequest)
			return
		}
		b.setSpeakerDevice(body.Device)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "device": strings.TrimSpace(body.Device)})
	})
	mux.HandleFunc("/api/localmute", func(w http.ResponseWriter, r *http.Request) {
		if !b.requireLocalControl(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Enabled bool `json:"enabled"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body) != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		b.setLocalMute(body.Enabled)
		muted, skipped, enabled := b.localSilenceSnapshot()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":               true,
			"enabled":          enabled,
			"mutedDevices":     muted,
			"localMuteSkipped": skipped,
		})
	})
	mux.HandleFunc("/api/party/control", func(w http.ResponseWriter, r *http.Request) {
		if !b.requireLocalControl(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Action string `json:"action"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body) != nil {
			http.Error(w, "invalid action", http.StatusBadRequest)
			return
		}
		ok, message := b.party.executeHostControl(body.Action)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": ok, "message": message})
	})
	mux.HandleFunc("/api/open", func(w http.ResponseWriter, r *http.Request) {
		if !b.requireLocalControl(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Target string `json:"target"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body) != nil {
			http.Error(w, "invalid target", http.StatusBadRequest)
			return
		}
		if err := openLocalTarget(body.Target, b.recordDir); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})
	mux.HandleFunc("/party", func(w http.ResponseWriter, r *http.Request) {
		if websocket.IsWebSocketUpgrade(r) {
			if b.currentClient() != nil {
				if r.URL.Query().Get("force") == "1" {
					b.disconnectClientForModeSwitch("已切换到 Party 模式")
				} else {
					http.Error(w, "conflict: single mode is active", http.StatusConflict)
					return
				}
			}
			b.party.handleWebSocket(w, r)
			return
		}
		if r.URL.Path != "/party" {
			http.NotFound(w, r)
			return
		}
		data, err := webassets.Files.ReadFile("party.html")
		if err != nil {
			http.Error(w, "party page not found", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(data)
	})
	mux.HandleFunc("/ws", b.handleWebSocket)
	return mux
}

func (b *Bridge) requireLocalControl(w http.ResponseWriter, r *http.Request) bool {
	if !isLoopback(r.RemoteAddr) || !tokenMatches(r, b.token) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return false
	}
	return true
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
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
		"recordDefault":   b.record,
	}
	if b.opusEnabled() {
		message["opus"] = map[string]any{
			"frameMS":        frameMS,
			"speakerBitrate": opusSpeakerBitrate,
			"micBitrate":     opusMicBitrate,
		}
		message["webrtc"] = map[string]any{
			"enabled":        true,
			"udpPortMin":     webrtcUDPPortMin,
			"udpPortMax":     webrtcUDPPortMax,
			"reorderDelayMS": webrtcMicReorderDelay.Milliseconds(),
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
	if b.party != nil && b.party.deviceCount() > 0 {
		if r.URL.Query().Get("force") == "1" {
			b.party.kickAllDevices("已切换到单机模式，Party 已退出")
		} else {
			http.Error(w, "conflict: party mode is active", http.StatusConflict)
			return
		}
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

	audio := newCodecSession()
	audio.speakerLossRate = b.opusLossRate
	client := &wsClient{conn: conn, audio: audio}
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
	b.sessionRecord.Store(b.record)
	log.Printf("手机已连接：%s", r.RemoteAddr)

	conn.SetReadLimit(wsReadLimit)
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
	if !b.micEnabled.Load() {
		return
	}
	frames, stats, err := client.audio.decodeMicOpus(message)
	for _, frame := range frames {
		b.feedMic(frame)
	}
	b.opusSeqGaps.Add(int64(stats.gaps))
	b.opusPLCFrames.Add(int64(stats.plcFrames))
	b.opusFECFrames.Add(int64(stats.fecFrames))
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

// browserNSStrengthCap caps PC denoise when the browser already ran its own NS,
// avoiding double-suppression hollowing out speech.
const browserNSStrengthCap = 0.25

func (b *Bridge) setBrowserNoiseSuppression(enabled bool) (float64, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.browserNS = enabled
	if b.denoiser == nil {
		return 0, false
	}
	strength := b.baseDenoiseStrength
	if enabled && strength > browserNSStrengthCap {
		strength = browserNSStrengthCap
	}
	b.denoiser.SetStrength(strength)
	return strength, true
}

func (b *Bridge) handleTextMessage(client *wsClient, data []byte) {
	var msg struct {
		Type             string          `json:"type"`
		Action           string          `json:"action"`
		Speaker          string          `json:"speaker"`
		Mic              string          `json:"mic"`
		SDP              string          `json:"sdp"`
		NoiseSuppression bool            `json:"noiseSuppression"`
		Enabled          bool            `json:"enabled"`
		T                json.RawMessage `json:"t"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		return
	}
	switch msg.Type {
	case "speaker":
		b.speakerEnabled.Store(msg.Enabled)
		b.syncAudioState()
	case "mic":
		b.micEnabled.Store(msg.Enabled)
		b.syncAudioState()
	case "record":
		actual := b.setSessionRecording(msg.Enabled)
		reply, _ := json.Marshal(map[string]any{
			"type":    "record",
			"enabled": actual,
		})
		_ = client.writeText(string(reply))
	case "webrtc-offer":
		if msg.SDP == "" {
			return
		}
		go b.handleWebRTCOffer(client, msg.SDP)
	case "mic-dsp":
		strength, enabled := b.setBrowserNoiseSuppression(msg.NoiseSuppression)
		reply, _ := json.Marshal(map[string]any{
			"type":             "mic-dsp",
			"noiseSuppression": msg.NoiseSuppression,
			"denoiseStrength":  strength,
			"denoiseEnabled":   enabled,
		})
		_ = client.writeText(string(reply))
	case "webrtc-fallback":
		client.fallbackWebRTC(true)
	case "negotiate":
		// client.audio 由 handleWebSocket 创建，恒非 nil；此处不再
		// 惰性赋值，避免与 pump goroutine 的无锁读取构成数据竞争。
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
