package main

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/opus"
)

func testTonePCM(channels int, frequency float64) []byte {
	pcm := make([]byte, frameFrames*channels*2)
	for frame := 0; frame < frameFrames; frame++ {
		sample := int16(12000 * math.Sin(2*math.Pi*frequency*float64(frame)/sampleRate))
		for channel := 0; channel < channels; channel++ {
			offset := (frame*channels + channel) * 2
			binary.LittleEndian.PutUint16(pcm[offset:], uint16(sample))
		}
	}
	return pcm
}

func pcmEnergy(pcm []byte) int64 {
	var total int64
	for offset := 0; offset+1 < len(pcm); offset += 2 {
		sample := int64(int16(binary.LittleEndian.Uint16(pcm[offset:])))
		total += sample * sample
	}
	return total
}

func TestCodecSessionNegotiatesWithPCMFallback(t *testing.T) {
	session := newCodecSession()
	speaker, mic := session.negotiate(codecOpus, codecOpus, true)
	if speaker != codecOpus || mic != codecOpus {
		t.Fatalf("negotiate(auto) = %q/%q, want opus/opus", speaker, mic)
	}

	speaker, mic = session.negotiate(codecOpus, codecOpus, false)
	if speaker != codecPCM || mic != codecPCM {
		t.Fatalf("negotiate(pcm-only) = %q/%q, want pcm/pcm", speaker, mic)
	}

	speaker, mic = session.negotiate("invalid", "", true)
	if speaker != codecPCM || mic != codecPCM {
		t.Fatalf("negotiate(invalid) = %q/%q, want pcm/pcm", speaker, mic)
	}
}

func TestCodecSessionPreservesUnchangedDirection(t *testing.T) {
	session := newCodecSession()
	session.negotiate(codecOpus, codecOpus, true)
	speakerEncoder := session.speakerEncoder
	micDecoder := session.micDecoder
	if speakerEncoder == nil || micDecoder == nil {
		t.Fatal("Opus codecs were not initialized")
	}

	speaker, mic := session.negotiate(codecOpus, codecPCM, true)
	if speaker != codecOpus || mic != codecPCM {
		t.Fatalf("negotiate(opus/pcm) = %q/%q", speaker, mic)
	}
	if session.speakerEncoder != speakerEncoder {
		t.Fatal("speaker encoder was reset when only microphone direction changed")
	}

	speaker, mic = session.negotiate(codecPCM, codecOpus, true)
	if speaker != codecPCM || mic != codecOpus {
		t.Fatalf("negotiate(pcm/opus) = %q/%q", speaker, mic)
	}
	if session.micDecoder == micDecoder {
		t.Fatal("microphone decoder was not reset after returning to Opus")
	}
}

func TestOpusSpeakerRoundTrip(t *testing.T) {
	session := newCodecSession()
	session.negotiate(codecOpus, codecOpus, true)

	pcm := testTonePCM(speakerChannels, 440)
	message, usedOpus, err := session.encodeSpeaker(queuedSpeakerFrame{pcm: pcm, seq: 17})
	if err != nil {
		t.Fatal(err)
	}
	if !usedOpus {
		t.Fatal("speaker frame was not encoded with Opus")
	}
	if message[0] != audioMessageOpusToPhone {
		t.Fatalf("message kind = 0x%02x, want 0x03", message[0])
	}

	seq, packet, err := parseOpusAudioMessage(message, audioMessageOpusToPhone)
	if err != nil {
		t.Fatal(err)
	}
	if seq != 17 {
		t.Fatalf("sequence = %d, want 17", seq)
	}
	if len(packet) >= speakerFrameBytes/4 {
		t.Fatalf("Opus packet is unexpectedly large: %d bytes", len(packet))
	}

	decoder, err := opus.NewDecoderWithOutput(sampleRate, speakerChannels)
	if err != nil {
		t.Fatal(err)
	}
	decodedSamples := make([]int16, frameFrames*speakerChannels)
	n, err := decoder.DecodeToInt16(packet, decodedSamples)
	if err != nil {
		t.Fatal(err)
	}
	if n != frameFrames {
		t.Fatalf("decoded samples = %d, want %d", n, frameFrames)
	}
	if pcmEnergy(int16ToLittleEndian(decodedSamples)) == 0 {
		t.Fatal("decoded Opus audio is silent")
	}
}

func TestOpusMicRoundTrip(t *testing.T) {
	encoder, err := newOpusEncoder(micChannels, opusMicBitrate, opus.ApplicationVoIP)
	if err != nil {
		t.Fatal(err)
	}
	packet := make([]byte, opusEncodeBufferBytes)
	n, err := encoder.Encode(testTonePCM(micChannels, 220), packet)
	if err != nil {
		t.Fatal(err)
	}

	session := newCodecSession()
	session.negotiate(codecPCM, codecOpus, true)
	message := buildOpusAudioMessage(audioMessageOpusToServer, 1, packet[:n])
	frames, stats, err := session.decodeMicOpus(message)
	if err != nil {
		t.Fatal(err)
	}
	if stats.gaps != 0 || stats.plcFrames != 0 {
		t.Fatalf("unexpected decode stats: %+v", stats)
	}
	if len(frames) != 1 || len(frames[0]) != micFrameBytes {
		t.Fatalf("decoded frames = %d, first length = %d", len(frames), len(frames[0]))
	}
	if pcmEnergy(frames[0]) == 0 {
		t.Fatal("decoded Opus microphone audio is silent")
	}
}

