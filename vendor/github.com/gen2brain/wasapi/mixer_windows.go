package wasapi

import (
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"
)

var (
	iidIAudioEndpointVolume   = guid("5CDF2C82-841E-4546-9722-0CF74078229A")
	iidIAudioMeterInformation = guid("C02216F6-8C67-4B5B-9D00-D008E73E0064")
	iidIAudioSessionManager2  = guid("77AA99A0-1BD6-484F-8BC7-2C654C9A9B6F")
	iidIAudioSessionControl2  = guid("BFB7FF88-7239-4FC9-8FA2-07C950BE9C6D")
	iidISimpleAudioVolume     = guid("87CE5498-68D6-44E5-9215-6DA47EF883D8")

	shlwapi = systemDLL{name: "shlwapi.dll"}

	procSHLoadIndirectString = shlwapi.proc("SHLoadIndirectString")

	procOpenProcess                = kernel32.NewProc("OpenProcess")
	procQueryFullProcessImageNameW = kernel32.NewProc("QueryFullProcessImageNameW")
)

const processQueryLimitedInformation = 0x1000

type endpointVolumeVtbl struct {
	iUnknownVtbl
	RegisterControlChangeNotify   uintptr
	UnregisterControlChangeNotify uintptr
	GetChannelCount               uintptr
	SetMasterVolumeLevel          uintptr
	SetMasterVolumeLevelScalar    uintptr
	GetMasterVolumeLevel          uintptr
	GetMasterVolumeLevelScalar    uintptr
	SetChannelVolumeLevel         uintptr
	SetChannelVolumeLevelScalar   uintptr
	GetChannelVolumeLevel         uintptr
	GetChannelVolumeLevelScalar   uintptr
	SetMute                       uintptr
	GetMute                       uintptr
	GetVolumeStepInfo             uintptr
	VolumeStepUp                  uintptr
	VolumeStepDown                uintptr
	QueryHardwareSupport          uintptr
	GetVolumeRange                uintptr
}

type endpointVolume struct{ vtbl *endpointVolumeVtbl }

type meterVtbl struct {
	iUnknownVtbl
	GetPeakValue            uintptr
	GetMeteringChannelCount uintptr
	GetChannelsPeakValues   uintptr
	QueryHardwareSupport    uintptr
}

type meter struct{ vtbl *meterVtbl }

type sessionManagerVtbl struct {
	iUnknownVtbl
	GetAudioSessionControl        uintptr
	GetSimpleAudioVolume          uintptr
	GetSessionEnumerator          uintptr
	RegisterSessionNotification   uintptr
	UnregisterSessionNotification uintptr
	RegisterDuckNotification      uintptr
	UnregisterDuckNotification    uintptr
}

type sessionManager struct{ vtbl *sessionManagerVtbl }

type sessionEnumeratorVtbl struct {
	iUnknownVtbl
	GetCount   uintptr
	GetSession uintptr
}

type sessionEnumerator struct{ vtbl *sessionEnumeratorVtbl }

type sessionControlVtbl struct {
	iUnknownVtbl
	GetState                           uintptr
	GetDisplayName                     uintptr
	SetDisplayName                     uintptr
	GetIconPath                        uintptr
	SetIconPath                        uintptr
	GetGroupingParam                   uintptr
	SetGroupingParam                   uintptr
	RegisterAudioSessionNotification   uintptr
	UnregisterAudioSessionNotification uintptr
	GetSessionIdentifier               uintptr
	GetSessionInstanceIdentifier       uintptr
	GetProcessId                       uintptr
	IsSystemSoundsSession              uintptr
	SetDuckingPreference               uintptr
}

type sessionControl struct{ vtbl *sessionControlVtbl }

type simpleVolumeVtbl struct {
	iUnknownVtbl
	SetMasterVolume uintptr
	GetMasterVolume uintptr
	SetMute         uintptr
	GetMute         uintptr
}

