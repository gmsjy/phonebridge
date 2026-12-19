package wasapi

import (
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

var (
	iidIUnknown                     = guid("00000000-0000-0000-C000-000000000046")
	iidIMMNotificationClient        = guid("7991EEC9-7E89-4D85-8390-6C703CEC60C0")
	iidIAudioEndpointVolumeCallback = guid("657804FA-D6AD-4496-8A60-352752AF4F89")

	procCoTaskMemAlloc = ole32.proc("CoTaskMemAlloc")
)

type comObject struct {
	vtbl uintptr
	refs int32
	id   uint32
}

var (
	objects   sync.Map
	objectIDs atomic.Uint32

	deviceClientVtbl [8]uintptr
	volumeClientVtbl [4]uintptr
	vtblOnce         sync.Once
)

func initVtbls() {
	vtblOnce.Do(func() {
		addRef := syscall.NewCallback(objAddRef)
		rel := syscall.NewCallback(objRelease)

		deviceClientVtbl = [8]uintptr{
			syscall.NewCallback(deviceQueryInterface), addRef, rel,
			syscall.NewCallback(onDeviceStateChanged),
			syscall.NewCallback(onDeviceAdded),
			syscall.NewCallback(onDeviceRemoved),
			syscall.NewCallback(onDefaultDeviceChanged),
			syscall.NewCallback(onPropertyValueChanged),
		}

		volumeClientVtbl = [4]uintptr{
			syscall.NewCallback(volumeQueryInterface), addRef, rel,
			syscall.NewCallback(onNotify),
		}
	})
}

func newObject(vtbl *uintptr, handler any) (*comObject, error) {
	p, err := procCoTaskMemAlloc.call(unsafe.Sizeof(comObject{}))
	if err != nil {
		return nil, err
	}

	if p == 0 {
		return nil, HRESULT(eOutOfMemory)
	}

	o := *(**comObject)(unsafe.Pointer(&p))
	o.vtbl = uintptr(unsafe.Pointer(vtbl))
	o.refs = 1
	o.id = objectIDs.Add(1)

	objects.Store(o.id, handler)

	return o, nil
}

func queryObject(this *comObject, riid *syscall.GUID, ppv *unsafe.Pointer, iid *syscall.GUID) uintptr {
	if *riid == iidIUnknown || *riid == *iid {
		*ppv = unsafe.Pointer(this)
		atomic.AddInt32(&this.refs, 1)

		return uintptr(sOK)
	}

	*ppv = nil

	return uintptr(eNoInterface)
}

func deviceQueryInterface(this *comObject, riid *syscall.GUID, ppv *unsafe.Pointer) uintptr {
	return queryObject(this, riid, ppv, &iidIMMNotificationClient)
}

func volumeQueryInterface(this *comObject, riid *syscall.GUID, ppv *unsafe.Pointer) uintptr {
	return queryObject(this, riid, ppv, &iidIAudioEndpointVolumeCallback)
}

func objAddRef(this *comObject) uintptr {
	return uintptr(atomic.AddInt32(&this.refs, 1))
}

func objRelease(this *comObject) uintptr {
	n := atomic.AddInt32(&this.refs, -1)
	if n == 0 {
		objects.Delete(this.id)
		coTaskMemFree(unsafe.Pointer(this))
	}

	return uintptr(n)
}

// DeviceEventKind is the kind of a device notification.
type DeviceEventKind int

// Device notification kinds.
const (
	DeviceAdded DeviceEventKind = iota
	DeviceRemoved
	DeviceStateChanged
	DefaultDeviceChanged
)

// String returns the kind name.
func (k DeviceEventKind) String() string {
	switch k {
	case DeviceAdded:
		return "added"
	case DeviceRemoved:
		return "removed"
	case DeviceStateChanged:
		return "state changed"
	case DefaultDeviceChanged:
		return "default changed"
	}

	return "unknown"
}

// DeviceEvent is a change of the system's audio endpoints.
type DeviceEvent struct {
	// Kind is what changed.
	Kind DeviceEventKind
	// ID is the endpoint ID, empty when a default device went away.
	ID string
	// State is the new state, for DeviceStateChanged.
	State DeviceState
	// Flow is the direction, for DefaultDeviceChanged.
	Flow Flow
	// Role is the role, for DefaultDeviceChanged.
	Role Role
}

type eventSink[T any] struct {
	mu     sync.Mutex
	ch     chan T
	closed bool
}

func (s *eventSink[T]) send(e T) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return
	}

	select {
	case s.ch <- e:
	default:
	}
}

func (s *eventSink[T]) close() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.closed {
		s.closed = true
		close(s.ch)
	}
}

func handler[T any](this *comObject) *eventSink[T] {
	h, ok := objects.Load(this.id)
	if !ok {
		return nil
	}

	s, _ := h.(*eventSink[T])

	return s
}

