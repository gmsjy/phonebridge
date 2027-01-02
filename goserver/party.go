package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/opus"
)

const (
	partyProtocolMagic    = "PBR1"
	partyHeaderBytes      = 28
	partyMaxDevices       = 4
	partyDefaultLeadMS    = 300.0
	partyDefaultStateTick = 2 * time.Second
	partyWriteTimeout     = 3 * time.Second
	partyPingInterval     = 15 * time.Second
	partyReadWait         = 45 * time.Second
	partyReadLimit        = 16 * 1024
	partyAudioQueue       = 16
	partyControlQueue     = 8
	partyOpusBitrate      = 64000
)

type partyClock interface {
	nowMS() float64
}

type partyRealClock struct {
	origin time.Time
}

func newPartyRealClock() partyClock {
	return &partyRealClock{origin: time.Now()}
}

func (c *partyRealClock) nowMS() float64 {
	return float64(time.Since(c.origin).Nanoseconds()) / 1e6
}

type partyCapture interface {
	Start()
	Stop()
}

type partyCaptureFactory func(func([]byte)) partyCapture

type partyHubConfig struct {
	token          string
	speakerName    string
	clock          partyClock
	captureFactory partyCaptureFactory
	leadMS         float64
	stateInterval  time.Duration
	opusEnabled    bool
}

type partyDeviceInfo struct {
	ID      string `json:"id"`
	Label   string `json:"label,omitempty"`
	Channel string `json:"channel"`
	Codec   string `json:"codec"`
}

type partyStateMessage struct {
	Type           string            `json:"type"`
	Epoch          uint32            `json:"epoch"`
	Playing        bool              `json:"playing"`
	PositionMS     float64           `json:"positionMs"`
	AnchorServerMS float64           `json:"anchorServerMs"`
	LeadMS         float64           `json:"leadMs"`
	ServerNowMS    float64           `json:"serverNowMs"`
	SampleRate     int               `json:"sampleRate"`
	FrameFrames    int               `json:"frameFrames"`
	MaxDevices     int               `json:"maxDevices"`
	Codecs         []string          `json:"codecs"`
	Devices        []partyDeviceInfo `json:"devices"`
}

type partyOutbound struct {
	messageType int
	data        []byte
}

type partyPeer interface {
	WriteMessage(messageType int, data []byte) error
	WriteControl(messageType int, data []byte, deadline time.Time) error
	Close() error
}

type partyDevice struct {
	id        string
	label     string
	channel   string
	codec     string
	remote    string
	userAgent string
	host      bool
	peer      partyPeer

	control chan partyOutbound
	audio   chan partyOutbound
	done    chan struct{}
	once    sync.Once

	sentFrames    atomic.Uint64
	droppedFrames atomic.Uint64
}

func newPartyDevice(id, channel, remote, userAgent string, host bool, peer partyPeer) *partyDevice {
	return &partyDevice{
		id:        id,
		channel:   channel,
		codec:     codecPCM,
		remote:    remote,
		userAgent: userAgent,
		host:      host,
		peer:      peer,
		control:   make(chan partyOutbound, partyControlQueue),
		audio:     make(chan partyOutbound, partyAudioQueue),
		done:      make(chan struct{}),
	}
}

func (d *partyDevice) startWriter() {
	go d.writeLoop()
}

func (d *partyDevice) writeLoop() {
	ticker := time.NewTicker(partyPingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-d.done:
			return
		default:
		}

		// State changes and clock replies take priority over buffered audio.
		select {
		case message := <-d.control:
			if !d.writeMessage(message) {
				return
			}
			continue
		default:
		}

		select {
		case <-d.done:
			return
		case message := <-d.control:
			if !d.writeMessage(message) {
				return
			}
		case message := <-d.audio:
			if !d.writeMessage(message) {
				return
			}
			d.sentFrames.Add(1)
		case <-ticker.C:
			if err := d.peer.WriteControl(
				websocket.PingMessage,
				nil,
				time.Now().Add(partyWriteTimeout),
			); err != nil {
				d.stop()
				return
			}
		}
	}
}

