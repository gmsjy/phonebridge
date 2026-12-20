package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/opus"
)

type fakePartyClock struct {
	mu  sync.Mutex
	now float64
}

func (c *fakePartyClock) nowMS() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakePartyClock) set(now float64) {
	c.mu.Lock()
	c.now = now
	c.mu.Unlock()
}

func (c *fakePartyClock) add(delta float64) {
	c.mu.Lock()
	c.now += delta
	c.mu.Unlock()
}

type fakePartyCapture struct {
	started atomic.Int32
	stopped atomic.Int32
}

func (c *fakePartyCapture) Start() {
	c.started.Add(1)
}

func (c *fakePartyCapture) Stop() {
	c.stopped.Add(1)
}

type fakePartyPeer struct {
	messages chan partyOutbound
	closed   atomic.Bool
}

func newFakePartyPeer() *fakePartyPeer {
	return &fakePartyPeer{messages: make(chan partyOutbound, 128)}
}

func (p *fakePartyPeer) WriteMessage(messageType int, data []byte) error {
	if p.closed.Load() {
		return fmt.Errorf("peer closed")
	}
	p.messages <- partyOutbound{messageType: messageType, data: data}
	return nil
}

func (p *fakePartyPeer) WriteControl(int, []byte, time.Time) error {
	if p.closed.Load() {
		return fmt.Errorf("peer closed")
	}
	return nil
}

func (p *fakePartyPeer) Close() error {
	p.closed.Store(true)
	return nil
}

func newTestPartyHub(clock *fakePartyClock, captures *[]*fakePartyCapture) *PartyHub {
	return newPartyHub(partyHubConfig{
		token:         "token",
		clock:         clock,
		leadMS:        300,
		stateInterval: time.Hour,
		captureFactory: func(func([]byte)) partyCapture {
			capture := &fakePartyCapture{}
			if captures != nil {
				*captures = append(*captures, capture)
			}
			return capture
		},
	})
}

func newOpusTestPartyHub(clock *fakePartyClock) *PartyHub {
	hub := newTestPartyHub(clock, nil)
	hub.opusEnabled = true
	return hub
}

func waitPartyMessage(t *testing.T, peer *fakePartyPeer, binary bool) partyOutbound {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case message := <-peer.messages:
			if (message.messageType == websocket.BinaryMessage) == binary {
				return message
			}
		case <-deadline:
			t.Fatalf("timed out waiting for binary=%v", binary)
		}
	}
}

func waitPartyStateDevices(t *testing.T, peer *fakePartyPeer, count int) map[string]any {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case message := <-peer.messages:
			if message.messageType != websocket.TextMessage {
				continue
			}
			var state map[string]any
			if json.Unmarshal(message.data, &state) != nil || state["type"] != "party-state" {
				continue
			}
			devices, _ := state["devices"].([]any)
			if len(devices) == count {
				return state
			}
		case <-deadline:
			t.Fatalf("timed out waiting for party-state with %d devices", count)
		}
	}
}

func listenerPCM(left, right []int16) []byte {
	pcm := make([]byte, len(left)*4)
	for i := range left {
		binary.LittleEndian.PutUint16(pcm[i*4:], uint16(left[i]))
		binary.LittleEndian.PutUint16(pcm[i*4+2:], uint16(right[i]))
	}
	return pcm
}

func TestPartyPCMChannelSelectionAndMix(t *testing.T) {
	pcm := listenerPCM(
		[]int16{1000, -2000, 32767},
		[]int16{3000, 2000, -32768},
	)
	mono, ok := partyPCMChannel(pcm, "mono")
	if !ok {
		t.Fatal("mono conversion failed")
	}
	if fmt.Sprint(mono) != "[2000 0 0]" {
		t.Fatalf("mono = %v, want [2000 0 0]", mono)
	}
	left, _ := partyPCMChannel(pcm, "left")
	right, _ := partyPCMChannel(pcm, "right")
	if fmt.Sprint(left) != "[1000 -2000 32767]" {
		t.Fatalf("left = %v", left)
	}
	if fmt.Sprint(right) != "[3000 2000 -32768]" {
		t.Fatalf("right = %v", right)
	}
}