func TestOpusMicSequenceGapUsesBoundedPLC(t *testing.T) {
	encoder, err := newOpusEncoder(micChannels, opusMicBitrate, opus.ApplicationVoIP)
	if err != nil {
		t.Fatal(err)
	}
	packets := make([][]byte, 3)
	for i := range packets {
		packet := make([]byte, opusEncodeBufferBytes)
		n, encodeErr := encoder.Encode(testTonePCM(micChannels, 220), packet)
		if encodeErr != nil {
			t.Fatal(encodeErr)
		}
		packets[i] = packet[:n]
	}

	session := newCodecSession()
	session.negotiate(codecPCM, codecOpus, true)
	first := buildOpusAudioMessage(audioMessageOpusToServer, 1, packets[0])
	if _, _, err := session.decodeMicOpus(first); err != nil {
		t.Fatal(err)
	}

	third := buildOpusAudioMessage(audioMessageOpusToServer, 3, packets[2])
	frames, stats, err := session.decodeMicOpus(third)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 2 || stats.gaps != 1 || stats.plcFrames+stats.fecFrames != 1 {
		t.Fatalf("frames=%d stats=%+v, want one concealed/FEC frame plus current packet", len(frames), stats)
	}

	frames, stats, err = session.decodeMicOpus(third)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 0 || stats.duplicates != 1 {
		t.Fatalf("duplicate frame was not ignored: frames=%d stats=%+v", len(frames), stats)
	}
}

func TestOpusGapUsesFECForLastSlotWithoutDoubleConceal(t *testing.T) {
	encoder, err := newOpusEncoder(micChannels, opusMicBitrate, opus.ApplicationVoIP)
	if err != nil {
		t.Fatal(err)
	}
	packets := make([][]byte, 4)
	for i := range packets {
		buf := make([]byte, opusEncodeBufferBytes)
		n, encodeErr := encoder.Encode(testTonePCM(micChannels, 440+float64(i)*40), buf)
		if encodeErr != nil {
			t.Fatal(encodeErr)
		}
		packets[i] = buf[:n]
	}

	session := newCodecSession()
	session.negotiate(codecPCM, codecOpus, true)
	if _, _, err := session.decodeMicOpusPacket(1, packets[0]); err != nil {
		t.Fatal(err)
	}
	// Lose packets 2 and 3; 4 arrives. One early gap uses PLC, last gap uses DecodeFEC.
	frames, stats, err := session.decodeMicOpusPacket(4, packets[3])
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 3 || stats.gaps != 1 || stats.plcFrames != 1 || stats.fecFrames != 1 {
		t.Fatalf("multi-gap frames=%d stats=%+v, want 1 PLC + 1 FEC-path + 1 current", len(frames), stats)
	}
	for i, frame := range frames {
		if len(frame) != micFrameBytes {
			t.Fatalf("frame %d length = %d, want %d", i, len(frame), micFrameBytes)
		}
	}
	// Decoder must still decode the next normal packet cleanly afterwards.
	frames, _, err = session.decodeMicOpusPacket(5, packets[0])
	if err != nil || len(frames) != 1 {
		t.Fatalf("post-FEC decode failed: frames=%d err=%v", len(frames), err)
	}
}

func TestOpusObservedSilenceDoesNotCreatePLC(t *testing.T) {
	encoder, err := newOpusEncoder(micChannels, opusMicBitrate, opus.ApplicationVoIP)
	if err != nil {
		t.Fatal(err)
	}
	packet := make([]byte, opusEncodeBufferBytes)
	n, err := encoder.Encode(testTonePCM(micChannels, 220), packet)
	if err != nil {
		t.Fatal(err)
	}

	session := newCodecSession()
	session.mic = codecOpus
	decoder, err := opus.NewDecoderWithOutput(sampleRate, micChannels)
	if err != nil {
		t.Fatal(err)
	}
	session.micDecoder = &decoder
	if _, _, err := session.decodeMicOpusPacket(1, packet[:n]); err != nil {
		t.Fatal(err)
	}

	// DTX 的空 RTP 包只推进时间线，后续有效包不应触发丢包隐藏。
	session.observeMicSequence(5)
	frames, stats, err := session.decodeMicOpusPacket(6, packet[:n])
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 || stats.gaps != 0 || stats.plcFrames != 0 {
		t.Fatalf("frames=%d stats=%+v, want one packet and no PLC", len(frames), stats)
	}
}

