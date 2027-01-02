//go:build windows

package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gen2brain/wasapi"
)

// SpeakerCapture records the selected render endpoint through WASAPI loopback.
type SpeakerCapture struct {
	sink       func([]byte)
	deviceName string

	stopCh   chan struct{}
	doneCh   chan struct{}
	stopOnce sync.Once

	streamMu sync.Mutex
	stream   *wasapi.Stream

	stats AudioStats

	mu          sync.RWMutex
	errMsg      string
	deviceLabel string
	deviceID    string
}

// NewSpeakerCapture creates a loopback capture pipeline.
func NewSpeakerCapture(sink func([]byte), deviceName string) *SpeakerCapture {
	return &SpeakerCapture{
		sink:       sink,
		deviceName: deviceName,
		stopCh:     make(chan struct{}),
		doneCh:     make(chan struct{}),
	}
}

// Start launches the capture goroutine.
func (c *SpeakerCapture) Start() {
	go c.run()
}

// Stop closes the stream and waits briefly for capture cleanup.
// The open stream is detached from the struct before closing, so the stream
// is closed exactly once: either here (taking ownership) or by the capture
// goroutine after a read error, never by both.
func (c *SpeakerCapture) Stop() {
	c.stopOnce.Do(func() {
		close(c.stopCh)
		c.streamMu.Lock()
		stream := c.stream
		c.stream = nil
		if stream != nil {
			_ = stream.Close()
		}
		c.streamMu.Unlock()
	})
	select {
	case <-c.doneCh:
	case <-time.After(3 * time.Second):
	}
}

// Stats returns a snapshot of capture counters.
func (c *SpeakerCapture) Stats() AudioStatsSnapshot {
	return c.stats.Snapshot()
}

// Err returns the latest capture error, if any.
func (c *SpeakerCapture) Err() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.errMsg
}

// DeviceLabel returns the capture endpoint label.
func (c *SpeakerCapture) DeviceLabel() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.deviceLabel
}

// DeviceID returns the resolved capture endpoint ID, empty until opened.
func (c *SpeakerCapture) DeviceID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.deviceID
}

func (c *SpeakerCapture) setState(label string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if label != "" {
		c.deviceLabel = label
	}
	if err == nil {
		c.errMsg = ""
	} else {
		c.errMsg = err.Error()
	}
}

func (c *SpeakerCapture) stopping() bool {
	select {
	case <-c.stopCh:
		return true
	default:
		return false
	}
}

func (c *SpeakerCapture) sleep(d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-c.stopCh:
		return false
	case <-timer.C:
		return true
	}
}

func (c *SpeakerCapture) run() {
	defer close(c.doneCh)
	for {
		if c.stopping() {
			return
		}
		id, label, err := resolveRenderDevice(c.deviceName)
		if err != nil {
			c.setState("", err)
			log.Printf("解析输出设备失败：%v", err)
			if !c.sleep(time.Second) {
				return
			}
			continue
		}
		c.mu.Lock()
		c.deviceID = id
		c.mu.Unlock()

		stream, err := wasapi.OpenLoopback(id, wasapi.Config{
			Rate:     sampleRate,
			Channels: speakerChannels,
			Format:   wasapi.S16,
		})
		if err != nil {
			c.setState("", fmt.Errorf("打开回环采集失败：%w", err))
			log.Printf("打开回环采集失败：%v", err)
			if !c.sleep(time.Second) {
				return
			}
			continue
		}

		c.streamMu.Lock()
		if c.stopping() {
			c.streamMu.Unlock()
			_ = stream.Close()
			return
		}
		c.stream = stream
		c.streamMu.Unlock()
		c.setState(label, nil)
		log.Printf("回环采集已启动：%s", label)

		buf := make([]byte, speakerFrameBytes)
		for {
			n, readErr := stream.Read(buf)
			if readErr != nil {
				if !c.stopping() {
					c.setState("", fmt.Errorf("读取回环音频失败：%w", readErr))
				}
				break
			}
			if n != len(buf) {
				continue
			}
			frame := make([]byte, n)
			copy(frame, buf)
			c.stats.FramesCaptured.Add(frameFrames)
			c.sink(frame)
		}

		c.streamMu.Lock()
		owned := c.stream == stream
		c.stream = nil
		c.streamMu.Unlock()
		if owned {
			_ = stream.Close()
		}
		if c.stopping() {
			return
		}
		if !c.sleep(500 * time.Millisecond) {
			return
		}
	}
}