func TestPartyAudioFrameRoundTrip(t *testing.T) {
	input := []int16{1, -2, 32767, -32768}
	frame := encodePartyAudioFrame(
		9,
		42,
		123456,
		"mono",
		codecPCM,
		int16ToLittleEndian(input),
	)
	decoded, err := decodePartyAudioFrame(frame)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Epoch != 9 || decoded.Seq != 42 || decoded.PTSMS != 123456 ||
		partyChannelFromCode(decoded.Channel) != "mono" ||
		partyCodecFromCode(decoded.Codec) != codecPCM {
		t.Fatalf("decoded header = %+v", decoded)
	}
	pcm := decodePartyPCMPayload(decoded.Payload)
	if fmt.Sprint(pcm) != fmt.Sprint(input) {
		t.Fatalf("decoded PCM = %v, want %v", pcm, input)
	}
}

func TestPartyOpusEncodesOncePerChannelAndDecodesTo20msMono(t *testing.T) {
	clock := &fakePartyClock{now: 1000}
	hub := newOpusTestPartyHub(clock)
	defer hub.Shutdown()

	frames := make([]int16, frameFrames)
	for i := range frames {
		frames[i] = int16(((i * 37) % 20000) - 10000)
	}
	left := append([]int16(nil), frames...)
	right := make([]int16, frameFrames)
	copy(right, frames)
	input := listenerPCM(left, right)

	peers := make([]*fakePartyPeer, 0, 2)
	for i := 0; i < 2; i++ {
		peer := newFakePartyPeer()
		device := newPartyDevice(
			fmt.Sprintf("opus-%d", i),
			"mono",
			"test",
			"test",
			false,
			peer,
		)
		device.codec = codecOpus
		if _, err := hub.addDevice(device); err != nil {
			t.Fatal(err)
		}
		peers = append(peers, peer)
	}

	hub.publishPCMAt(0, input, 1020)
	wireFrames := make([][]byte, len(peers))
	for i, peer := range peers {
		wireFrames[i] = waitPartyMessage(t, peer, true).data
	}
	if !bytes.Equal(wireFrames[0], wireFrames[1]) {
		t.Fatal("devices on the same channel did not receive the same encoded Opus payload")
	}

	decoded, err := decodePartyAudioFrame(wireFrames[0])
	if err != nil {
		t.Fatal(err)
	}
	if partyCodecFromCode(decoded.Codec) != codecOpus ||
		partyChannelFromCode(decoded.Channel) != "mono" ||
		len(decoded.Payload) >= len(input)/2 {
		t.Fatalf("Opus frame header/codec/payload invalid: %+v", decoded)
	}

	decoder, err := opus.NewDecoderWithOutput(sampleRate, 1)
	if err != nil {
		t.Fatal(err)
	}
	pcm := make([]int16, frameFrames)
	n, err := decoder.DecodeToInt16(decoded.Payload, pcm)
	if err != nil {
		t.Fatal(err)
	}
	if n != frameFrames {
		t.Fatalf("decoded samples = %d, want %d", n, frameFrames)
	}
}