func (d *partyDevice) writeMessage(message partyOutbound) bool {
	if err := d.peer.WriteMessage(message.messageType, message.data); err != nil {
		d.stop()
		return false
	}
	return true
}

func (d *partyDevice) enqueueControl(messageType int, data []byte) bool {
	message := partyOutbound{messageType: messageType, data: data}
	select {
	case <-d.done:
		return false
	default:
	}
	select {
	case d.control <- message:
		return true
	default:
		// Keep the newest state/control message. Stale clock replies are less
		// useful than a fresh anchor or pause/resume transition.
		select {
		case <-d.control:
		default:
		}
		select {
		case d.control <- message:
			return true
		default:
			return false
		}
	}
}

func (d *partyDevice) enqueueAudio(data []byte) bool {
	message := partyOutbound{messageType: websocket.BinaryMessage, data: data}
	select {
	case <-d.done:
		return false
	default:
	}
	select {
	case d.audio <- message:
		return true
	default:
		d.droppedFrames.Add(1)
		select {
		case <-d.audio:
		default:
		}
		select {
		case d.audio <- message:
			return true
		default:
			return false
		}
	}
}

func (d *partyDevice) stop() {
	d.once.Do(func() {
		close(d.done)
		_ = d.peer.Close()
	})
}

// PartyHub owns the independent multi-device downlink. It deliberately does
// not share the single-client Bridge transport, so existing 1:1 behavior stays
// unchanged.
type PartyHub struct {
	token          string
	speakerName    string
	speakerNames   *atomic.Value
	clock          partyClock
	captureFactory partyCaptureFactory
	leadMS         float64
	stateInterval  time.Duration
	opusEnabled    bool

	captureLifecycleMu sync.Mutex
	mu                 sync.Mutex
	devices            map[string]*partyDevice
	closed             bool
	playing            bool
	epoch              uint32
	pausedPositionMS   float64
	nextSeq            uint32
	capture            partyCapture
	captureGeneration  uint64
	opusEncoders       map[byte]*opus.Encoder

	stateStop    chan struct{}
	stateDone    chan struct{}
	shutdownOnce sync.Once
}

func newPartyHub(config partyHubConfig) *PartyHub {
	if config.clock == nil {
		config.clock = newPartyRealClock()
	}
	if config.leadMS <= 0 {
		config.leadMS = partyDefaultLeadMS
	}
	if config.stateInterval <= 0 {
		config.stateInterval = partyDefaultStateTick
	}
	speakerNames := &atomic.Value{}
	speakerNames.Store(config.speakerName)
	if config.captureFactory == nil {
		config.captureFactory = func(callback func([]byte)) partyCapture {
			speakerName, _ := speakerNames.Load().(string)
			return NewSpeakerCapture(callback, speakerName)
		}
	}
	return &PartyHub{
		token:          config.token,
		speakerName:    config.speakerName,
		speakerNames:   speakerNames,
		clock:          config.clock,
		captureFactory: config.captureFactory,
		leadMS:         config.leadMS,
		stateInterval:  config.stateInterval,
		opusEnabled:    config.opusEnabled,
		devices:        make(map[string]*partyDevice),
		opusEncoders:   make(map[byte]*opus.Encoder),
		playing:        true,
		epoch:          1,
	}
}

func normalizePartyChannel(channel string) string {
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "left":
		return "left"
	case "right":
		return "right"
	default:
		return "mono"
	}
}

func sanitizePartyLabel(label string) string {
	label = strings.TrimSpace(label)
	runes := make([]rune, 0, 32)
	for _, r := range label {
		if r < 0x20 || r == 0x7f {
			continue
		}
		runes = append(runes, r)
		if len(runes) >= 32 {
			break
		}
	}
	return string(runes)
}