func resolveRenderDevice(name string) (id, label string, err error) {
	if strings.TrimSpace(name) == "" {
		dev, err := wasapi.DefaultDevice(wasapi.Render, wasapi.Multimedia)
		if err == nil && strings.TrimSpace(dev.Name) != "" {
			return dev.ID, dev.Name, nil
		}
		return "", "默认输出", nil
	}

	devices, err := wasapi.Devices(wasapi.Render, wasapi.StateActive)
	if err != nil {
		return "", "", err
	}
	low := strings.ToLower(strings.TrimSpace(name))
	for _, dev := range devices {
		if strings.EqualFold(dev.Name, name) {
			return dev.ID, dev.Name, nil
		}
	}
	for _, dev := range devices {
		if strings.Contains(strings.ToLower(dev.Name), low) {
			return dev.ID, dev.Name, nil
		}
	}
	log.Printf("指定的输出设备 %q 不可用，改用默认输出", name)
	return "", "默认输出", nil
}

const (
	virtualPlaybackRetryInitial = 500 * time.Millisecond
	virtualPlaybackRetryMax     = 5 * time.Second
	micInputQueueFrames         = 6
	micPlaybackQueueFrames      = 6
)

type playbackStream interface {
	Write([]byte) (int, error)
	Close() error
}

type playbackOpener func(string) (playbackStream, int, string, error)

// MicSink records the phone microphone and optionally feeds a virtual cable's
// playback endpoint. Noise reduction is applied before both destinations.
type MicSink struct {
	recordDir     string
	recordEnabled bool
	denoiser      *Denoiser
	agc           *MicAGC
	openPlayback  playbackOpener
	maxRetryDelay time.Duration

	stats AudioStats

	feedCh     chan []byte
	playCh     chan []byte
	stopCh     chan struct{}
	doneCh     chan struct{}
	feedDoneCh chan struct{}
	stopOnce   sync.Once

	streamMu sync.Mutex
	player   playbackStream

	// deviceMu guards virtualName/retryDelay, which playLoop reads each
	// iteration while SetPlaybackDevice swaps them at runtime.
	deviceMu    sync.Mutex
	virtualName string
	retryDelay  time.Duration

	mu                  sync.Mutex
	wav                 *WAVWriter
	wavPath             string
	errMsg              string
	playError           string
	resolvedVirtualName string
}

// NewMicSink creates the microphone sink.
func NewMicSink(recordDir string, record bool, virtualName string, denoiser *Denoiser) *MicSink {
	return &MicSink{
		recordDir:     recordDir,
		recordEnabled: record && recordDir != "",
		virtualName:   virtualName,
		denoiser:      denoiser,
		openPlayback:  openVirtualPlayback,
		retryDelay:    virtualPlaybackRetryInitial,
		maxRetryDelay: virtualPlaybackRetryMax,
		stopCh:        make(chan struct{}),
		doneCh:        make(chan struct{}),
		feedDoneCh:    make(chan struct{}),
	}
}

// Start launches the microphone processing worker and optional virtual playback worker.
func (s *MicSink) Start() {
	s.feedCh = make(chan []byte, micInputQueueFrames)
	go s.feedLoop()
	s.deviceMu.Lock()
	target := s.virtualName
	s.deviceMu.Unlock()
	if target == "" {
		close(s.doneCh)
		return
	}
	s.playCh = make(chan []byte, micPlaybackQueueFrames)
	go s.playLoop()
}

