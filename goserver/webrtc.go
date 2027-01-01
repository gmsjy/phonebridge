package main

import (
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/opus"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

const (
	webrtcUDPPortMin      uint16 = 50000
	webrtcUDPPortMax      uint16 = 50100
	webrtcGatherTimeout          = 3 * time.Second
	webrtcDisconnectGrace        = 3 * time.Second
	webrtcMicReorderDelay        = 40 * time.Millisecond
	maxRTPReorderPackets         = 32
)

type webrtcSession struct {
	bridge *Bridge
	client *wsClient
	pc     *webrtc.PeerConnection

	speakerTrack   *webrtc.TrackLocalStaticSample
	speakerEncoder *opus.Encoder
	speakerMu      sync.Mutex
	packetBuf      []byte

	micCodec *codecSession

	ready     atomic.Bool
	closed    atomic.Bool
	closeOnce sync.Once
}

func (c *wsClient) currentRTC() *webrtcSession {
	c.rtcMu.Lock()
	defer c.rtcMu.Unlock()
	return c.rtc
}

func (c *wsClient) installRTC(session *webrtcSession) *webrtcSession {
	c.rtcMu.Lock()
	previous := c.rtc
	c.rtc = session
	c.rtcMu.Unlock()
	return previous
}

func (c *wsClient) clearRTC(session *webrtcSession) bool {
	c.rtcMu.Lock()
	defer c.rtcMu.Unlock()
	if c.rtc != session {
		return false
	}
	c.rtc = nil
	return true
}

func (c *wsClient) detachRTC() *webrtcSession {
	c.rtcMu.Lock()
	session := c.rtc
	c.rtc = nil
	c.rtcMu.Unlock()
	return session
}

func (c *wsClient) webRTCReady() bool {
	session := c.currentRTC()
	return session != nil && session.ready.Load()
}

func (c *wsClient) fallbackWebRTC(notify bool) {
	session := c.currentRTC()
	if session == nil {
		return
	}
	session.fallback("浏览器请求回退", notify)
}

func newWebRTCSession(bridge *Bridge, client *wsClient) (*webrtcSession, error) {
	settingEngine := webrtc.SettingEngine{}
	if err := settingEngine.SetEphemeralUDPPortRange(webrtcUDPPortMin, webrtcUDPPortMax); err != nil {
		return nil, fmt.Errorf("配置 WebRTC UDP 端口范围失败：%w", err)
	}
	if iface := interfaceNameForIP(bridge.advertiseIP); iface != "" {
		settingEngine.SetInterfaceFilter(func(name string) bool {
			return name == iface
		})
	}

	mediaEngine := &webrtc.MediaEngine{}
	if err := mediaEngine.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeOpus,
			ClockRate:   sampleRate,
			Channels:    speakerChannels,
			SDPFmtpLine: "minptime=10;useinbandfec=1",
		},
		PayloadType: 111,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, fmt.Errorf("注册 WebRTC Opus 编码失败：%w", err)
	}

	registry := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(mediaEngine, registry); err != nil {
		return nil, fmt.Errorf("注册 WebRTC 拦截器失败：%w", err)
	}
	// Pion 默认只为视频声明 NACK。音频显式声明后，浏览器和 Pion 才会
	// 按 SDP 协商重传，短时丢包无需立刻扩展为 PLC。
	mediaEngine.RegisterFeedback(webrtc.RTCPFeedback{Type: "nack"}, webrtc.RTPCodecTypeAudio)

	api := webrtc.NewAPI(
		webrtc.WithMediaEngine(mediaEngine),
		webrtc.WithInterceptorRegistry(registry),
		webrtc.WithSettingEngine(settingEngine),
	)
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, fmt.Errorf("创建 WebRTC PeerConnection 失败：%w", err)
	}

	speakerTrack, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeOpus,
			ClockRate:   sampleRate,
			Channels:    speakerChannels,
			SDPFmtpLine: "minptime=10;useinbandfec=1",
		},
		"speaker",
		"phonebridge",
	)
	if err != nil {
		_ = pc.Close()
		return nil, fmt.Errorf("创建 WebRTC 扬声器轨道失败：%w", err)
	}
	sender, err := pc.AddTrack(speakerTrack)
	if err != nil {
		_ = pc.Close()
		return nil, fmt.Errorf("添加 WebRTC 扬声器轨道失败：%w", err)
	}
	go drainRTPSenderRTCP(sender)

	speakerEncoder, err := newOpusEncoder(
		speakerChannels,
		opusSpeakerBitrate,
		opus.ApplicationAudio,
	)
	if err != nil {
		_ = pc.Close()
		return nil, fmt.Errorf("初始化 WebRTC Opus 编码器失败：%w", err)
	}
	if err := applySpeakerLossRate(speakerEncoder, bridge.opusLossRate); err != nil {
		_ = pc.Close()
		return nil, fmt.Errorf("设置 Opus 丢包率参数失败：%w", err)
	}

	micCodec := newCodecSession()
	decoder, err := opus.NewDecoderWithOutput(sampleRate, micChannels)
	if err != nil {
		_ = pc.Close()
		return nil, fmt.Errorf("初始化 WebRTC Opus 解码器失败：%w", err)
	}
	micCodec.mic = codecOpus
	micCodec.micDecoder = &decoder

	session := &webrtcSession{
		bridge:         bridge,
		client:         client,
		pc:             pc,
		speakerTrack:   speakerTrack,
		speakerEncoder: speakerEncoder,
		micCodec:       micCodec,
	}
	pc.OnTrack(session.handleRemoteTrack)
	pc.OnConnectionStateChange(session.handleConnectionState)
	return session, nil
}