func TestOpusSpeakerEncodeFailureFallsBackToPCM(t *testing.T) {
	session := newCodecSession()
	session.negotiate(codecOpus, codecOpus, true)

	shortPCM := make([]byte, 16)
	message, usedOpus, err := session.encodeSpeaker(queuedSpeakerFrame{pcm: shortPCM, seq: 1})
	if err == nil {
		t.Fatal("expected an encoding error for malformed PCM")
	}
	if usedOpus {
		t.Fatal("malformed frame was reported as Opus")
	}
	if len(message) != len(shortPCM)+1 || message[0] != audioMessagePCMToPhone {
		t.Fatalf("fallback message is not legacy PCM: kind=0x%02x len=%d", message[0], len(message))
	}
	if speaker, _ := session.codecs(); speaker != codecPCM {
		t.Fatalf("speaker codec = %q, want PCM after encode failure", speaker)
	}
}

func TestBridgeConfigAdvertisesCodecsByMode(t *testing.T) {
	autoBridge := NewBridgeWithCodec("token", "", false, "", "", nil, codecModeAuto)
	config := autoBridge.configMessage()
	if config["protocolVersion"] != 2 {
		t.Fatalf("protocolVersion = %v, want 2", config["protocolVersion"])
	}
	if codecs, ok := config["codecs"].([]string); !ok || len(codecs) != 2 || codecs[1] != codecOpus {
		t.Fatalf("auto codecs = %#v, want [pcm opus]", config["codecs"])
	}

	pcmBridge := NewBridgeWithCodec("token", "", false, "", "", nil, codecModePCM)
	config = pcmBridge.configMessage()
	if codecs, ok := config["codecs"].([]string); !ok || len(codecs) != 1 || codecs[0] != codecPCM {
		t.Fatalf("pcm codecs = %#v, want [pcm]", config["codecs"])
	}
	if _, exists := config["opus"]; exists {
		t.Fatal("PCM-only config must not advertise Opus parameters")
	}
}

func TestBridgeHandleTextMessageNegotiatesCodec(t *testing.T) {
	upgrader := websocket.Upgrader{}
	serverReady := make(chan *websocket.Conn, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		serverReady <- conn
	}))
	defer server.Close()

	clientConn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clientConn.Close()
	serverConn := <-serverReady
	defer serverConn.Close()

	serverClient := &wsClient{conn: serverConn, audio: newCodecSession()}
	bridge := NewBridgeWithCodec("token", "", false, "", "", nil, codecModeAuto)
	bridge.handleTextMessage(serverClient, []byte(`{"type":"negotiate","speaker":"opus","mic":"opus"}`))

	_ = clientConn.SetReadDeadline(time.Now().Add(time.Second))
	_, data, err := clientConn.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Type    string `json:"type"`
		Speaker string `json:"speaker"`
		Mic     string `json:"mic"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Type != "negotiated" || reply.Speaker != codecOpus || reply.Mic != codecOpus {
		t.Fatalf("negotiation reply = %+v", reply)
	}
}

func TestBridgePCMOnlyRejectsOpusMicFrame(t *testing.T) {
	bridge := NewBridgeWithCodec("token", "", false, "", "", nil, codecModePCM)
	client := &wsClient{audio: newCodecSession()}
	bridge.handleOpusMicFrame(client, []byte{audioMessageOpusToServer, 0, 0, 0, 1, 0x78})
	if got := bridge.opusRecvFrames.Load(); got != 0 {
		t.Fatalf("PCM-only bridge accepted %d Opus frames", got)
	}
	if got := bridge.opusErrors.Load(); got != 1 {
		t.Fatalf("PCM-only rejection errors = %d, want 1", got)
	}
}

func BenchmarkOpusSpeakerEncode(b *testing.B) {
	session := newCodecSession()
	session.negotiate(codecOpus, codecOpus, true)
	frame := queuedSpeakerFrame{pcm: testTonePCM(speakerChannels, 440), seq: 1}
	b.SetBytes(int64(len(frame.pcm)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		frame.seq = uint32(i + 1)
		if _, _, err := session.encodeSpeaker(frame); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkOpusMicDecode(b *testing.B) {
	encoder, err := newOpusEncoder(micChannels, opusMicBitrate, opus.ApplicationVoIP)
	if err != nil {
		b.Fatal(err)
	}
	packet := make([]byte, opusEncodeBufferBytes)
	n, err := encoder.Encode(testTonePCM(micChannels, 220), packet)
	if err != nil {
		b.Fatal(err)
	}
	message := buildOpusAudioMessage(audioMessageOpusToServer, 1, packet[:n])
	session := newCodecSession()
	session.negotiate(codecPCM, codecOpus, true)
	b.SetBytes(micFrameBytes)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		binary.BigEndian.PutUint32(message[1:opusHeaderBytes], uint32(i+1))
		if _, _, err := session.decodeMicOpus(message); err != nil {
			b.Fatal(err)
		}
	}
}