func onDeviceStateChanged(this *comObject, id *uint16, state uintptr) uintptr {
	if s := handler[DeviceEvent](this); s != nil {
		s.send(DeviceEvent{Kind: DeviceStateChanged, ID: utf16PtrToString(id), State: DeviceState(uint32(state))})
	}

	return uintptr(sOK)
}

func onDeviceAdded(this *comObject, id *uint16) uintptr {
	if s := handler[DeviceEvent](this); s != nil {
		s.send(DeviceEvent{Kind: DeviceAdded, ID: utf16PtrToString(id)})
	}

	return uintptr(sOK)
}

func onDeviceRemoved(this *comObject, id *uint16) uintptr {
	if s := handler[DeviceEvent](this); s != nil {
		s.send(DeviceEvent{Kind: DeviceRemoved, ID: utf16PtrToString(id)})
	}

	return uintptr(sOK)
}

func onDefaultDeviceChanged(this *comObject, flow, role uintptr, id *uint16) uintptr {
	if s := handler[DeviceEvent](this); s != nil {
		s.send(DeviceEvent{Kind: DefaultDeviceChanged, ID: utf16PtrToString(id), Flow: Flow(uint32(flow)), Role: Role(uint32(role))})
	}

	return uintptr(sOK)
}

// DeviceWatcher delivers device notifications until closed.
type DeviceWatcher struct {
	C <-chan DeviceEvent

	sink *eventSink[DeviceEvent]
	enum *mmDeviceEnumerator
	obj  *comObject
	once sync.Once
}

// WatchDevices reports endpoint changes; events are dropped while C is full.
func WatchDevices() (*DeviceWatcher, error) {
	initVtbls()

	sink := &eventSink[DeviceEvent]{ch: make(chan DeviceEvent, 64)}
	w := &DeviceWatcher{C: sink.ch, sink: sink}

	err := com.do(func() error {
		e, err := newEnumerator()
		if err != nil {
			return err
		}

		o, err := newObject(&deviceClientVtbl[0], sink)
		if err != nil {
			e.release()

			return err
		}

		r, _, _ := syscall.SyscallN(e.vtbl.RegisterEndpointNotificationCallback, uintptr(unsafe.Pointer(e)), uintptr(unsafe.Pointer(o)))
		if err := check(r); err != nil {
			objRelease(o)
			e.release()

			return err
		}

		w.enum, w.obj = e, o

		return nil
	})
	if err != nil {
		return nil, err
	}

	return w, nil
}

// Close stops the notifications and closes C.
func (w *DeviceWatcher) Close() error {
	var err error

	w.once.Do(func() {
		err = com.do(func() error {
			r, _, _ := syscall.SyscallN(w.enum.vtbl.UnregisterEndpointNotificationCallback, uintptr(unsafe.Pointer(w.enum)), uintptr(unsafe.Pointer(w.obj)))
			w.sink.close()
			objRelease(w.obj)
			w.enum.release()

			return check(r)
		})
	})

	return err
}

// VolumeEvent is a change of an endpoint's volume or mute state.
type VolumeEvent struct {
	Volume   float32
	Mute     bool
	Channels []float32
}

type volumeNotificationData struct {
	_        syscall.GUID
	muted    int32
	master   float32
	channels uint32
	first    float32
}

func onNotify(this *comObject, d *volumeNotificationData) uintptr {
	s := handler[VolumeEvent](this)
	if s == nil || d == nil {
		return uintptr(sOK)
	}

	e := VolumeEvent{Volume: d.master, Mute: d.muted != 0, Channels: make([]float32, d.channels)}

	if d.channels > 0 {
		copy(e.Channels, unsafe.Slice(&d.first, d.channels))
	}

	s.send(e)

	return uintptr(sOK)
}

// Watch reports volume and mute changes; events are dropped while the channel is full.
func (m *Mixer) Watch() (<-chan VolumeEvent, error) {
	initVtbls()

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return nil, ErrClosed
	}

	if m.watch != nil {
		return m.watch.ch, nil
	}

	sink := &eventSink[VolumeEvent]{ch: make(chan VolumeEvent, 64)}

	err := com.do(func() error {
		o, err := newObject(&volumeClientVtbl[0], sink)
		if err != nil {
			return err
		}

		r, _, _ := syscall.SyscallN(m.vol.vtbl.RegisterControlChangeNotify, uintptr(unsafe.Pointer(m.vol)), uintptr(unsafe.Pointer(o)))
		if err := check(r); err != nil {
			objRelease(o)

			return err
		}

		m.watch, m.watchObj = sink, o

		return nil
	})
	if err != nil {
		return nil, err
	}

	return sink.ch, nil
}