type simpleVolume struct{ vtbl *simpleVolumeVtbl }

func (v *simpleVolume) release() { release(unsafe.Pointer(v)) }

func (v *simpleVolume) volume() (float32, error) {
	var f float32

	r, _, _ := syscall.SyscallN(v.vtbl.GetMasterVolume, uintptr(unsafe.Pointer(v)), uintptr(unsafe.Pointer(&f)))

	return f, check(r)
}

func (v *simpleVolume) setVolume(f float32) error {
	return check(callFloat(v.vtbl.SetMasterVolume, unsafe.Pointer(v), f))
}

func (v *simpleVolume) mute() (bool, error) {
	var b int32

	r, _, _ := syscall.SyscallN(v.vtbl.GetMute, uintptr(unsafe.Pointer(v)), uintptr(unsafe.Pointer(&b)))

	return b != 0, check(r)
}

func (v *simpleVolume) setMute(m bool) error {
	r, _, _ := syscall.SyscallN(v.vtbl.SetMute, uintptr(unsafe.Pointer(v)), boolArg(m), 0)

	return check(r)
}

func boolArg(b bool) uintptr {
	if b {
		return 1
	}

	return 0
}

// Mixer controls the volume of one audio endpoint and lists its sessions.
type Mixer struct {
	mu     sync.Mutex
	vol    *endpointVolume
	meter  *meter
	mgr    *sessionManager
	closed bool

	watch    *eventSink[VolumeEvent]
	watchObj *comObject
}

