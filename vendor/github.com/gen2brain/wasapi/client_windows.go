package wasapi

import (
	"syscall"
	"unsafe"
)

var (
	iidIAudioClient        = guid("1CB9AD4C-DBFA-4C32-B178-C2F568A703B2")
	iidIAudioClient3       = guid("7ED4EE07-8E67-4CD4-8C1A-2B7A5987AD42")
	iidIAudioRenderClient  = guid("F294ACFC-3146-4483-A7BF-ADDCA7C260E2")
	iidIAudioCaptureClient = guid("C8ADBD64-E71E-48A0-A4DE-185C395CD317")
	iidIAudioClock         = guid("CD63314F-3FBA-4A1B-812C-EF96358728E7")
)

const (
	shareModeShared    = 0
	shareModeExclusive = 1

	streamFlagsLoopback          = 0x00020000
	streamFlagsEventCallback     = 0x00040000
	streamFlagsNoPersist         = 0x00080000
	streamFlagsSrcDefaultQuality = 0x08000000
	streamFlagsAutoConvertPCM    = 0x80000000

	bufferFlagsDataDiscontinuity = 0x1
	bufferFlagsSilent            = 0x2
)

type audioClientVtbl struct {
	iUnknownVtbl
	Initialize        uintptr
	GetBufferSize     uintptr
	GetStreamLatency  uintptr
	GetCurrentPadding uintptr
	IsFormatSupported uintptr
	GetMixFormat      uintptr
	GetDevicePeriod   uintptr
	Start             uintptr
	Stop              uintptr
	Reset             uintptr
	SetEventHandle    uintptr
	GetService        uintptr

	IsOffloadCapable    uintptr
	SetClientProperties uintptr
	GetBufferSizeLimits uintptr

	GetSharedModeEnginePeriod        uintptr
	GetCurrentSharedModeEnginePeriod uintptr
	InitializeSharedAudioStream      uintptr
}

type audioClient struct{ vtbl *audioClientVtbl }

func (c *audioClient) release() { release(unsafe.Pointer(c)) }

func (c *audioClient) initialize(mode, flags uint32, buffer, period int64, w *waveFormatExtensible) error {
	return check(clientInitialize(c, mode, flags, buffer, period, w))
}

func (c *audioClient) bufferSize() (uint32, error) {
	var n uint32

	r, _, _ := syscall.SyscallN(c.vtbl.GetBufferSize, uintptr(unsafe.Pointer(c)), uintptr(unsafe.Pointer(&n)))

	return n, check(r)
}

func (c *audioClient) streamLatency() (int64, error) {
	var t int64

	r, _, _ := syscall.SyscallN(c.vtbl.GetStreamLatency, uintptr(unsafe.Pointer(c)), uintptr(unsafe.Pointer(&t)))

	return t, check(r)
}

func (c *audioClient) currentPadding() (uint32, error) {
	var n uint32

	r, _, _ := syscall.SyscallN(c.vtbl.GetCurrentPadding, uintptr(unsafe.Pointer(c)), uintptr(unsafe.Pointer(&n)))

	return n, check(r)
}

func (c *audioClient) mixFormat() (Config, error) {
	var p unsafe.Pointer

	r, _, _ := syscall.SyscallN(c.vtbl.GetMixFormat, uintptr(unsafe.Pointer(c)), uintptr(unsafe.Pointer(&p)))
	if err := check(r); err != nil {
		return Config{}, err
	}

	defer coTaskMemFree(p)

	return parseWaveFormat(p), nil
}

func (c *audioClient) isExclusiveFormatSupported(w *waveFormatExtensible) (bool, error) {
	r, _, _ := syscall.SyscallN(c.vtbl.IsFormatSupported, uintptr(unsafe.Pointer(c)), shareModeExclusive, uintptr(unsafe.Pointer(w)), 0)

	switch hresult(uint32(r)) {
	case sOK:
		return true, nil
	case sFalse, audclntEUnsupportedFormat:
		return false, nil
	}

	return false, check(r)
}

func (c *audioClient) devicePeriod() (def, minimum int64, err error) {
	r, _, _ := syscall.SyscallN(c.vtbl.GetDevicePeriod, uintptr(unsafe.Pointer(c)), uintptr(unsafe.Pointer(&def)),
		uintptr(unsafe.Pointer(&minimum)))

	return def, minimum, check(r)
}

func (c *audioClient) start() error {
	r, _, _ := syscall.SyscallN(c.vtbl.Start, uintptr(unsafe.Pointer(c)))

	return check(r)
}

func (c *audioClient) stop() error {
	r, _, _ := syscall.SyscallN(c.vtbl.Stop, uintptr(unsafe.Pointer(c)))

	return check(r)
}