// Stop closes files and the virtual playback stream. Like SpeakerCapture.Stop,
// the stream is detached before closing so it is closed exactly once.
func (s *MicSink) Stop() {
	s.stopOnce.Do(func() {
		close(s.stopCh)
		s.streamMu.Lock()
		player := s.player
		s.player = nil
		if player != nil {
			_ = player.Close()
		}
		s.streamMu.Unlock()
	})
	select {
	case <-s.doneCh:
	case <-time.After(3 * time.Second):
	}
	select {
	case <-s.feedDoneCh:
	case <-time.After(3 * time.Second):
	}
	s.mu.Lock()
	if s.wav != nil {
		_ = s.wav.Close()
		s.wav = nil
	}
	s.mu.Unlock()
}

// Feed accepts one mono 20 ms frame from the phone without blocking the
// WebSocket reader. Overload drops the oldest queued frame.
func (s *MicSink) Feed(pcm []byte) {
	if len(pcm) != micFrameBytes {
		s.stats.Dropped.Add(1)
		return
	}
	s.stats.FramesReceived.Add(1)
	frame := append([]byte(nil), pcm...)
	select {
	case s.feedCh <- frame:
	default:
		select {
		case <-s.feedCh:
			s.stats.Dropped.Add(1)
		default:
		}
		select {
		case s.feedCh <- frame:
		default:
			s.stats.Dropped.Add(1)
		}
	}
}

func (s *MicSink) feedLoop() {
	defer close(s.feedDoneCh)
	for {
		if s.isStopping() {
			return
		}
		select {
		case <-s.stopCh:
			return
		case pcm := <-s.feedCh:
			s.consumeFrame(pcm)
		}
	}
}

// SetAGC attaches an optional post-denoise AGC stage.
func (s *MicSink) SetAGC(agc *MicAGC) {
	s.agc = agc
}

func (s *MicSink) consumeFrame(pcm []byte) {
	if s.denoiser != nil {
		pcm = s.denoiser.Process(pcm)
	}
	if s.agc != nil {
		pcm = s.agc.Process(pcm)
	}

	s.mu.Lock()
	recordEnabled := s.recordEnabled
	s.mu.Unlock()

	wrote := false
	if recordEnabled {
		if err := s.writeWAV(pcm); err != nil {
			s.setWAVError(err)
		} else {
			wrote = true
		}
	}
	if s.playCh != nil {
		queued := append([]byte(nil), pcm...)
		select {
		case s.playCh <- queued:
			wrote = true
		default:
			select {
			case <-s.playCh:
				s.stats.Dropped.Add(1)
			default:
			}
			select {
			case s.playCh <- queued:
				wrote = true
			default:
				s.stats.Dropped.Add(1)
			}
		}
	}
	if wrote {
		s.stats.FramesWritten.Add(1)
	} else {
		s.stats.Dropped.Add(1)
	}
}

// Stats returns a snapshot of sink counters.
func (s *MicSink) Stats() AudioStatsSnapshot {
	return s.stats.Snapshot()
}

// WAVPath returns the lazily created recording path.
func (s *MicSink) WAVPath() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.wavPath
}

// SetRecording toggles WAV recording for the current microphone session.
// Turning it off closes the active WAV immediately so no further samples are written.
func (s *MicSink) SetRecording(enabled bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recordEnabled = enabled && s.recordDir != ""
	if !s.recordEnabled && s.wav != nil {
		_ = s.wav.Close()
		s.wav = nil
	}
	return s.recordEnabled
}

func (s *MicSink) RecordEnabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recordEnabled
}

func (s *MicSink) IsRecording() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recordEnabled && s.wav != nil
}

