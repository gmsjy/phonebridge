package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/pion/opus"
)

const (
	audioMessagePCMToPhone   byte = 0x01
	audioMessagePCMToServer  byte = 0x02
	audioMessageOpusToPhone  byte = 0x03
	audioMessageOpusToServer byte = 0x04

	codecPCM  = "pcm"
	codecOpus = "opus"

	codecModeAuto = "auto"
	codecModePCM  = "pcm"

	opusHeaderBytes       = 5
	opusMaxPacketBytes    = 1275
	opusEncodeBufferBytes = 2048
	opusSpeakerBitrate    = 96000
	opusMicBitrate        = 48000
	opusEncoderComplexity = 5
	maxOpusConcealFrames  = 3
)

var errUnexpectedOpusFrameSize = errors.New("unexpected Opus frame duration")

type queuedSpeakerFrame struct {
	pcm        []byte
	seq        uint32
	capturedAt time.Time
}

type opusDecodeStats struct {
	gaps       int
	plcFrames  int
	fecFrames  int
	duplicates int
}

// codecSession owns the negotiated codecs for one WebSocket connection.
// Encoder and decoder objects are not documented as concurrent-safe, so all
// access is serialized by mu.
type codecSession struct {
	mu sync.Mutex

	speaker string
	mic     string

	speakerEncoder  *opus.Encoder
	speakerLossRate int
	encodeBuf       []byte
	micDecoder      *opus.Decoder
	lastMicSeq      uint32
	haveMicSeq      bool
}

func newCodecSession() *codecSession {
	return &codecSession{speaker: codecPCM, mic: codecPCM}
}

func normalizeCodecMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), codecModePCM) {
		return codecModePCM
	}
	return codecModeAuto
}

func (b *Bridge) opusEnabled() bool {
	return b.codecMode != codecModePCM
}

func (b *Bridge) advertisedCodecs() []string {
	if b.opusEnabled() {
		return []string{codecPCM, codecOpus}
	}
	return []string{codecPCM}
}

func (s *codecSession) negotiate(requestedSpeaker, requestedMic string, allowOpus bool) (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !allowOpus || requestedSpeaker != codecOpus {
		s.speaker = codecPCM
		s.speakerEncoder = nil
	} else if s.speaker != codecOpus || s.speakerEncoder == nil {
		encoder, err := newOpusEncoder(speakerChannels, opusSpeakerBitrate, opus.ApplicationAudio)
		if err == nil && applySpeakerLossRate(encoder, s.speakerLossRate) == nil {
			s.speaker = codecOpus
			s.speakerEncoder = encoder
		} else {
			s.speaker = codecPCM
			s.speakerEncoder = nil
		}
	}

	if !allowOpus || requestedMic != codecOpus {
		s.mic = codecPCM
	} else if s.mic != codecOpus || s.micDecoder == nil {
		decoder, err := opus.NewDecoderWithOutput(sampleRate, micChannels)
		if err == nil {
			s.mic = codecOpus
			s.micDecoder = &decoder
			s.lastMicSeq = 0
			s.haveMicSeq = false
		} else {
			s.mic = codecPCM
		}
	}

	return s.speaker, s.mic
}

func (s *codecSession) codecs() (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.speaker, s.mic
}

func (s *codecSession) observeMicSequence(seq uint32) {
	s.mu.Lock()
	s.lastMicSeq = seq
	s.haveMicSeq = true
	s.mu.Unlock()
}

// newOpusEncoder uses constrained VBR (the library default) so transient music
// peaks get extra bits without unbounded bitrate spikes on the network queue.
func newOpusEncoder(channels, bitrate int, application opus.Application) (*opus.Encoder, error) {
	return opus.NewEncoder(
		opus.WithSampleRate(sampleRate),
		opus.WithChannels(channels),
		opus.WithBitrate(bitrate),
		opus.WithComplexity(opusEncoderComplexity),
		opus.WithApplication(application),
		opus.WithVBR(true),
		opus.WithConstrainedVBR(true),
	)
}