func (c *audioClient) reset() error {
	r, _, _ := syscall.SyscallN(c.vtbl.Reset, uintptr(unsafe.Pointer(c)))

	return check(r)
}

func (c *audioClient) setEventHandle(h syscall.Handle) error {
	r, _, _ := syscall.SyscallN(c.vtbl.SetEventHandle, uintptr(unsafe.Pointer(c)), uintptr(h))

	return check(r)
}

func (c *audioClient) service(iid *syscall.GUID) (unsafe.Pointer, error) {
	var p unsafe.Pointer

	r, _, _ := syscall.SyscallN(c.vtbl.GetService, uintptr(unsafe.Pointer(c)), uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&p)))
	if err := check(r); err != nil {
		return nil, err
	}

	return p, nil
}

func (c *audioClient) sharedModeEnginePeriod(w *waveFormatExtensible) (def, fund, minimum, maximum uint32, err error) {
	r, _, _ := syscall.SyscallN(c.vtbl.GetSharedModeEnginePeriod, uintptr(unsafe.Pointer(c)), uintptr(unsafe.Pointer(w)),
		uintptr(unsafe.Pointer(&def)), uintptr(unsafe.Pointer(&fund)), uintptr(unsafe.Pointer(&minimum)), uintptr(unsafe.Pointer(&maximum)))

	return def, fund, minimum, maximum, check(r)
}

func (c *audioClient) initializeSharedAudioStream(flags, period uint32, w *waveFormatExtensible) error {
	r, _, _ := syscall.SyscallN(c.vtbl.InitializeSharedAudioStream, uintptr(unsafe.Pointer(c)), uintptr(flags), uintptr(period),
		uintptr(unsafe.Pointer(w)), 0)

	return check(r)
}

type renderClientVtbl struct {
	iUnknownVtbl
	GetBuffer     uintptr
	ReleaseBuffer uintptr
}

type renderClient struct{ vtbl *renderClientVtbl }

func (c *renderClient) release() { release(unsafe.Pointer(c)) }

func (c *renderClient) buffer(frames uint32) (unsafe.Pointer, error) {
	var p unsafe.Pointer

	r, _, _ := syscall.SyscallN(c.vtbl.GetBuffer, uintptr(unsafe.Pointer(c)), uintptr(frames), uintptr(unsafe.Pointer(&p)))
	if err := check(r); err != nil {
		return nil, err
	}

	return p, nil
}

func (c *renderClient) releaseBuffer(frames, flags uint32) error {
	r, _, _ := syscall.SyscallN(c.vtbl.ReleaseBuffer, uintptr(unsafe.Pointer(c)), uintptr(frames), uintptr(flags))

	return check(r)
}

type captureClientVtbl struct {
	iUnknownVtbl
	GetBuffer         uintptr
	ReleaseBuffer     uintptr
	GetNextPacketSize uintptr
}

type captureClient struct{ vtbl *captureClientVtbl }

func (c *captureClient) release() { release(unsafe.Pointer(c)) }

func (c *captureClient) buffer() (data unsafe.Pointer, frames, flags uint32, empty bool, err error) {
	var pos, qpc uint64

	r, _, _ := syscall.SyscallN(c.vtbl.GetBuffer, uintptr(unsafe.Pointer(c)), uintptr(unsafe.Pointer(&data)),
		uintptr(unsafe.Pointer(&frames)), uintptr(unsafe.Pointer(&flags)), uintptr(unsafe.Pointer(&pos)), uintptr(unsafe.Pointer(&qpc)))

	if hresult(uint32(r)) == audclntSBufferEmpty {
		return nil, 0, 0, true, nil
	}

	return data, frames, flags, false, check(r)
}

func (c *captureClient) releaseBuffer(frames uint32) error {
	r, _, _ := syscall.SyscallN(c.vtbl.ReleaseBuffer, uintptr(unsafe.Pointer(c)), uintptr(frames))

	return check(r)
}

type audioClockVtbl struct {
	iUnknownVtbl
	GetFrequency       uintptr
	GetPosition        uintptr
	GetCharacteristics uintptr
}

type audioClock struct{ vtbl *audioClockVtbl }

func (c *audioClock) release() { release(unsafe.Pointer(c)) }

func (c *audioClock) frequency() (uint64, error) {
	var f uint64

	r, _, _ := syscall.SyscallN(c.vtbl.GetFrequency, uintptr(unsafe.Pointer(c)), uintptr(unsafe.Pointer(&f)))

	return f, check(r)
}

func (c *audioClock) position() (uint64, error) {
	var p, qpc uint64

	r, _, _ := syscall.SyscallN(c.vtbl.GetPosition, uintptr(unsafe.Pointer(c)), uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&qpc)))

	return p, check(r)
}