func TestPartySameChannelMixedCodecSharesFrameMetadata(t *testing.T) {
	clock := &fakePartyClock{now: 1000}
	hub := newOpusTestPartyHub(clock)
	defer hub.Shutdown()

	left := make([]int16, frameFrames)
	for i := range left {
		left[i] = int16(((i * 53) % 18000) - 9000)
	}
	right := make([]int16, frameFrames)
	input := listenerPCM(left, right)

	opusPeer := newFakePartyPeer()
	opusDevice := newPartyDevice("opus-left", "left", "test", "test", false, opusPeer)
	opusDevice.codec = codecOpus
	if _, err := hub.addDevice(opusDevice); err != nil {
		t.Fatal(err)
	}
	pcmPeer := newFakePartyPeer()
	pcmDevice := newPartyDevice("pcm-left", "left", "test", "test", false, pcmPeer)
	pcmDevice.codec = codecPCM
	if _, err := hub.addDevice(pcmDevice); err != nil {
		t.Fatal(err)
	}

	hub.publishPCMAt(0, input, 1040)

	opusFrame, err := decodePartyAudioFrame(waitPartyMessage(t, opusPeer, true).data)
	if err != nil {
		t.Fatal(err)
	}
	pcmFrame, err := decodePartyAudioFrame(waitPartyMessage(t, pcmPeer, true).data)
	if err != nil {
		t.Fatal(err)
	}
	if opusFrame.Epoch != pcmFrame.Epoch ||
		opusFrame.Seq != pcmFrame.Seq ||
		opusFrame.PTSMS != pcmFrame.PTSMS {
		t.Fatalf("mixed codec frame metadata diverged: opus=%+v pcm=%+v", opusFrame, pcmFrame)
	}
	if partyChannelFromCode(opusFrame.Channel) != "left" ||
		partyChannelFromCode(pcmFrame.Channel) != "left" {
		t.Fatalf("mixed codec channels = %s/%s, want left/left",
			partyChannelFromCode(opusFrame.Channel),
			partyChannelFromCode(pcmFrame.Channel),
		)
	}
	if partyCodecFromCode(opusFrame.Codec) != codecOpus ||
		partyCodecFromCode(pcmFrame.Codec) != codecPCM {
		t.Fatalf("mixed codec wire codecs = %s/%s, want opus/pcm",
			partyCodecFromCode(opusFrame.Codec),
			partyCodecFromCode(pcmFrame.Codec),
		)
	}
	decodedPCM := decodePartyPCMPayload(pcmFrame.Payload)
	if fmt.Sprint(decodedPCM) != fmt.Sprint(left) {
		t.Fatal("PCM device did not receive the left channel samples")
	}

	decoder, err := opus.NewDecoderWithOutput(sampleRate, 1)
	if err != nil {
		t.Fatal(err)
	}
	decodedOpus := make([]int16, frameFrames)
	n, err := decoder.DecodeToInt16(opusFrame.Payload, decodedOpus)
	if err != nil {
		t.Fatal(err)
	}
	if n != frameFrames {
		t.Fatalf("decoded Opus samples = %d, want %d", n, frameFrames)
	}
}

func TestPartyOpusEncoderFailureFallsBackToPCM(t *testing.T) {
	clock := &fakePartyClock{now: 1000}
	hub := newOpusTestPartyHub(clock)
	defer hub.Shutdown()

	peer := newFakePartyPeer()
	device := newPartyDevice("opus", "left", "test", "test", false, peer)
	device.codec = codecOpus
	if _, err := hub.addDevice(device); err != nil {
		t.Fatal(err)
	}
	hub.publishPCMAt(
		0,
		listenerPCM([]int16{123}, []int16{456}),
		1020,
	)

	decoded, err := decodePartyAudioFrame(waitPartyMessage(t, peer, true).data)
	if err != nil {
		t.Fatal(err)
	}
	if partyCodecFromCode(decoded.Codec) != codecPCM {
		t.Fatalf("wire codec = %s, want pcm after encoder failure",
			partyCodecFromCode(decoded.Codec))
	}
	pcm := decodePartyPCMPayload(decoded.Payload)
	if len(pcm) != 1 || pcm[0] != 123 {
		t.Fatalf("fallback PCM = %v, want [123]", pcm)
	}
	hub.mu.Lock()
	currentCodec := device.codec
	hub.mu.Unlock()
	if currentCodec != codecPCM {
		t.Fatalf("device codec = %s, want pcm", currentCodec)
	}
}

func TestPartyPCMOnlyModeCoercesOpusDevice(t *testing.T) {
	clock := &fakePartyClock{}
	hub := newTestPartyHub(clock, nil)
	defer hub.Shutdown()
	device := newPartyDevice("pcm-only", "mono", "test", "test", false, newFakePartyPeer())
	device.codec = codecOpus
	if _, err := hub.addDevice(device); err != nil {
		t.Fatal(err)
	}
	if device.codec != codecPCM {
		t.Fatalf("device codec = %s, want pcm when Opus is disabled", device.codec)
	}
}