func (h *PartyHub) setSpeakerName(name string) {
	if h.speakerNames != nil {
		h.speakerNames.Store(name)
	}

	h.captureLifecycleMu.Lock()
	defer h.captureLifecycleMu.Unlock()
	h.mu.Lock()
	if h.capture == nil || len(h.devices) == 0 || h.closed {
		h.mu.Unlock()
		return
	}
	oldCapture := h.capture
	h.captureGeneration++
	generation := h.captureGeneration
	capture := h.captureFactory(func(pcm []byte) {
		h.handleCapturedPCM(generation, pcm)
	})
	h.capture = capture
	h.mu.Unlock()

	oldCapture.Stop()
	capture.Start()
}

func (h *PartyHub) stopAllDevices() {
	h.captureLifecycleMu.Lock()
	defer h.captureLifecycleMu.Unlock()

	h.mu.Lock()
	if len(h.devices) == 0 {
		h.mu.Unlock()
		return
	}
	devices := make([]*partyDevice, 0, len(h.devices))
	for _, device := range h.devices {
		devices = append(devices, device)
	}
	h.devices = make(map[string]*partyDevice)
	var capture partyCapture
	if h.capture != nil {
		capture = h.capture
		h.capture = nil
		h.captureGeneration++
		h.opusEncoders = make(map[byte]*opus.Encoder)
	}
	h.mu.Unlock()

	for _, device := range devices {
		device.stop()
	}
	if capture != nil {
		capture.Stop()
	}
}

func (h *PartyHub) kickAllDevices(reason string) {
	h.mu.Lock()
	devices := make([]*partyDevice, 0, len(h.devices))
	for _, device := range h.devices {
		devices = append(devices, device)
	}
	h.mu.Unlock()
	deadline := time.Now().Add(time.Second)
	for _, device := range devices {
		_ = device.peer.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(4000, reason),
			deadline,
		)
	}
	h.stopAllDevices()
}

func normalizePartyCodec(codec string) string {
	if strings.EqualFold(strings.TrimSpace(codec), codecOpus) {
		return codecOpus
	}
	return codecPCM
}

func partyCodecCode(codec string) byte {
	if normalizePartyCodec(codec) == codecOpus {
		return 1
	}
	return 0
}

func partyCodecFromCode(code byte) string {
	if code == 1 {
		return codecOpus
	}
	return codecPCM
}

func validPartyDeviceID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' ||
			r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			continue
		}
		return false
	}
	return true
}

func newPartyDeviceID() string {
	raw := make([]byte, 9)
	if _, err := rand.Read(raw); err != nil {
		return "device-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return "device-" + base64.RawURLEncoding.EncodeToString(raw)
}

func (h *PartyHub) addDevice(device *partyDevice) (*partyDevice, error) {
	h.captureLifecycleMu.Lock()
	defer h.captureLifecycleMu.Unlock()

	var old *partyDevice
	var capture partyCapture
	startCapture := false

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, errors.New("party mode is shutting down")
	}
	old = h.devices[device.id]
	if old == nil && len(h.devices) >= partyMaxDevices {
		h.mu.Unlock()
		return nil, fmt.Errorf("party is full (%d devices)", partyMaxDevices)
	}
	device.codec = normalizePartyCodec(device.codec)
	if !h.opusEnabled {
		device.codec = codecPCM
	}
	h.devices[device.id] = device
	if len(h.devices) == 1 && h.capture == nil {
		h.captureGeneration++
		generation := h.captureGeneration
		capture = h.captureFactory(func(pcm []byte) {
			h.handleCapturedPCM(generation, pcm)
		})
		h.capture = capture
		startCapture = true
	}
	h.startStateLoopLocked()
	h.broadcastStateLocked()
	h.mu.Unlock()

	device.startWriter()
	if old != nil {
		old.stop()
	}
	if startCapture {
		capture.Start()
	}
	return old, nil
}

func (h *PartyHub) removeDevice(device *partyDevice) {
	h.captureLifecycleMu.Lock()
	defer h.captureLifecycleMu.Unlock()

	var capture partyCapture
	h.mu.Lock()
	if current := h.devices[device.id]; current != device {
		h.mu.Unlock()
		device.stop()
		return
	}
	delete(h.devices, device.id)
	if len(h.devices) == 0 && h.capture != nil {
		capture = h.capture
		h.capture = nil
		h.captureGeneration++
		h.opusEncoders = make(map[byte]*opus.Encoder)
	} else if len(h.devices) > 0 {
		h.broadcastStateLocked()
	}
	h.mu.Unlock()

	device.stop()
	if capture != nil {
		capture.Stop()
	}
}