func drainRTPSenderRTCP(sender *webrtc.RTPSender) {
	buffer := make([]byte, 1500)
	for {
		if _, _, err := sender.Read(buffer); err != nil {
			return
		}
	}
}

func (b *Bridge) handleWebRTCOffer(client *wsClient, sdp string) {
	client.rtcOfferMu.Lock()
	defer client.rtcOfferMu.Unlock()

	if b.currentClient() != client {
		return
	}
	session, err := newWebRTCSession(b, client)
	if err != nil {
		b.rtcErrors.Add(1)
		log.Printf("WebRTC 会话初始化失败：%v", err)
		sendWebRTCFallback(client, "WebRTC 初始化失败")
		return
	}
	previous := client.installRTC(session)
	if previous != nil {
		previous.Close()
	}

	answer, err := session.answerOffer(sdp)
	if err != nil {
		if client.clearRTC(session) {
			session.Close()
			b.rtcErrors.Add(1)
			log.Printf("WebRTC 协商失败：%v", err)
			sendWebRTCFallback(client, "WebRTC 协商失败")
		}
		return
	}
	if b.currentClient() != client || client.currentRTC() != session {
		session.Close()
		return
	}
	reply, _ := json.Marshal(map[string]any{
		"type":       "webrtc-answer",
		"sdp":        answer,
		"udpPortMin": webrtcUDPPortMin,
		"udpPortMax": webrtcUDPPortMax,
	})
	if err := client.writeText(string(reply)); err != nil {
		session.Close()
	}
}

func (s *webrtcSession) answerOffer(sdp string) (string, error) {
	if err := s.pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  sdp,
	}); err != nil {
		return "", fmt.Errorf("设置远端 offer 失败：%w", err)
	}
	answer, err := s.pc.CreateAnswer(nil)
	if err != nil {
		return "", fmt.Errorf("创建 answer 失败：%w", err)
	}
	gathered := webrtc.GatheringCompletePromise(s.pc)
	if err := s.pc.SetLocalDescription(answer); err != nil {
		return "", fmt.Errorf("设置本地 answer 失败：%w", err)
	}
	select {
	case <-gathered:
	case <-time.After(webrtcGatherTimeout):
		return "", fmt.Errorf("ICE candidate 收集超时")
	}
	local := s.pc.LocalDescription()
	if local == nil || local.SDP == "" {
		return "", fmt.Errorf("WebRTC answer 为空")
	}
	return local.SDP, nil
}

func (s *webrtcSession) handleConnectionState(state webrtc.PeerConnectionState) {
	if s.closed.Load() || s.client.currentRTC() != s {
		return
	}
	switch state {
	case webrtc.PeerConnectionStateConnected:
		if s.ready.CompareAndSwap(false, true) {
			reply, _ := json.Marshal(map[string]any{
				"type":       "webrtc-ready",
				"transport":  "webrtc",
				"udpPortMin": webrtcUDPPortMin,
				"udpPortMax": webrtcUDPPortMax,
			})
			if err := s.client.writeText(string(reply)); err != nil {
				s.fallback("发送 WebRTC 就绪消息失败", false)
			}
		}
	case webrtc.PeerConnectionStateFailed:
		s.fallback("WebRTC 连接失败", true)
	case webrtc.PeerConnectionStateDisconnected:
		time.AfterFunc(webrtcDisconnectGrace, func() {
			if !s.closed.Load() &&
				s.client.currentRTC() == s &&
				s.pc.ConnectionState() == webrtc.PeerConnectionStateDisconnected {
				s.fallback("WebRTC 连接中断", true)
			}
		})
	case webrtc.PeerConnectionStateClosed:
		if !s.closed.Load() && s.client.currentRTC() == s {
			s.fallback("WebRTC 连接已关闭", true)
		}
	}
}