// OpenMixer opens the controls of a device, the default one of flow when id is empty.
func OpenMixer(id string, flow Flow) (*Mixer, error) {
	m := &Mixer{}

	err := com.do(func() error {
		e, err := newEnumerator()
		if err != nil {
			return err
		}
		defer e.release()

		var d *mmDevice

		if id == "" {
			d, err = e.defaultAudioEndpoint(flow, Console)
		} else {
			d, err = e.device(id)
		}

		if err != nil {
			return err
		}
		defer d.release()

		p, err := d.activate(&iidIAudioEndpointVolume)
		if err != nil {
			return err
		}

		m.vol = (*endpointVolume)(p)

		if p, err = d.activate(&iidIAudioMeterInformation); err != nil {
			release(unsafe.Pointer(m.vol))

			return err
		}

		m.meter = (*meter)(p)

		if p, err = d.activate(&iidIAudioSessionManager2); err == nil {
			m.mgr = (*sessionManager)(p)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return m, nil
}

func (m *Mixer) lock() (*endpointVolume, error) {
	m.mu.Lock()

	if m.closed {
		m.mu.Unlock()

		return nil, ErrClosed
	}

	return m.vol, nil
}

// Channels is the number of channels of the endpoint.
func (m *Mixer) Channels() (int, error) {
	v, err := m.lock()
	if err != nil {
		return 0, err
	}
	defer m.mu.Unlock()

	var n uint32

	r, _, _ := syscall.SyscallN(v.vtbl.GetChannelCount, uintptr(unsafe.Pointer(v)), uintptr(unsafe.Pointer(&n)))

	return int(n), check(r)
}

func (m *Mixer) getFloat(fn func(*endpointVolumeVtbl) uintptr) (float32, error) {
	v, err := m.lock()
	if err != nil {
		return 0, err
	}
	defer m.mu.Unlock()

	var f float32

	r, _, _ := syscall.SyscallN(fn(v.vtbl), uintptr(unsafe.Pointer(v)), uintptr(unsafe.Pointer(&f)))

	return f, check(r)
}

func (m *Mixer) setFloat(fn func(*endpointVolumeVtbl) uintptr, f float32) error {
	v, err := m.lock()
	if err != nil {
		return err
	}
	defer m.mu.Unlock()

	return check(callFloat(fn(v.vtbl), unsafe.Pointer(v), f))
}

// Volume is the master volume as a scalar from 0 to 1.
func (m *Mixer) Volume() (float32, error) {
	return m.getFloat(func(t *endpointVolumeVtbl) uintptr { return t.GetMasterVolumeLevelScalar })
}

// SetVolume sets the master volume as a scalar from 0 to 1.
func (m *Mixer) SetVolume(v float32) error {
	return m.setFloat(func(t *endpointVolumeVtbl) uintptr { return t.SetMasterVolumeLevelScalar }, v)
}

// VolumeDB is the master volume in decibels.
func (m *Mixer) VolumeDB() (float32, error) {
	return m.getFloat(func(t *endpointVolumeVtbl) uintptr { return t.GetMasterVolumeLevel })
}

// SetVolumeDB sets the master volume in decibels, within Range.
func (m *Mixer) SetVolumeDB(db float32) error {
	return m.setFloat(func(t *endpointVolumeVtbl) uintptr { return t.SetMasterVolumeLevel }, db)
}

// ChannelVolume is the volume of one channel as a scalar from 0 to 1.
func (m *Mixer) ChannelVolume(ch int) (float32, error) {
	v, err := m.lock()
	if err != nil {
		return 0, err
	}
	defer m.mu.Unlock()

	var f float32

	r, _, _ := syscall.SyscallN(v.vtbl.GetChannelVolumeLevelScalar, uintptr(unsafe.Pointer(v)), uintptr(ch), uintptr(unsafe.Pointer(&f)))

	return f, check(r)
}

// SetChannelVolume sets the volume of one channel as a scalar from 0 to 1.
func (m *Mixer) SetChannelVolume(ch int, f float32) error {
	v, err := m.lock()
	if err != nil {
		return err
	}
	defer m.mu.Unlock()

	return check(callUintFloat(v.vtbl.SetChannelVolumeLevelScalar, unsafe.Pointer(v), uint32(ch), f))
}

// Range is the volume range and step in decibels.
func (m *Mixer) Range() (minDB, maxDB, stepDB float32, err error) {
	v, err := m.lock()
	if err != nil {
		return 0, 0, 0, err
	}
	defer m.mu.Unlock()

	r, _, _ := syscall.SyscallN(v.vtbl.GetVolumeRange, uintptr(unsafe.Pointer(v)), uintptr(unsafe.Pointer(&minDB)),
		uintptr(unsafe.Pointer(&maxDB)), uintptr(unsafe.Pointer(&stepDB)))

	return minDB, maxDB, stepDB, check(r)
}

// Step is the current volume step and the number of steps.
func (m *Mixer) Step() (step, count int, err error) {
	v, err := m.lock()
	if err != nil {
		return 0, 0, err
	}
	defer m.mu.Unlock()

	var s, n uint32

	r, _, _ := syscall.SyscallN(v.vtbl.GetVolumeStepInfo, uintptr(unsafe.Pointer(v)), uintptr(unsafe.Pointer(&s)), uintptr(unsafe.Pointer(&n)))

	return int(s), int(n), check(r)
}

func (m *Mixer) call(fn func(v *endpointVolume) uintptr) error {
	v, err := m.lock()
	if err != nil {
		return err
	}
	defer m.mu.Unlock()

	return check(fn(v))
}

// StepUp raises the volume by one step.
func (m *Mixer) StepUp() error {
	return m.call(func(v *endpointVolume) uintptr {
		r, _, _ := syscall.SyscallN(v.vtbl.VolumeStepUp, uintptr(unsafe.Pointer(v)), 0)

		return r
	})
}

// StepDown lowers the volume by one step.
func (m *Mixer) StepDown() error {
	return m.call(func(v *endpointVolume) uintptr {
		r, _, _ := syscall.SyscallN(v.vtbl.VolumeStepDown, uintptr(unsafe.Pointer(v)), 0)

		return r
	})
}

// Mute reports whether the endpoint is muted.
func (m *Mixer) Mute() (bool, error) {
	v, err := m.lock()
	if err != nil {
		return false, err
	}
	defer m.mu.Unlock()

	var b int32

	r, _, _ := syscall.SyscallN(v.vtbl.GetMute, uintptr(unsafe.Pointer(v)), uintptr(unsafe.Pointer(&b)))

	return b != 0, check(r)
}

// SetMute mutes or unmutes the endpoint.
func (m *Mixer) SetMute(mute bool) error {
	return m.call(func(v *endpointVolume) uintptr {
		r, _, _ := syscall.SyscallN(v.vtbl.SetMute, uintptr(unsafe.Pointer(v)), boolArg(mute), 0)

		return r
	})
}

// Peak is the endpoint peak level over the last metering period, 0 to 1.
func (m *Mixer) Peak() (float32, error) {
	if _, err := m.lock(); err != nil {
		return 0, err
	}
	defer m.mu.Unlock()

	var f float32

	r, _, _ := syscall.SyscallN(m.meter.vtbl.GetPeakValue, uintptr(unsafe.Pointer(m.meter)), uintptr(unsafe.Pointer(&f)))

	return f, check(r)
}

// ChannelPeaks are the peak values per channel over the last metering period.
func (m *Mixer) ChannelPeaks() ([]float32, error) {
	if _, err := m.lock(); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()

	var n uint32

	r, _, _ := syscall.SyscallN(m.meter.vtbl.GetMeteringChannelCount, uintptr(unsafe.Pointer(m.meter)), uintptr(unsafe.Pointer(&n)))
	if err := check(r); err != nil || n == 0 {
		return nil, err
	}

	out := make([]float32, n)

	r, _, _ = syscall.SyscallN(m.meter.vtbl.GetChannelsPeakValues, uintptr(unsafe.Pointer(m.meter)), uintptr(n), uintptr(unsafe.Pointer(&out[0])))

	return out, check(r)
}

// SessionState is the state of an audio session.
type SessionState int

// Session states.
const (
	SessionInactive SessionState = iota
	SessionActive
	SessionExpired
)

// String returns the state name.
func (s SessionState) String() string {
	switch s {
	case SessionInactive:
		return "inactive"
	case SessionActive:
		return "active"
	case SessionExpired:
		return "expired"
	}

	return "unknown"
}

// Session is an application's audio session, as in the Windows volume mixer.
type Session struct {
	Name      string
	ProcessID uint32
	State     SessionState
	System    bool

	mu  sync.Mutex
	vol *simpleVolume
}

// Volume is the session volume as a scalar from 0 to 1.
func (s *Session) Volume() (float32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.vol == nil {
		return 0, ErrClosed
	}

	return s.vol.volume()
}

// SetVolume sets the session volume as a scalar from 0 to 1.
func (s *Session) SetVolume(v float32) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.vol == nil {
		return ErrClosed
	}

	return s.vol.setVolume(v)
}

// Mute reports whether the session is muted.
func (s *Session) Mute() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.vol == nil {
		return false, ErrClosed
	}

	return s.vol.mute()
}

// SetMute mutes or unmutes the session.
func (s *Session) SetMute(m bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.vol == nil {
		return ErrClosed
	}

	return s.vol.setMute(m)
}

// Close releases the session.
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.vol == nil {
		return nil
	}

	v := s.vol
	s.vol = nil

	return com.do(func() error {
		v.release()

		return nil
	})
}