func (h *PartyHub) startStateLoopLocked() {
	if h.stateStop != nil {
		return
	}
	h.stateStop = make(chan struct{})
	h.stateDone = make(chan struct{})
	stop, done := h.stateStop, h.stateDone
	go func() {
		defer close(done)
		ticker := time.NewTicker(h.stateInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				h.mu.Lock()
				if !h.closed && len(h.devices) > 0 {
					h.broadcastStateLocked()
				}
				h.mu.Unlock()
			}
		}
	}()
}

func (h *PartyHub) stateLocked(nowMS float64) partyStateMessage {
	position := h.pausedPositionMS
	if h.playing {
		position = nowMS - h.leadMS
	}
	devices := make([]partyDeviceInfo, 0, len(h.devices))
	for _, device := range h.devices {
		devices = append(devices, partyDeviceInfo{
			ID:      device.id,
			Label:   device.label,
			Channel: device.channel,
			Codec:   device.codec,
		})
	}
	sort.Slice(devices, func(i, j int) bool {
		return devices[i].ID < devices[j].ID
	})
	codecs := []string{codecPCM}
	if h.opusEnabled {
		codecs = append(codecs, codecOpus)
	}
	return partyStateMessage{
		Type:           "party-state",
		Epoch:          h.epoch,
		Playing:        h.playing,
		PositionMS:     position,
		AnchorServerMS: nowMS,
		LeadMS:         h.leadMS,
		ServerNowMS:    nowMS,
		SampleRate:     sampleRate,
		FrameFrames:    frameFrames,
		MaxDevices:     partyMaxDevices,
		Codecs:         codecs,
		Devices:        devices,
	}
}

func marshalPartyState(state partyStateMessage) []byte {
	data, _ := json.Marshal(state)
	return data
}

func (h *PartyHub) broadcastStateLocked() {
	data := marshalPartyState(h.stateLocked(h.clock.nowMS()))
	for _, device := range h.devices {
		device.enqueueControl(websocket.TextMessage, data)
	}
}

func (h *PartyHub) setPlaying(playing bool) (uint32, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.playing == playing {
		return h.epoch, false
	}
	nowMS := h.clock.nowMS()
	if playing {
		h.epoch++
		if h.epoch == 0 {
			h.epoch = 1
		}
		h.playing = true
	} else {
		h.pausedPositionMS = nowMS - h.leadMS
		h.playing = false
	}
	h.opusEncoders = make(map[byte]*opus.Encoder)
	h.broadcastStateLocked()
	return h.epoch, true
}

func (h *PartyHub) executePartyControl(device *partyDevice, action string) (bool, string) {
	if !device.host {
		return false, "只有电脑本机页面可以控制播放"
	}
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "pause":
		_, changed := h.setPlaying(false)
		if changed {
			return true, "已暂停"
		}
		return true, "已经是暂停状态"
	case "play":
		_, changed := h.setPlaying(true)
		if changed {
			return true, "已继续播放"
		}
		return true, "已经在播放"
	default:
		return false, "不支持的控制动作"
	}
}

func (h *PartyHub) handleCapturedPCM(generation uint64, pcm []byte) {
	h.publishPCMAt(generation, pcm, h.clock.nowMS())
}

type partyEncodedChannel struct {
	pcm  []byte
	opus []byte
}