func TestPartyFanoutUsesOneEpochSequenceAndTimestamp(t *testing.T) {
	clock := &fakePartyClock{now: 1000}
	hub := newTestPartyHub(clock, nil)
	defer hub.Shutdown()

	peers := make(map[string]*fakePartyPeer)
	for _, channel := range []string{"mono", "left", "right"} {
		peer := newFakePartyPeer()
		device := newPartyDevice(channel, channel, "test", "test", false, peer)
		if _, err := hub.addDevice(device); err != nil {
			t.Fatal(err)
		}
		peers[channel] = peer
	}
	clock.set(2020)
	input := listenerPCM([]int16{100, -100, 300}, []int16{300, -300, 500})
	hub.publishPCMAt(0, input, 2010)

	wantPCM := map[string]string{
		"mono":  "[200 -200 400]",
		"left":  "[100 -100 300]",
		"right": "[300 -300 500]",
	}
	for channel, peer := range peers {
		frame := waitPartyMessage(t, peer, true).data
		decoded, err := decodePartyAudioFrame(frame)
		if err != nil {
			t.Fatal(err)
		}
		if decoded.Epoch != 1 || decoded.Seq != 1 || decoded.PTSMS != 2010 {
			t.Fatalf("%s header = %+v", channel, decoded)
		}
		if partyChannelFromCode(decoded.Channel) != channel ||
			partyCodecFromCode(decoded.Codec) != codecPCM {
			t.Fatalf("wire channel/codec = %s/%s, want %s/pcm",
				partyChannelFromCode(decoded.Channel),
				partyCodecFromCode(decoded.Codec),
				channel,
			)
		}
		pcm := decodePartyPCMPayload(decoded.Payload)
		if fmt.Sprint(pcm) != wantPCM[channel] {
			t.Fatalf("%s PCM = %v, want %s", channel, pcm, wantPCM[channel])
		}
	}
}

func TestPartySlowDeviceDoesNotBlockOtherDevice(t *testing.T) {
	clock := &fakePartyClock{now: 100}
	hub := newTestPartyHub(clock, nil)
	defer hub.Shutdown()

	slow := newPartyDevice("slow", "mono", "test", "test", false, newFakePartyPeer())
	for i := 0; i < partyAudioQueue+10; i++ {
		slow.enqueueAudio([]byte{byte(i)})
	}
	if slow.droppedFrames.Load() == 0 {
		t.Fatal("saturated device did not record dropped frames")
	}

	fastPeer := newFakePartyPeer()
	fast := newPartyDevice("fast", "left", "test", "test", false, fastPeer)
	fast.startWriter()
	hub.mu.Lock()
	hub.devices[slow.id] = slow
	hub.devices[fast.id] = fast
	hub.mu.Unlock()

	done := make(chan struct{})
	go func() {
		hub.publishPCMAt(0, listenerPCM([]int16{7}, []int16{9}), 120)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("publishing blocked on a saturated device")
	}
	frame := waitPartyMessage(t, fastPeer, true).data
	decoded, err := decodePartyAudioFrame(frame)
	if err != nil {
		t.Fatal(err)
	}
	pcm := decodePartyPCMPayload(decoded.Payload)
	if len(pcm) != 1 || pcm[0] != 7 {
		t.Fatalf("fast device PCM = %v, want [7]", pcm)
	}
}

func TestPartyDuplicateIDReplacesOnlyOldSession(t *testing.T) {
	clock := &fakePartyClock{now: 100}
	var captures []*fakePartyCapture
	hub := newTestPartyHub(clock, &captures)
	defer hub.Shutdown()

	oldPeer := newFakePartyPeer()
	oldDevice := newPartyDevice("same-device", "mono", "test", "test", false, oldPeer)
	if _, err := hub.addDevice(oldDevice); err != nil {
		t.Fatal(err)
	}
	newPeer := newFakePartyPeer()
	newDevice := newPartyDevice("same-device", "right", "test", "test", false, newPeer)
	if _, err := hub.addDevice(newDevice); err != nil {
		t.Fatal(err)
	}

	if !oldPeer.closed.Load() {
		t.Fatal("old duplicate session was not closed")
	}
	hub.mu.Lock()
	count := len(hub.devices)
	current := hub.devices["same-device"]
	hub.mu.Unlock()
	if count != 1 || current != newDevice {
		t.Fatalf("registry count=%d current=%p, want one new device", count, current)
	}

	// Late cleanup from the replaced reader must never remove the new session.
	hub.removeDevice(oldDevice)
	hub.mu.Lock()
	current = hub.devices["same-device"]
	hub.mu.Unlock()
	if current != newDevice {
		t.Fatal("stale reader cleanup removed the replacement session")
	}
	if len(captures) != 1 || captures[0].stopped.Load() != 0 {
		t.Fatal("replacement restarted or stopped the shared capture")
	}
}