// applySpeakerLossRate sets the CELT expected loss rate (0-100%). Note that
// speaker encoding produces CELT-only packets, which never carry SILK in-band
// FEC; SetLossRate is the CELT-native packet-loss robustness knob.
func applySpeakerLossRate(encoder *opus.Encoder, lossRate int) error {
	if lossRate <= 0 {
		return nil
	}
	return encoder.SetLossRate(lossRate)
}

// encodeSpeaker converts one captured PCM frame into either the legacy PCM
// message or an Opus message. An encoder failure degrades only this and
// subsequent frames to PCM; it never tears down the audio or WebSocket.
func (s *codecSession) encodeSpeaker(frame queuedSpeakerFrame) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.speaker != codecOpus || s.speakerEncoder == nil {
		return buildPCMAudioMessage(audioMessagePCMToPhone, frame.pcm), false, nil
	}
	if len(frame.pcm) != speakerFrameBytes {
		s.speaker = codecPCM
		s.speakerEncoder = nil
		return buildPCMAudioMessage(audioMessagePCMToPhone, frame.pcm), false,
			fmt.Errorf("Opus 编码输入长度异常：%d", len(frame.pcm))
	}

	if s.encodeBuf == nil {
		s.encodeBuf = make([]byte, opusEncodeBufferBytes)
	}
	n, err := s.speakerEncoder.Encode(frame.pcm, s.encodeBuf)
	if err != nil {
		s.speaker = codecPCM
		s.speakerEncoder = nil
		return buildPCMAudioMessage(audioMessagePCMToPhone, frame.pcm), false,
			fmt.Errorf("Opus 编码失败，已降级为 PCM：%w", err)
	}
	if n < 1 || n > opusMaxPacketBytes {
		s.speaker = codecPCM
		s.speakerEncoder = nil
		return buildPCMAudioMessage(audioMessagePCMToPhone, frame.pcm), false,
			fmt.Errorf("Opus 包长度异常：%d", n)
	}
	// buildOpusAudioMessage 会复制 payload，encodeBuf 可以在下一帧复用。
	return buildOpusAudioMessage(audioMessageOpusToPhone, frame.seq, s.encodeBuf[:n]), true, nil
}

// decodeMicOpus decodes one 20 ms Opus packet and fills short sequence gaps
// with bounded packet-loss concealment. Large gaps reset the decoder instead
// of expanding one network stall into many frames of synthetic audio.
func (s *codecSession) decodeMicOpus(message []byte) ([][]byte, opusDecodeStats, error) {
	seq, payload, err := parseOpusAudioMessage(message, audioMessageOpusToServer)
	if err != nil {
		return nil, opusDecodeStats{}, err
	}
	return s.decodeMicOpusPacket(seq, payload)
}