func (h *PartyHub) publishPCMAt(generation uint64, pcm []byte, ptsMS float64) {
	if len(pcm) < 4 || len(pcm)%4 != 0 {
		return
	}
	if ptsMS < 0 {
		ptsMS = 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || !h.playing || len(h.devices) == 0 {
		return
	}
	if generation != 0 && generation != h.captureGeneration {
		return
	}
	h.nextSeq++
	seq := h.nextSeq
	epoch := h.epoch
	pts := uint64(math.Round(ptsMS))

	var needs [3]struct {
		pcm  bool
		opus bool
	}
	for _, device := range h.devices {
		need := &needs[partyChannelCode(device.channel)]
		if device.codec == codecOpus {
			need.opus = true
		} else {
			need.pcm = true
		}
	}

	var prepared [3]*partyEncodedChannel
	codecChanged := false
	for code := range needs {
		need := needs[code]
		if !need.pcm && !need.opus {
			continue
		}
		channel := partyChannelFromCode(byte(code))
		channelPCM, ok := partyPCMChannel(pcm, channel)
		if !ok {
			continue
		}
		encoded := &partyEncodedChannel{
			pcm: int16ToLittleEndian(channelPCM),
		}
		if need.opus {
			packet, err := h.encodePartyOpusLocked(byte(code), encoded.pcm)
			if err == nil {
				encoded.opus = packet
			} else {
				log.Printf("Party Opus 编码失败，已回退 PCM：%v", err)
				for _, device := range h.devices {
					if partyChannelCode(device.channel) == byte(code) &&
						device.codec == codecOpus {
						device.codec = codecPCM
						codecChanged = true
					}
				}
			}
		}
		prepared[code] = encoded
	}
	if codecChanged {
		h.broadcastStateLocked()
	}
	for _, device := range h.devices {
		encoded := prepared[partyChannelCode(device.channel)]
		if encoded == nil {
			continue
		}
		payload := encoded.pcm
		if device.codec == codecOpus {
			if len(encoded.opus) == 0 {
				continue
			}
			payload = encoded.opus
		}
		frame := encodePartyAudioFrame(
			epoch,
			seq,
			pts,
			device.channel,
			device.codec,
			payload,
		)
		device.enqueueAudio(frame)
	}
}

func (h *PartyHub) encodePartyOpusLocked(channelCode byte, pcm []byte) ([]byte, error) {
	if len(pcm) != frameFrames*2 {
		return nil, fmt.Errorf("Opus 输入长度异常：%d", len(pcm))
	}
	encoder := h.opusEncoders[channelCode]
	if encoder == nil {
		created, err := newOpusEncoder(1, partyOpusBitrate, opus.ApplicationAudio)
		if err != nil {
			return nil, err
		}
		encoder = created
		h.opusEncoders[channelCode] = encoder
	}
	packet := make([]byte, opusEncodeBufferBytes)
	n, err := encoder.Encode(pcm, packet)
	if err != nil {
		delete(h.opusEncoders, channelCode)
		return nil, err
	}
	if n < 1 || n > opusMaxPacketBytes {
		delete(h.opusEncoders, channelCode)
		return nil, fmt.Errorf("Opus 包长度异常：%d", n)
	}
	return packet[:n], nil
}

func partyChannelCode(channel string) byte {
	switch normalizePartyChannel(channel) {
	case "left":
		return 1
	case "right":
		return 2
	default:
		return 0
	}
}

func partyChannelFromCode(code byte) string {
	switch code {
	case 1:
		return "left"
	case 2:
		return "right"
	default:
		return "mono"
	}
}

func partyPCMChannel(stereoPCM []byte, channel string) ([]int16, bool) {
	if len(stereoPCM) < 4 || len(stereoPCM)%4 != 0 {
		return nil, false
	}
	count := len(stereoPCM) / 4
	result := make([]int16, count)
	channel = normalizePartyChannel(channel)
	for i := 0; i < count; i++ {
		left := int16(binary.LittleEndian.Uint16(stereoPCM[i*4:]))
		right := int16(binary.LittleEndian.Uint16(stereoPCM[i*4+2:]))
		switch channel {
		case "left":
			result[i] = left
		case "right":
			result[i] = right
		default:
			result[i] = int16((int32(left) + int32(right)) / 2)
		}
	}
	return result, true
}

func encodePartyAudioFrame(
	epoch, seq uint32,
	ptsMS uint64,
	channel, codec string,
	payload []byte,
) []byte {
	frame := make([]byte, partyHeaderBytes+len(payload))
	copy(frame[0:4], partyProtocolMagic)
	binary.LittleEndian.PutUint32(frame[4:8], epoch)
	binary.LittleEndian.PutUint32(frame[8:12], seq)
	binary.LittleEndian.PutUint64(frame[12:20], ptsMS)
	binary.LittleEndian.PutUint32(frame[20:24], sampleRate)
	frame[24] = partyChannelCode(channel)
	frame[25] = partyCodecCode(codec)
	frame[26] = 0
	frame[27] = 0
	copy(frame[partyHeaderBytes:], payload)
	return frame
}

type partyAudioFrame struct {
	Epoch   uint32
	Seq     uint32
	PTSMS   uint64
	Channel byte
	Codec   byte
	Payload []byte
}

func decodePartyAudioFrame(frame []byte) (partyAudioFrame, error) {
	if len(frame) < partyHeaderBytes || string(frame[0:4]) != partyProtocolMagic {
		return partyAudioFrame{}, errors.New("invalid party frame header")
	}
	decoded := partyAudioFrame{
		Epoch:   binary.LittleEndian.Uint32(frame[4:8]),
		Seq:     binary.LittleEndian.Uint32(frame[8:12]),
		PTSMS:   binary.LittleEndian.Uint64(frame[12:20]),
		Channel: frame[24],
		Codec:   frame[25],
		Payload: frame[partyHeaderBytes:],
	}
	if decoded.Channel > 2 || decoded.Codec > 1 {
		return partyAudioFrame{}, errors.New("invalid party frame channel or codec")
	}
	if decoded.Codec == 0 {
		if len(decoded.Payload) < 2 || len(decoded.Payload)%2 != 0 {
			return partyAudioFrame{}, errors.New("invalid party PCM payload")
		}
	} else if len(decoded.Payload) == 0 || len(decoded.Payload) > opusMaxPacketBytes {
		return partyAudioFrame{}, errors.New("invalid party Opus payload size")
	}
	return decoded, nil
}

func decodePartyPCMPayload(payload []byte) []int16 {
	pcm := make([]int16, len(payload)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(payload[i*2:]))
	}
	return pcm
}