func TestPartyDeviceLimitAndCaptureLifecycle(t *testing.T) {
	clock := &fakePartyClock{}
	var captures []*fakePartyCapture
	hub := newTestPartyHub(clock, &captures)
	defer hub.Shutdown()

	devices := make([]*partyDevice, 0, partyMaxDevices+1)
	for i := 0; i < partyMaxDevices; i++ {
		device := newPartyDevice(
			fmt.Sprintf("device-%d", i),
			"mono",
			"test",
			"test",
			false,
			newFakePartyPeer(),
		)
		if _, err := hub.addDevice(device); err != nil {
			t.Fatalf("device %d: %v", i, err)
		}
		devices = append(devices, device)
	}
	extra := newPartyDevice("device-extra", "mono", "test", "test", false, newFakePartyPeer())
	if _, err := hub.addDevice(extra); err == nil {
		t.Fatal("party accepted more than the configured maximum devices")
	}
	if len(captures) != 1 || captures[0].started.Load() != 1 {
		t.Fatal("capture was not started exactly once for the group")
	}

	for i := 0; i < len(devices)-1; i++ {
		hub.removeDevice(devices[i])
	}
	if captures[0].stopped.Load() != 0 {
		t.Fatal("capture stopped while a device was still connected")
	}
	hub.removeDevice(devices[len(devices)-1])
	if captures[0].stopped.Load() != 1 {
		t.Fatal("capture did not stop after the final device disconnected")
	}
	if status := hub.status(); status["deviceCount"] != 0 {
		t.Fatalf("status deviceCount = %v", status["deviceCount"])
	}
}

func TestPartyLeaveBroadcastsUpdatedDeviceList(t *testing.T) {
	clock := &fakePartyClock{}
	hub := newTestPartyHub(clock, nil)
	defer hub.Shutdown()

	first := newPartyDevice("first", "left", "test", "test", false, newFakePartyPeer())
	secondPeer := newFakePartyPeer()
	second := newPartyDevice("second", "right", "test", "test", false, secondPeer)
	if _, err := hub.addDevice(first); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.addDevice(second); err != nil {
		t.Fatal(err)
	}
	hub.removeDevice(first)
	state := waitPartyStateDevices(t, secondPeer, 1)
	devices := state["devices"].([]any)
	remaining := devices[0].(map[string]any)
	if remaining["id"] != "second" || remaining["channel"] != "right" {
		t.Fatalf("remaining device = %#v", remaining)
	}
}

func TestPartyTimelineFreezesOnPauseAndBumpsEpochOnPlay(t *testing.T) {
	clock := &fakePartyClock{now: 1000}
	hub := newTestPartyHub(clock, nil)
	defer hub.Shutdown()

	state := hub.stateLocked(clock.nowMS())
	if !state.Playing || state.PositionMS != 700 || state.AnchorServerMS != 1000 {
		t.Fatalf("initial state = %+v", state)
	}
	clock.set(1250)
	state = hub.stateLocked(clock.nowMS())
	if state.PositionMS != 950 {
		t.Fatalf("moving playhead = %v, want 950", state.PositionMS)
	}

	hub.setPlaying(false)
	clock.set(1800)
	paused := hub.stateLocked(clock.nowMS())
	if paused.Playing || paused.PositionMS != 950 || paused.Epoch != 1 {
		t.Fatalf("paused state = %+v", paused)
	}
	hub.setPlaying(true)
	resumed := hub.stateLocked(clock.nowMS())
	if !resumed.Playing || resumed.PositionMS != 1500 || resumed.Epoch != 2 {
		t.Fatalf("resumed state = %+v", resumed)
	}
}

func readPartyJSON(t *testing.T, conn *websocket.Conn) map[string]any {
	t.Helper()
	for {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		messageType, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		if messageType != websocket.TextMessage {
			continue
		}
		var message map[string]any
		if json.Unmarshal(data, &message) == nil {
			return message
		}
	}
}