// decodeMicOpusPacket decodes a raw Opus packet together with its transport
// sequence number. WebRTC uses this path so RTP and WSS share the same
// bounded PLC behavior instead of maintaining two different concealment rules.
func (s *codecSession) decodeMicOpusPacket(seq uint32, payload []byte) ([][]byte, opusDecodeStats, error) {
	var stats opusDecodeStats
	if len(payload) > opusMaxPacketBytes {
		return nil, stats, fmt.Errorf("Opus 包过大：%d", len(payload))
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.micDecoder == nil {
		decoder, initErr := opus.NewDecoderWithOutput(sampleRate, micChannels)
		if initErr != nil {
			return nil, stats, fmt.Errorf("初始化 Opus 解码器失败：%w", initErr)
		}
		s.micDecoder = &decoder
		s.haveMicSeq = false
	}

	frames := make([][]byte, 0, maxOpusConcealFrames+1)
	if s.haveMicSeq {
		delta := int32(seq - s.lastMicSeq)
		if delta <= 0 {
			stats.duplicates = 1
			return nil, stats, nil
		}
		if delta > 1 {
			stats.gaps = 1
			missing := int(delta - 1)
			if missing > maxOpusConcealFrames {
				s.resetMicDecoderLocked()
			} else {
				for i := 0; i < missing; i++ {
					// Only the last missing frame can be recovered from the
					// arriving packet's in-band FEC. DecodeFEC internally falls
					// back to PLC concealment when the packet carries no LBRR,
					// so on success we must NOT run PLC again for that slot.
					if i == missing-1 {
						pcm, fecErr := decodeOpusFEC(s.micDecoder, payload)
						if fecErr == nil {
							frames = append(frames, pcm)
							stats.fecFrames++
							continue
						}
					}
					pcm, plcErr := decodeOpusPLC(s.micDecoder)
					if plcErr != nil {
						s.resetMicDecoderLocked()
						break
					}
					frames = append(frames, pcm)
					stats.plcFrames++
				}
			}
		}
	}

	pcm, decodeErr := decodeOpusFrame(s.micDecoder, payload)
	if decodeErr != nil {
		s.resetMicDecoderLocked()
		return frames, stats, fmt.Errorf("Opus 解码失败：%w", decodeErr)
	}
	frames = append(frames, pcm)
	s.lastMicSeq = seq
	s.haveMicSeq = true
	return frames, stats, nil
}

func (s *codecSession) resetMicDecoderLocked() {
	decoder, err := opus.NewDecoderWithOutput(sampleRate, micChannels)
	if err == nil {
		s.micDecoder = &decoder
	}
	s.haveMicSeq = false
}

func decodeOpusFrame(decoder *opus.Decoder, packet []byte) ([]byte, error) {
	samples := make([]int16, frameFrames*micChannels)
	n, err := decoder.DecodeToInt16(packet, samples)
	if err != nil {
		return nil, err
	}
	if n != frameFrames {
		return nil, fmt.Errorf("%w：%d samples, want %d", errUnexpectedOpusFrameSize, n, frameFrames)
	}
	return int16ToLittleEndian(samples), nil
}

// decodeOpusFEC asks the decoder to recover the 20 ms gap immediately preceding
// `packet`. Non-SILK packets without LBRR still produce a 20 ms PLC frame from
// the library, which advances decoder concealment state exactly once.
func decodeOpusFEC(decoder *opus.Decoder, packet []byte) ([]byte, error) {
	samples := make([]int16, frameFrames*micChannels)
	if err := decoder.DecodeFEC(packet, samples); err != nil {
		return nil, err
	}
	return int16ToLittleEndian(samples), nil
}

func decodeOpusPLC(decoder *opus.Decoder) ([]byte, error) {
	samples := make([]int16, frameFrames*micChannels)
	if err := decoder.DecodePLC(samples); err != nil {
		return nil, err
	}
	return int16ToLittleEndian(samples), nil
}

func int16ToLittleEndian(samples []int16) []byte {
	pcm := make([]byte, len(samples)*2)
	for i, sample := range samples {
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(sample))
	}
	return pcm
}

func buildPCMAudioMessage(kind byte, pcm []byte) []byte {
	message := make([]byte, len(pcm)+1)
	message[0] = kind
	copy(message[1:], pcm)
	return message
}

func buildOpusAudioMessage(kind byte, seq uint32, packet []byte) []byte {
	message := make([]byte, opusHeaderBytes+len(packet))
	message[0] = kind
	binary.BigEndian.PutUint32(message[1:opusHeaderBytes], seq)
	copy(message[opusHeaderBytes:], packet)
	return message
}

func parseOpusAudioMessage(message []byte, expectedKind byte) (uint32, []byte, error) {
	if len(message) < opusHeaderBytes+1 {
		return 0, nil, fmt.Errorf("Opus 帧过短：%d", len(message))
	}
	if message[0] != expectedKind {
		return 0, nil, fmt.Errorf("Opus 帧类型不匹配：0x%02x", message[0])
	}
	seq := binary.BigEndian.Uint32(message[1:opusHeaderBytes])
	return seq, message[opusHeaderBytes:], nil
}