func (s *webrtcSession) fallback(reason string, notify bool) {
	if s.closed.Swap(true) {
		return
	}
	s.ready.Store(false)
	current := s.client.clearRTC(s)
	if current && notify {
		sendWebRTCFallback(s.client, reason)
	}
	go func() {
		_ = s.pc.Close()
	}()
}

func (s *webrtcSession) Close() {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		s.ready.Store(false)
		s.client.clearRTC(s)
		_ = s.pc.Close()
	})
}

func sendWebRTCFallback(client *wsClient, reason string) {
	reply, _ := json.Marshal(map[string]any{
		"type":   "webrtc-fallback",
		"reason": reason,
	})
	_ = client.writeText(string(reply))
}

func (b *Bridge) sendSpeakerOverWebRTC(frame queuedSpeakerFrame) bool {
	client := b.currentClient()
	if client == nil {
		return false
	}
	session := client.currentRTC()
	if session == nil || !session.ready.Load() {
		return false
	}
	if err := session.writeSpeaker(frame.pcm); err != nil {
		b.rtcErrors.Add(1)
		session.fallback("WebRTC 发送音频失败", true)
		return false
	}
	b.sentFrames.Add(1)
	b.rtcSpeakerFrames.Add(1)
	return true
}

func (s *webrtcSession) writeSpeaker(pcm []byte) error {
	if s.closed.Load() || !s.ready.Load() {
		return fmt.Errorf("WebRTC 会话未就绪")
	}
	if len(pcm) != speakerFrameBytes {
		return fmt.Errorf("WebRTC 扬声器 PCM 长度异常：%d", len(pcm))
	}

	s.speakerMu.Lock()
	if s.packetBuf == nil {
		s.packetBuf = make([]byte, opusEncodeBufferBytes)
	}
	n, err := s.speakerEncoder.Encode(pcm, s.packetBuf)
	packet := s.packetBuf
	s.speakerMu.Unlock()
	// WriteSample 内部由 OpusPayloader 同步复制 payload，返回后才能复用
	// packetBuf；因此这里在锁外使用是安全的。
	if err != nil {
		return fmt.Errorf("WebRTC Opus 编码失败：%w", err)
	}
	if n < 1 || n > opusMaxPacketBytes {
		return fmt.Errorf("WebRTC Opus 包长度异常：%d", n)
	}
	if err := s.speakerTrack.WriteSample(media.Sample{
		Data:     packet[:n],
		Duration: frameMS * time.Millisecond,
	}); err != nil {
		return fmt.Errorf("写入 WebRTC 音频轨道失败：%w", err)
	}
	return nil
}

func (s *webrtcSession) handleRemoteTrack(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
	if track.Kind() != webrtc.RTPCodecTypeAudio ||
		track.Codec().MimeType != webrtc.MimeTypeOpus {
		s.fallback("收到不支持的 WebRTC 媒体格式", true)
		return
	}
	reorder := newRTPReorderBuffer(webrtcMicReorderDelay, s.bridge.decodeWebRTCMic)
	defer reorder.Close()
	for {
		packet, _, err := track.ReadRTP()
		if err != nil {
			return
		}
		reorder.Push(uint32(packet.SequenceNumber), packet.Payload)
	}
}

func (b *Bridge) decodeWebRTCMic(seq uint32, packet []byte) {
	client := b.currentClient()
	if client == nil {
		return
	}
	session := client.currentRTC()
	if session == nil || !session.ready.Load() {
		return
	}
	if len(packet) == 0 {
		// WebRTC Opus 在静音/DTX 阶段会发送空载荷 RTP 包。它表示
		// 连续的静音，而不是网络缺口，因此只推进序列号，不触发 PLC。
		session.micCodec.observeMicSequence(seq)
		return
	}
	frames, stats, err := session.micCodec.decodeMicOpusPacket(seq, packet)
	for _, frame := range frames {
		b.feedMic(frame)
	}
	b.opusSeqGaps.Add(int64(stats.gaps))
	b.opusPLCFrames.Add(int64(stats.plcFrames))
	b.opusFECFrames.Add(int64(stats.fecFrames))
	b.opusDuplicates.Add(int64(stats.duplicates))
	if err != nil {
		b.rtcErrors.Add(1)
		b.opusErrors.Add(1)
		log.Printf("WebRTC Opus 解码失败：%v", err)
		return
	}
	if stats.duplicates == 0 {
		b.opusRecvFrames.Add(1)
		b.rtcMicFrames.Add(1)
	}
}

