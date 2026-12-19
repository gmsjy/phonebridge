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
func (c *SpeakerCapture) Stop() {
	c.stopOnce.Do(func() {
		close(c.stopCh)
		c.streamMu.Lock()
		if c.stream != nil {
			_ = c.stream.Close()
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
		if c.stream == stream {
			c.stream = nil
		}
		c.streamMu.Unlock()
		_ = stream.Close()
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

// MicSink records the phone microphone and optionally feeds a virtual cable's
// playback endpoint. Noise reduction is applied before both destinations.
type MicSink struct {
	recordDir     string
	recordEnabled bool
	virtualName   string
	denoiser      *Denoiser

	stats AudioStats

	playCh   chan []byte
	stopCh   chan struct{}
	doneCh   chan struct{}
	stopOnce sync.Once

	streamMu sync.Mutex
	player   *wasapi.Stream

	mu                  sync.Mutex
	wav                 *WAVWriter
	wavPath             string
	errMsg              string
	playError           string
	resolvedVirtualName string
}

// NewMicSink creates the microphone sink.
func NewMicSink(recordDir string, record bool, virtualName string, denoiser *Denoiser) *MicSink {
	if !record {
		recordDir = ""
	}
	return &MicSink{
		recordDir:     recordDir,
		recordEnabled: recordDir != "",
		virtualName:   virtualName,
		denoiser:      denoiser,
		stopCh:        make(chan struct{}),
		doneCh:        make(chan struct{}),
	}
}

// Start launches the virtual playback worker when configured.
func (s *MicSink) Start() {
	if s.virtualName == "" {
		close(s.doneCh)
		return
	}
	s.playCh = make(chan []byte, 16)
	go s.playLoop()
}

// Stop closes files and the virtual playback stream.
func (s *MicSink) Stop() {
	s.stopOnce.Do(func() {
		close(s.stopCh)
		s.streamMu.Lock()
		if s.player != nil {
			_ = s.player.Close()
		}
		s.streamMu.Unlock()
	})
	select {
	case <-s.doneCh:
	case <-time.After(3 * time.Second):
	}
	s.mu.Lock()
	if s.wav != nil {
		_ = s.wav.Close()
		s.wav = nil
	}
	s.mu.Unlock()
}

// Feed accepts one mono 20 ms frame from the phone.
func (s *MicSink) Feed(pcm []byte) {
	if len(pcm) != micFrameBytes {
		s.stats.Dropped.Add(1)
		return
	}
	if s.denoiser != nil {
		pcm = s.denoiser.Process(pcm)
	}
	s.stats.FramesReceived.Add(1)

	wrote := false
	if s.recordEnabled {
		if err := s.writeWAV(pcm); err != nil {
			s.setWAVError(err)
		} else {
			wrote = true
		}
	}
	if s.playCh != nil && !s.playFailed() {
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

// Label returns a human-readable sink description.
func (s *MicSink) Label() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var parts []string
	if s.resolvedVirtualName != "" && s.playError == "" {
		parts = append(parts, "虚拟声卡 "+s.resolvedVirtualName)
	}
	if s.recordEnabled || s.wavPath != "" {
		if s.wavPath != "" {
			parts = append(parts, "录音文件 "+filepath.Base(s.wavPath))
		} else {
			parts = append(parts, "录音文件（等待手机麦克风数据）")
		}
	}
	if len(parts) == 0 {
		return "丢弃（未配置落点）"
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
	if s.playError == "" {
		s.playError = "虚拟声卡不可用：" + err.Error()
	}
}

func (s *MicSink) playFailed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.playError != ""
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
	id, name, err := resolveVirtualDevice(s.virtualName)
	if err != nil {
		s.setPlayError(err)
		log.Printf("%v（改为只录音）", err)
		return
	}
	s.mu.Lock()
	s.resolvedVirtualName = name
	s.mu.Unlock()

	cfg := wasapi.Config{Rate: sampleRate, Channels: micChannels, Format: wasapi.S16, Buffer: 50 * time.Millisecond}
	player, err := wasapi.OpenPlayback(id, cfg)
	channels := micChannels
	if err != nil {
		mix, mixErr := wasapi.MixFormat(id, wasapi.Render)
		if mixErr != nil {
			s.setPlayError(fmt.Errorf("打开 %s 失败：%w", name, err))
			log.Printf("虚拟声卡不可用：%v", err)
			return
		}
		channels = mix.Channels
		if channels < 1 {
			channels = 1
		}
		cfg.Channels = channels
		player, err = wasapi.OpenPlayback(id, cfg)
	}
	if err != nil {
		s.setPlayError(fmt.Errorf("打开 %s 失败：%w", name, err))
		log.Printf("虚拟声卡不可用：%v", err)
		return
	}

	s.streamMu.Lock()
	if s.isStopping() {
		s.streamMu.Unlock()
		_ = player.Close()
		return
	}
	s.player = player
	s.streamMu.Unlock()
	defer func() {
		s.streamMu.Lock()
		if s.player == player {
			s.player = nil
		}
		s.streamMu.Unlock()
		_ = player.Close()
	}()
	log.Printf("手机麦克风已接入虚拟声卡播放端：%s", name)

	for {
		select {
		case <-s.stopCh:
			return
		case pcm := <-s.playCh:
			if channels > 1 {
				pcm = spreadMono(pcm, channels)
			}
			if _, err := player.Write(pcm); err != nil {
				if !s.isStopping() {
					s.setPlayError(fmt.Errorf("写入 %s 失败：%w", name, err))
					log.Printf("写虚拟声卡失败：%v", err)
				}
				return
			}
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
	return "", "", fmt.Errorf("未找到虚拟声卡 %q", name)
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