func dialTestParty(
	t *testing.T,
	serverURL, token, deviceID, channel, codec string,
) *websocket.Conn {
	t.Helper()
	url := "ws" + strings.TrimPrefix(serverURL, "http") +
		"/party?token=" + token + "&deviceId=" + deviceID +
		"&channel=" + channel + "&codec=" + codec
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestPartyWebSocketStateClockAndBinaryFanout(t *testing.T) {
	clock := &fakePartyClock{now: 1000}
	hub := newTestPartyHub(clock, nil)
	hub.clock = clock
	server := httptest.NewServer(http.HandlerFunc(hub.handleWebSocket))
	defer server.Close()
	defer hub.Shutdown()

	first := dialTestParty(t, server.URL, "token", "phone-a", "left", "pcm")
	defer first.Close()
	state := readPartyJSON(t, first)
	if state["type"] != "party-state" || state["epoch"].(float64) != 1 {
		t.Fatalf("first state = %#v", state)
	}

	second := dialTestParty(t, server.URL, "token", "phone-b", "right", "pcm")
	defer second.Close()
	_ = readPartyJSON(t, first)
	state = readPartyJSON(t, second)
	if state["deviceCount"] == nil {
		// party-state reports the explicit devices array instead of a count.
		devices, _ := state["devices"].([]any)
		if len(devices) != 2 {
			t.Fatalf("second state devices = %#v", state["devices"])
		}
	}

	clock.set(2000)
	first.WriteMessage(websocket.TextMessage, []byte(`{"type":"clock-ping","t0":123.5}`))
	pong := readPartyJSON(t, first)
	if pong["type"] != "clock-pong" {
		t.Fatalf("reply type = %v", pong["type"])
	}
	if pong["t0"].(float64) != 123.5 || pong["t1"].(float64) != 2000 {
		t.Fatalf("clock pong = %#v", pong)
	}

	hub.publishPCMAt(0, listenerPCM([]int16{11}, []int16{22}), 1990)
	for name, conn := range map[string]*websocket.Conn{"left": first, "right": second} {
		var frame []byte
		for frame == nil {
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			messageType, data, err := conn.ReadMessage()
			if err != nil {
				t.Fatal(err)
			}
			if messageType == websocket.BinaryMessage {
				frame = data
			}
		}
		decoded, err := decodePartyAudioFrame(frame)
		if err != nil {
			t.Fatal(err)
		}
		pcm := decodePartyPCMPayload(decoded.Payload)
		want := int16(11)
		if name == "right" {
			want = 22
		}
		if decoded.PTSMS != 1990 ||
			partyChannelFromCode(decoded.Channel) != name ||
			partyCodecFromCode(decoded.Codec) != codecPCM ||
			len(pcm) != 1 || pcm[0] != want {
			t.Fatalf("%s frame = %+v payload=%v", name, decoded, pcm)
		}
	}
}

func TestPartyWebSocketCodecFallsBackToPCMOnRequest(t *testing.T) {
	clock := &fakePartyClock{now: 1000}
	hub := newOpusTestPartyHub(clock)
	server := httptest.NewServer(http.HandlerFunc(hub.handleWebSocket))
	defer server.Close()
	defer hub.Shutdown()

	conn := dialTestParty(t, server.URL, "token", "phone-opus", "left", "opus")
	defer conn.Close()
	state := readPartyJSON(t, conn)
	devices, _ := state["devices"].([]any)
	if len(devices) != 1 {
		t.Fatalf("initial devices = %#v", state["devices"])
	}
	initial := devices[0].(map[string]any)
	if initial["codec"] != "opus" {
		t.Fatalf("initial codec = %v, want opus", initial["codec"])
	}

	if err := conn.WriteMessage(
		websocket.TextMessage,
		[]byte(`{"type":"party-codec","codec":"pcm"}`),
	); err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	for i := 0; i < 4; i++ {
		message := readPartyJSON(t, conn)
		if message["type"] == "party-codec-result" {
			result = message
			break
		}
	}
	if result == nil || result["codec"] != "pcm" {
		t.Fatalf("codec fallback result = %#v", result)
	}
	hub.mu.Lock()
	device := hub.devices["phone-opus"]
	codec := ""
	if device != nil {
		codec = device.codec
	}
	hub.mu.Unlock()
	if codec != codecPCM {
		t.Fatalf("device codec = %q, want pcm", codec)
	}
}

func TestPartyPageAndAssetsAreServed(t *testing.T) {
	bridge := NewBridge("token", "", false, "", "", nil)
	defer bridge.Shutdown()
	mux := newMux(bridge, 8443, "", nil)

	page := httptest.NewRecorder()
	mux.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/party", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("GET /party status = %d", page.Code)
	}
	if !strings.Contains(page.Body.String(), "Party Mode") ||
		!strings.Contains(page.Body.String(), "/static/party.js") {
		t.Fatal("party page did not include its UI and script")
	}

	asset := httptest.NewRecorder()
	mux.ServeHTTP(asset, httptest.NewRequest(http.MethodGet, "/static/party-worklet.js", nil))
	if asset.Code != http.StatusOK ||
		!strings.Contains(asset.Body.String(), "registerProcessor('party-playback'") {
		t.Fatalf("party worklet asset status=%d", asset.Code)
	}
}