type rtpReorderBuffer struct {
	mu      sync.Mutex
	delay   time.Duration
	emit    func(uint32, []byte)
	next    uint32
	started bool
	closed  bool
	packets map[uint32]reorderedPacket
	timer   *time.Timer
}

type reorderedPacket struct {
	seq     uint32
	payload []byte
}

func newRTPReorderBuffer(delay time.Duration, emit func(uint32, []byte)) *rtpReorderBuffer {
	return &rtpReorderBuffer{
		delay:   delay,
		emit:    emit,
		packets: make(map[uint32]reorderedPacket),
	}
}

func (r *rtpReorderBuffer) Push(seq uint32, payload []byte) {
	seq &= 0xffff
	ready := make([]reorderedPacket, 0, 4)
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	if !r.started {
		r.started = true
		r.next = seq
		ready = append(ready, r.takeLocked(seq, payload))
		r.next = nextRTPSequence(r.next)
		ready = append(ready, r.drainLocked()...)
		r.mu.Unlock()
		r.emitReady(ready)
		return
	}

	delta := rtpSequenceDelta(seq, r.next)
	switch {
	case delta < 0:
		r.mu.Unlock()
		return
	case delta == 0:
		ready = append(ready, r.takeLocked(seq, payload))
		r.next = nextRTPSequence(r.next)
		ready = append(ready, r.drainLocked()...)
	case delta > maxRTPReorderPackets:
		clear(r.packets)
		if r.timer != nil {
			r.timer.Stop()
			r.timer = nil
		}
		ready = append(ready, r.takeLocked(seq, payload))
		r.next = nextRTPSequence(seq)
	default:
		if _, exists := r.packets[seq]; !exists {
			r.packets[seq] = reorderedPacket{
				seq:     seq,
				payload: append([]byte(nil), payload...),
			}
		}
		if r.timer == nil {
			r.timer = time.AfterFunc(r.delay, r.flush)
		}
	}
	if len(r.packets) == 0 && r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	r.mu.Unlock()
	r.emitReady(ready)
}

func (r *rtpReorderBuffer) takeLocked(seq uint32, payload []byte) reorderedPacket {
	if buffered, ok := r.packets[seq]; ok {
		delete(r.packets, seq)
		return buffered
	}
	return reorderedPacket{seq: seq, payload: append([]byte(nil), payload...)}
}

func (r *rtpReorderBuffer) drainLocked() []reorderedPacket {
	var ready []reorderedPacket
	for {
		packet, ok := r.packets[r.next]
		if !ok {
			return ready
		}
		delete(r.packets, r.next)
		ready = append(ready, packet)
		r.next = nextRTPSequence(r.next)
	}
}

func (r *rtpReorderBuffer) flush() {
	r.mu.Lock()
	if r.closed || len(r.packets) == 0 {
		r.timer = nil
		r.mu.Unlock()
		return
	}
	r.timer = nil
	var selected uint32
	selectedDelta := int32(maxRTPReorderPackets + 1)
	for seq := range r.packets {
		delta := rtpSequenceDelta(seq, r.next)
		if delta > 0 && delta < selectedDelta {
			selected = seq
			selectedDelta = delta
		}
	}
	ready := []reorderedPacket{r.packets[selected]}
	delete(r.packets, selected)
	r.next = nextRTPSequence(selected)
	ready = append(ready, r.drainLocked()...)
	if len(r.packets) > 0 {
		r.timer = time.AfterFunc(r.delay, r.flush)
	}
	r.mu.Unlock()
	r.emitReady(ready)
}

func nextRTPSequence(seq uint32) uint32 {
	return (seq + 1) & 0xffff
}

func rtpSequenceDelta(seq, next uint32) int32 {
	return int32(int16(uint16(seq) - uint16(next)))
}

func (r *rtpReorderBuffer) emitReady(packets []reorderedPacket) {
	for _, packet := range packets {
		r.emit(packet.seq, packet.payload)
	}
}

func (r *rtpReorderBuffer) Close() {
	r.mu.Lock()
	r.closed = true
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	clear(r.packets)
	r.mu.Unlock()
}