// Label returns a human-readable sink description.
func (s *MicSink) Label() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var parts []string
	virtual := s.resolvedVirtualName
	if virtual == "" && s.playError == "" {
		s.deviceMu.Lock()
		virtual = s.virtualName
		s.deviceMu.Unlock()
	}
	if virtual != "" && s.playError == "" {
		parts = append(parts, "接入设备 "+virtual)
	}
	if s.recordEnabled {
		if s.wav != nil && s.wavPath != "" {
			parts = append(parts, "录音文件 "+filepath.Base(s.wavPath))
		} else {
			parts = append(parts, "录音文件（等待麦克风音频写入）")
		}
	}
	if len(parts) == 0 {
		return "仅实时丢弃（录音与播放设备均未启用）"
	}
	return strings.Join(parts, " + ")
}

// Err returns the first sink error.
func (s *MicSink) Err() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.errMsg != "" {
		return s.errMsg
	}
	return s.playError
}

func (s *MicSink) setWAVError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.errMsg == "" {
		s.errMsg = "无法写入录音文件：" + err.Error()
	}
	s.recordEnabled = false
}

func (s *MicSink) setPlayError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.playError = "播放设备不可用：" + err.Error()
}

func (s *MicSink) clearPlayError() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.playError = ""
}

func (s *MicSink) writeWAV(pcm []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wav == nil {
		if s.recordDir == "" {
			return nil
		}
		if err := os.MkdirAll(s.recordDir, 0o755); err != nil {
			return err
		}
		stamp := time.Now().Format("20060102-150405")
		path := filepath.Join(s.recordDir, "phone-mic-"+stamp+".wav")
		for suffix := 2; fileExists(path); suffix++ {
			path = filepath.Join(s.recordDir, fmt.Sprintf("phone-mic-%s-%d.wav", stamp, suffix))
		}
		w, err := NewWAVWriter(path)
		if err != nil {
			return err
		}
		s.wav = w
		s.wavPath = path
		log.Printf("手机麦克风录音文件：%s", path)
	}
	return s.wav.Write(pcm)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (s *MicSink) playLoop() {
	defer close(s.doneCh)
	retryDelay := s.playbackRetryDelay()
	for {
		if s.isStopping() {
			return
		}
		s.deviceMu.Lock()
		target := s.virtualName
		s.deviceMu.Unlock()
		player, channels, name, err := s.openPlayback(target)
		if err != nil {
			s.setPlayError(err)
			log.Printf("%v（将自动重试）", err)
			if !s.sleep(retryDelay) {
				return
			}
			retryDelay = nextRetryDelay(retryDelay, s.maxRetryDelay)
			continue
		}

		s.streamMu.Lock()
		if s.isStopping() {
			s.streamMu.Unlock()
			_ = player.Close()
			return
		}
		s.player = player
		s.streamMu.Unlock()

		retryDelay = s.playbackRetryDelay()
		s.clearPlayError()
		s.setResolvedVirtualName(name)
		if dropped := drainPlaybackQueue(s.playCh); dropped > 0 {
			s.stats.Dropped.Add(int64(dropped))
		}
		log.Printf("手机麦克风已接入播放设备：%s", name)

		writeErr := s.writePlayback(player, channels)
		s.streamMu.Lock()
		owned := s.player == player
		s.player = nil
		s.streamMu.Unlock()
		if owned {
			_ = player.Close()
		}
		if s.isStopping() {
			return
		}
		if writeErr != nil {
			s.setPlayError(writeErr)
			log.Printf("%v（将自动重试）", writeErr)
		}
		if !s.sleep(retryDelay) {
			return
		}
		retryDelay = nextRetryDelay(retryDelay, s.maxRetryDelay)
	}
}

func (s *MicSink) writePlayback(player playbackStream, channels int) error {
	for {
		select {
		case <-s.stopCh:
			return nil
		case pcm := <-s.playCh:
			if channels > 1 {
				pcm = spreadMono(pcm, channels)
			}
			if _, err := player.Write(pcm); err != nil {
				return fmt.Errorf("写入播放设备失败：%w", err)
			}
		}
	}
}

func (s *MicSink) setResolvedVirtualName(name string) {
	s.mu.Lock()
	s.resolvedVirtualName = name
	s.mu.Unlock()
}

func (s *MicSink) playbackRetryDelay() time.Duration {
	s.deviceMu.Lock()
	delay := s.retryDelay
	s.deviceMu.Unlock()
	if delay <= 0 {
		return virtualPlaybackRetryInitial
	}
	return delay
}

// SetPlaybackDevice switches the render endpoint that phone-mic audio plays
// to. The playback loop re-resolves the device on its next iteration; closing
// the current stream makes it retry immediately with the new name. WAV
// recording is unaffected and keeps writing to the open file.
func (s *MicSink) SetPlaybackDevice(name string) {
	s.deviceMu.Lock()
	s.virtualName = name
	s.retryDelay = virtualPlaybackRetryInitial
	s.deviceMu.Unlock()

	s.streamMu.Lock()
	player := s.player
	s.player = nil
	s.streamMu.Unlock()
	if player != nil {
		_ = player.Close()
	}
}

func nextRetryDelay(current, max time.Duration) time.Duration {
	if max <= 0 {
		max = virtualPlaybackRetryMax
	}
	if current <= 0 {
		current = virtualPlaybackRetryInitial
	}
	next := current * 2
	if next > max {
		return max
	}
	return next
}

func (s *MicSink) sleep(d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-s.stopCh:
		return false
	case <-timer.C:
		return true
	}
}

