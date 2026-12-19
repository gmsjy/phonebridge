package wasapi

import (
	"fmt"
	"syscall"
	"time"
	"unsafe"
)

// Format is a sample format.
type Format int

// Sample formats; S24 is packed, S24In32 holds 24 bits in 32.
const (
	FormatUnknown Format = iota
	S16
	S24
	S24In32
	S32
	F32
)

// String returns the format name.
func (f Format) String() string {
	switch f {
	case S16:
		return "s16"
	case S24:
		return "s24"
	case S24In32:
		return "s24in32"
	case S32:
		return "s32"
	case F32:
		return "f32"
	}

	return "unknown"
}

// Bytes is the size of one sample.
func (f Format) Bytes() int {
	switch f {
	case S16:
		return 2
	case S24:
		return 3
	case S24In32, S32, F32:
		return 4
	}

	return 0
}

func (f Format) validBits() int {
	switch f {
	case S24, S24In32:
		return 24
	}

	return 8 * f.Bytes()
}

// Config is a stream format and buffering request.
type Config struct {
	// Rate is the sample rate in Hz.
	Rate int
	// Channels is the number of interleaved channels.
	Channels int
	// Format is the sample format.
	Format Format
	// Buffer is the buffer duration, the period in exclusive and low-latency mode.
	Buffer time.Duration
	// Exclusive opens the device in exclusive mode.
	Exclusive bool
	// LowLatency uses the smallest engine period; it needs the mix format.
	LowLatency bool
}

// FrameSize is the size of one frame in bytes.
func (c Config) FrameSize() int {
	return c.Channels * c.Format.Bytes()
}

const (
	waveFormatPCM           = 1
	waveFormatIEEEFloat     = 3
	waveFormatTagExtensible = 0xFFFE
)

var (
	subtypePCM   = guid("00000001-0000-0010-8000-00AA00389B71")
	subtypeFloat = guid("00000003-0000-0010-8000-00AA00389B71")
)

type waveFormatExtensible struct {
	formatTag      uint16
	channels       uint16
	samplesPerSec  uint32
	avgBytesPerSec uint32
	blockAlign     uint16
	bitsPerSample  uint16
	size           uint16
	validBits      uint16
	channelMask    uint32
	subFormat      syscall.GUID
}

func channelMask(ch int) uint32 {
	switch ch {
	case 1:
		return 0x4
	case 2:
		return 0x3
	case 3:
		return 0x7
	case 4:
		return 0x33
	case 5:
		return 0x37
	case 6:
		return 0x3F
	case 7:
		return 0x13F
	case 8:
		return 0x63F
	}

	return 0
}

func (c Config) waveFormat() (*waveFormatExtensible, error) {
	if c.Rate <= 0 || c.Channels <= 0 || c.Channels > 0xFFFF || c.Format.Bytes() == 0 {
		return nil, fmt.Errorf("wasapi: invalid config %+v", c)
	}

	w := &waveFormatExtensible{
		formatTag:     waveFormatTagExtensible,
		channels:      uint16(c.Channels),
		samplesPerSec: uint32(c.Rate),
		blockAlign:    uint16(c.FrameSize()),
		bitsPerSample: uint16(8 * c.Format.Bytes()),
		size:          22,
		validBits:     uint16(c.Format.validBits()),
		channelMask:   channelMask(c.Channels),
		subFormat:     subtypePCM,
	}

	w.avgBytesPerSec = uint32(c.Rate * c.FrameSize())

	if c.Format == F32 {
		w.subFormat = subtypeFloat
	}

	return w, nil
}

func parseWaveFormat(p unsafe.Pointer) Config {
	w := (*waveFormatExtensible)(p)
	c := Config{Rate: int(w.samplesPerSec), Channels: int(w.channels)}

	float := w.formatTag == waveFormatIEEEFloat
	valid := int(w.bitsPerSample)

	if w.formatTag == waveFormatTagExtensible && w.size >= 22 {
		float = w.subFormat == subtypeFloat

		if w.validBits != 0 {
			valid = int(w.validBits)
		}
	}

	switch {
	case float && w.bitsPerSample == 32:
		c.Format = F32
	case float:
	case w.bitsPerSample == 16:
		c.Format = S16
	case w.bitsPerSample == 24:
		c.Format = S24
	case w.bitsPerSample == 32 && valid == 24:
		c.Format = S24In32
	case w.bitsPerSample == 32:
		c.Format = S32
	}

	return c
}