// Sessions lists the audio sessions of the endpoint; each must be closed.
func (m *Mixer) Sessions() ([]*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return nil, ErrClosed
	}

	if m.mgr == nil {
		return nil, HRESULT(eNoInterface)
	}

	var out []*Session

	err := com.do(func() error {
		var en *sessionEnumerator

		r, _, _ := syscall.SyscallN(m.mgr.vtbl.GetSessionEnumerator, uintptr(unsafe.Pointer(m.mgr)), uintptr(unsafe.Pointer(&en)))
		if err := check(r); err != nil {
			return err
		}
		defer release(unsafe.Pointer(en))

		var n int32

		r, _, _ = syscall.SyscallN(en.vtbl.GetCount, uintptr(unsafe.Pointer(en)), uintptr(unsafe.Pointer(&n)))
		if err := check(r); err != nil {
			return err
		}

		for i := range n {
			var ctl unsafe.Pointer

			r, _, _ := syscall.SyscallN(en.vtbl.GetSession, uintptr(unsafe.Pointer(en)), uintptr(i), uintptr(unsafe.Pointer(&ctl)))
			if err := check(r); err != nil {
				return err
			}

			s, err := newSession(ctl)
			release(ctl)

			if err != nil {
				return err
			}

			out = append(out, s)
		}

		return nil
	})
	if err != nil {
		for _, s := range out {
			_ = s.Close()
		}

		return nil, err
	}

	return out, nil
}