func drainPlaybackQueue(ch chan []byte) int {
	dropped := 0
	for {
		select {
		case <-ch:
			dropped++
		default:
			return dropped
		}
	}
}

func (s *MicSink) isStopping() bool {
	select {
	case <-s.stopCh:
		return true
	default:
		return false
	}
}

func openVirtualPlayback(name string) (playbackStream, int, string, error) {
	id, resolvedName, err := resolveVirtualDevice(name)
	if err != nil {
		return nil, 0, "", err
	}

	cfg := wasapi.Config{
		Rate:     sampleRate,
		Channels: micChannels,
		Format:   wasapi.S16,
		Buffer:   50 * time.Millisecond,
	}
	player, err := wasapi.OpenPlayback(id, cfg)
	channels := micChannels
	if err != nil {
		mix, mixErr := wasapi.MixFormat(id, wasapi.Render)
		if mixErr != nil {
			return nil, 0, "", fmt.Errorf("打开 %s 失败：%w", resolvedName, err)
		}
		channels = mix.Channels
		if channels < 1 {
			channels = 1
		}
		cfg.Channels = channels
		player, err = wasapi.OpenPlayback(id, cfg)
	}
	if err != nil {
		return nil, 0, "", fmt.Errorf("打开 %s 失败：%w", resolvedName, err)
	}
	return player, channels, resolvedName, nil
}

func spreadMono(pcm []byte, channels int) []byte {
	frames := len(pcm) / 2
	out := make([]byte, frames*channels*2)
	for f := 0; f < frames; f++ {
		src := pcm[2*f : 2*f+2]
		for c := 0; c < channels; c++ {
			dst := (f*channels + c) * 2
			out[dst] = src[0]
			out[dst+1] = src[1]
		}
	}
	return out
}

func resolveVirtualDevice(name string) (string, string, error) {
	devices, err := wasapi.Devices(wasapi.Render, wasapi.StateActive)
	if err != nil {
		return "", "", err
	}
	low := strings.ToLower(strings.TrimSpace(name))
	for _, dev := range devices {
		if strings.EqualFold(dev.Name, name) {
			return dev.ID, dev.Name, nil
		}
	}
	for _, dev := range devices {
		if low != "" && strings.Contains(strings.ToLower(dev.Name), low) {
			return dev.ID, dev.Name, nil
		}
	}
	return "", "", fmt.Errorf("未找到播放设备 %q", name)
}