func (h *PartyHub) status() map[string]any {
	h.mu.Lock()
	count := len(h.devices)
	playing := h.playing
	epoch := h.epoch
	leadMS := h.leadMS
	opusEnabled := h.opusEnabled
	capture := h.capture
	devices := make([]map[string]any, 0, count)
	for _, device := range h.devices {
		devices = append(devices, map[string]any{
			"id":            device.id,
			"label":         device.label,
			"channel":       device.channel,
			"codec":         device.codec,
			"remote":        device.remote,
			"userAgent":     device.userAgent,
			"host":          device.host,
			"sentFrames":    device.sentFrames.Load(),
			"droppedFrames": device.droppedFrames.Load(),
		})
	}
	h.mu.Unlock()

	status := map[string]any{
		"active":      count > 0,
		"deviceCount": count,
		"maxDevices":  partyMaxDevices,
		"playing":     playing,
		"epoch":       epoch,
		"leadMs":      leadMS,
		"opusEnabled": opusEnabled,
		"devices":     devices,
	}
	if capture != nil {
		if statter, ok := capture.(interface {
			Stats() AudioStatsSnapshot
		}); ok {
			status["capture"] = statter.Stats()
		}
		if labeler, ok := capture.(interface {
			DeviceLabel() string
			Err() string
		}); ok {
			status["captureDevice"] = labeler.DeviceLabel()
			status["captureError"] = nullableString(labeler.Err())
		}
	}
	return status
}

func (h *PartyHub) Shutdown() {
	h.shutdownOnce.Do(func() {
		h.captureLifecycleMu.Lock()
		defer h.captureLifecycleMu.Unlock()

		h.mu.Lock()
		h.closed = true
		stop, done := h.stateStop, h.stateDone
		capture := h.capture
		h.capture = nil
		h.captureGeneration++
		devices := make([]*partyDevice, 0, len(h.devices))
		for _, device := range h.devices {
			devices = append(devices, device)
		}
		h.devices = make(map[string]*partyDevice)
		h.mu.Unlock()

		if stop != nil {
			close(stop)
			<-done
		}
		for _, device := range devices {
			device.stop()
		}
		if capture != nil {
			capture.Stop()
		}
	})
}