func newSession(ctl unsafe.Pointer) (*Session, error) {
	p, err := queryInterface(ctl, &iidIAudioSessionControl2)
	if err != nil {
		return nil, err
	}

	c := (*sessionControl)(p)
	defer release(p)

	s := &Session{}

	var state int32

	r, _, _ := syscall.SyscallN(c.vtbl.GetState, uintptr(p), uintptr(unsafe.Pointer(&state)))
	if err := check(r); err != nil {
		return nil, err
	}

	s.State = SessionState(state)

	var name *uint16

	r, _, _ = syscall.SyscallN(c.vtbl.GetDisplayName, uintptr(p), uintptr(unsafe.Pointer(&name)))
	if check(r) == nil && name != nil {
		s.Name = indirectString(utf16PtrToString(name))
		coTaskMemFree(unsafe.Pointer(name))
	}

	var pid uint32

	r, _, _ = syscall.SyscallN(c.vtbl.GetProcessId, uintptr(p), uintptr(unsafe.Pointer(&pid)))
	if check(r) == nil {
		s.ProcessID = pid
	}

	r, _, _ = syscall.SyscallN(c.vtbl.IsSystemSoundsSession, uintptr(p))
	s.System = hresult(uint32(r)) == sOK

	if s.Name == "" && !s.System && s.ProcessID != 0 {
		s.Name = processName(s.ProcessID)
	}

	v, err := queryInterface(ctl, &iidISimpleAudioVolume)
	if err != nil {
		return nil, err
	}

	s.vol = (*simpleVolume)(v)

	return s, nil
}

func indirectString(s string) string {
	if len(s) == 0 || s[0] != '@' {
		return s
	}

	src, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		return s
	}

	buf := make([]uint16, 512)

	r, err := procSHLoadIndirectString.call(uintptr(unsafe.Pointer(src)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0)
	if err != nil || check(r) != nil {
		return s
	}

	return syscall.UTF16ToString(buf)
}

func processName(pid uint32) string {
	h, _, _ := procOpenProcess.Call(processQueryLimitedInformation, 0, uintptr(pid))
	if h == 0 {
		return ""
	}
	defer syscall.CloseHandle(syscall.Handle(h))

	buf := make([]uint16, 1024)
	n := uint32(len(buf))

	if r, _, _ := procQueryFullProcessImageNameW.Call(h, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n))); r == 0 {
		return ""
	}

	return filepath.Base(syscall.UTF16ToString(buf[:n]))
}

// Close releases the mixer.
func (m *Mixer) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return nil
	}

	m.closed = true

	return com.do(func() error {
		if m.watch != nil {
			_, _, _ = syscall.SyscallN(m.vol.vtbl.UnregisterControlChangeNotify, uintptr(unsafe.Pointer(m.vol)), uintptr(unsafe.Pointer(m.watchObj)))
			m.watch.close()
			objRelease(m.watchObj)
		}

		release(unsafe.Pointer(m.vol))
		release(unsafe.Pointer(m.meter))

		if m.mgr != nil {
			release(unsafe.Pointer(m.mgr))
		}

		return nil
	})
}