func findVirtualSpeakerName() string {
	devices, err := wasapi.Devices(wasapi.Render, wasapi.StateActive)
	if err != nil {
		return ""
	}
	hints := []string{"cable input", "cable", "virtual", "vb-audio", "voicemeeter"}
	for _, hint := range hints {
		for _, dev := range devices {
			if strings.Contains(strings.ToLower(dev.Name), hint) {
				return dev.Name
			}
		}
	}
	return ""
}

// validateRenderDeviceName checks that a render endpoint with the given name
// (exact or fuzzy match) exists before it is used as the mic-sink target.
func validateRenderDeviceName(name string) error {
	_, _, err := resolveVirtualDevice(name)
	return err
}

func renderDeviceNames() ([]string, error) {
	devices, err := wasapi.Devices(wasapi.Render, wasapi.StateActive)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(devices))
	for _, dev := range devices {
		if strings.TrimSpace(dev.Name) != "" {
			names = append(names, dev.Name)
		}
	}
	return names, nil
}

func listAudioDevices() {
	fmt.Println("输出设备（电脑声音从这里来）：")
	if devices, err := wasapi.Devices(wasapi.Render, wasapi.StateActive); err == nil {
		for _, dev := range devices {
			fmt.Printf("  - %s  [%s]\n", dev.Name, dev.ID)
		}
	}
	fmt.Println("\n输入设备：")
	if devices, err := wasapi.Devices(wasapi.Capture, wasapi.StateActive); err == nil {
		for _, dev := range devices {
			fmt.Printf("  - %s  [%s]\n", dev.Name, dev.ID)
		}
	}
	fmt.Printf("\n虚拟声卡播放端：%s\n", valueOr(findVirtualSpeakerName(), "未检测到（手机麦克风只能录音，不能被其他软件识别）"))
}

func valueOr(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

// muteEndpointsExcept mutes every active render endpoint whose ID is not in
// except. Already-muted endpoints are left untouched. It returns the muted
// IDs (mapped to their previous state, always false) and display names so the
// caller can restore them later. WASAPI loopback captures post-mute audio, so
// the capture endpoint itself must never be passed outside except.
func muteEndpointsExcept(except map[string]bool) (map[string]bool, []string, error) {
	devices, err := wasapi.Devices(wasapi.Render, wasapi.StateActive)
	if err != nil {
		return nil, nil, err
	}
	previous := make(map[string]bool)
	names := make([]string, 0)
	for _, dev := range devices {
		if except[dev.ID] || strings.TrimSpace(dev.Name) == "" {
			continue
		}
		mixer, err := wasapi.OpenMixer(dev.ID, wasapi.Render)
		if err != nil {
			continue
		}
		current, err := mixer.Mute()
		if err == nil && !current {
			if err := mixer.SetMute(true); err == nil {
				previous[dev.ID] = false
				names = append(names, dev.Name)
			}
		}
		_ = mixer.Close()
	}
	return previous, names, nil
}

// restoreMutedEndpoints re-enables audio on the endpoints muted by
// muteEndpointsExcept (previous maps device ID to the mute state to restore).
func restoreMutedEndpoints(previous map[string]bool) error {
	var firstErr error
	for id, state := range previous {
		mixer, err := wasapi.OpenMixer(id, wasapi.Render)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := mixer.SetMute(state); err != nil && firstErr == nil {
			firstErr = err
		}
		_ = mixer.Close()
	}
	return firstErr
}

// defaultRenderDeviceID returns the ID of the current default render endpoint.
func defaultRenderDeviceID() (string, error) {
	dev, err := wasapi.DefaultDevice(wasapi.Render, wasapi.Console)
	if err != nil {
		return "", err
	}
	return dev.ID, nil
}