func (h *PartyHub) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	if !tokenMatches(r, h.token) {
		http.Error(w, "forbidden: bad token", http.StatusForbidden)
		return
	}
	deviceID := strings.TrimSpace(r.URL.Query().Get("deviceId"))
	if deviceID == "" {
		deviceID = newPartyDeviceID()
	}
	if !validPartyDeviceID(deviceID) {
		http.Error(w, "invalid deviceId", http.StatusBadRequest)
		return
	}
	channel := normalizePartyChannel(r.URL.Query().Get("channel"))
	if !h.canAcceptDevice(deviceID) {
		http.Error(w, "conflict: party is full", http.StatusConflict)
		return
	}

	upgrader := websocket.Upgrader{
		ReadBufferSize:  4096,
		WriteBufferSize: 4096,
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("Party WebSocket 升级失败：%v", err)
		return
	}
	device := newPartyDevice(
		deviceID,
		channel,
		r.RemoteAddr,
		r.UserAgent(),
		isLoopback(r.RemoteAddr),
		conn,
	)
	device.codec = normalizePartyCodec(r.URL.Query().Get("codec"))
	device.label = sanitizePartyLabel(r.URL.Query().Get("label"))
	if _, err := h.addDevice(device); err != nil {
		data, _ := json.Marshal(map[string]any{
			"type":    "party-error",
			"message": err.Error(),
		})
		_ = conn.WriteMessage(websocket.TextMessage, data)
		device.stop()
		return
	}
	defer func() {
		device.stop()
		h.removeDevice(device)
		log.Printf("Party 设备已断开：%s (%s)", device.id, device.channel)
	}()
	log.Printf("Party 设备已连接：%s (%s)", device.id, device.channel)

	conn.SetReadLimit(partyReadLimit)
	_ = conn.SetReadDeadline(time.Now().Add(partyReadWait))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(partyReadWait))
	})
	for {
		messageType, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(partyReadWait))
		if messageType != websocket.TextMessage {
			continue
		}
		var message struct {
			Type   string  `json:"type"`
			Action string  `json:"action"`
			Codec  string  `json:"codec"`
			T0     float64 `json:"t0"`
		}
		if json.Unmarshal(data, &message) != nil {
			continue
		}
		switch message.Type {
		case "clock-ping":
			t1 := h.clock.nowMS()
			reply, _ := json.Marshal(map[string]any{
				"type": "clock-pong",
				"t0":   message.T0,
				"t1":   t1,
				"t2":   h.clock.nowMS(),
			})
			device.enqueueControl(websocket.TextMessage, reply)
		case "party-control":
			ok, text := h.executePartyControl(device, message.Action)
			reply, _ := json.Marshal(map[string]any{
				"type":    "party-control-result",
				"action":  message.Action,
				"ok":      ok,
				"message": text,
			})
			device.enqueueControl(websocket.TextMessage, reply)
		case "party-codec":
			codec := h.setDeviceCodec(device, message.Codec)
			reply, _ := json.Marshal(map[string]any{
				"type":  "party-codec-result",
				"codec": codec,
			})
			device.enqueueControl(websocket.TextMessage, reply)
		}
	}
}

func (h *PartyHub) setDeviceCodec(device *partyDevice, requested string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	codec := normalizePartyCodec(requested)
	if !h.opusEnabled {
		codec = codecPCM
	}
	if current := h.devices[device.id]; current == device && device.codec != codec {
		device.codec = codec
		h.broadcastStateLocked()
	}
	return codec
}

func (h *PartyHub) deviceCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.devices)
}

func (h *PartyHub) executeHostControl(action string) (bool, string) {
	return h.executePartyControl(&partyDevice{host: true}, action)
}

func (h *PartyHub) canAcceptDevice(deviceID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	if _, exists := h.devices[deviceID]; exists {
		return true
	}
	return len(h.devices) < partyMaxDevices
}
