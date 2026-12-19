package wasapi

import (
	"syscall"
	"unsafe"
)

type mmDeviceEnumeratorVtbl struct {
	iUnknownVtbl
	EnumAudioEndpoints                     uintptr
	GetDefaultAudioEndpoint                uintptr
	GetDevice                              uintptr
	RegisterEndpointNotificationCallback   uintptr
	UnregisterEndpointNotificationCallback uintptr
}

type mmDeviceEnumerator struct{ vtbl *mmDeviceEnumeratorVtbl }

type mmDeviceCollectionVtbl struct {
	iUnknownVtbl
	GetCount uintptr
	Item     uintptr
}

type mmDeviceCollection struct{ vtbl *mmDeviceCollectionVtbl }

type mmDeviceVtbl struct {
	iUnknownVtbl
	Activate          uintptr
	OpenPropertyStore uintptr
	GetId             uintptr
	GetState          uintptr
}

type mmDevice struct{ vtbl *mmDeviceVtbl }

type propertyStoreVtbl struct {
	iUnknownVtbl
	GetCount uintptr
	GetAt    uintptr
	GetValue uintptr
	SetValue uintptr
	Commit   uintptr
}

type propertyStore struct{ vtbl *propertyStoreVtbl }

func newEnumerator() (*mmDeviceEnumerator, error) {
	var e *mmDeviceEnumerator

	r, err := procCoCreateInstance.call(uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&e)))
	if err != nil {
		return nil, err
	}

	if err := check(r); err != nil {
		return nil, err
	}

	return e, nil
}

func (e *mmDeviceEnumerator) release() { release(unsafe.Pointer(e)) }

func (e *mmDeviceEnumerator) enumAudioEndpoints(flow Flow, mask DeviceState) (*mmDeviceCollection, error) {
	var c *mmDeviceCollection

	r, _, _ := syscall.SyscallN(e.vtbl.EnumAudioEndpoints, uintptr(unsafe.Pointer(e)), uintptr(flow), uintptr(mask),
		uintptr(unsafe.Pointer(&c)))
	if err := check(r); err != nil {
		return nil, err
	}

	return c, nil
}

func (e *mmDeviceEnumerator) defaultAudioEndpoint(flow Flow, role Role) (*mmDevice, error) {
	var d *mmDevice

	r, _, _ := syscall.SyscallN(e.vtbl.GetDefaultAudioEndpoint, uintptr(unsafe.Pointer(e)), uintptr(flow), uintptr(role),
		uintptr(unsafe.Pointer(&d)))
	if err := check(r); err != nil {
		return nil, err
	}

	return d, nil
}

func (e *mmDeviceEnumerator) device(id string) (*mmDevice, error) {
	p, err := syscall.UTF16PtrFromString(id)
	if err != nil {
		return nil, err
	}

	var d *mmDevice

	r, _, _ := syscall.SyscallN(e.vtbl.GetDevice, uintptr(unsafe.Pointer(e)), uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&d)))
	if err := check(r); err != nil {
		return nil, err
	}

	return d, nil
}

func (c *mmDeviceCollection) release() { release(unsafe.Pointer(c)) }

func (c *mmDeviceCollection) count() (int, error) {
	var n uint32

	r, _, _ := syscall.SyscallN(c.vtbl.GetCount, uintptr(unsafe.Pointer(c)), uintptr(unsafe.Pointer(&n)))

	return int(n), check(r)
}

func (c *mmDeviceCollection) item(i int) (*mmDevice, error) {
	var d *mmDevice

	r, _, _ := syscall.SyscallN(c.vtbl.Item, uintptr(unsafe.Pointer(c)), uintptr(i), uintptr(unsafe.Pointer(&d)))
	if err := check(r); err != nil {
		return nil, err
	}

	return d, nil
}

func (d *mmDevice) release() { release(unsafe.Pointer(d)) }

func (d *mmDevice) activate(iid *syscall.GUID) (unsafe.Pointer, error) {
	var out unsafe.Pointer

	r, _, _ := syscall.SyscallN(d.vtbl.Activate, uintptr(unsafe.Pointer(d)), uintptr(unsafe.Pointer(iid)), clsctxAll, 0,
		uintptr(unsafe.Pointer(&out)))
	if err := check(r); err != nil {
		return nil, err
	}

	return out, nil
}

func (d *mmDevice) id() (string, error) {
	var p *uint16

	r, _, _ := syscall.SyscallN(d.vtbl.GetId, uintptr(unsafe.Pointer(d)), uintptr(unsafe.Pointer(&p)))
	if err := check(r); err != nil {
		return "", err
	}

	defer coTaskMemFree(unsafe.Pointer(p))

	return utf16PtrToString(p), nil
}

func (d *mmDevice) state() (DeviceState, error) {
	var s uint32

	r, _, _ := syscall.SyscallN(d.vtbl.GetState, uintptr(unsafe.Pointer(d)), uintptr(unsafe.Pointer(&s)))

	return DeviceState(s), check(r)
}

func (d *mmDevice) properties() (*propertyStore, error) {
	var ps *propertyStore

	r, _, _ := syscall.SyscallN(d.vtbl.OpenPropertyStore, uintptr(unsafe.Pointer(d)), stgmRead, uintptr(unsafe.Pointer(&ps)))
	if err := check(r); err != nil {
		return nil, err
	}

	return ps, nil
}

func (p *propertyStore) release() { release(unsafe.Pointer(p)) }

func (p *propertyStore) value(key *propertyKey, v *propVariant) error {
	r, _, _ := syscall.SyscallN(p.vtbl.GetValue, uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(v)))

	return check(r)
}

// Flow is the direction of an audio endpoint.
type Flow int

// Endpoint directions.
const (
	Render Flow = iota
	Capture
)

// String returns the direction name.
func (f Flow) String() string {
	switch f {
	case Render:
		return "render"
	case Capture:
		return "capture"
	}

	return "unknown"
}

// Role is the role a default endpoint is chosen for.
type Role int

// Device roles.
const (
	Console Role = iota
	Multimedia
	Communications
)

// DeviceState is the state of an audio endpoint.
type DeviceState uint32

// Endpoint states.
const (
	StateActive     DeviceState = 0x1
	StateDisabled   DeviceState = 0x2
	StateNotPresent DeviceState = 0x4
	StateUnplugged  DeviceState = 0x8
	StateAll        DeviceState = 0xF
)

// String returns the state name.
func (s DeviceState) String() string {
	switch s {
	case StateActive:
		return "active"
	case StateDisabled:
		return "disabled"
	case StateNotPresent:
		return "not present"
	case StateUnplugged:
		return "unplugged"
	}

	return "unknown"
}

// FormFactor is the physical kind of an audio endpoint.
type FormFactor uint32

// Endpoint form factors.
const (
	RemoteNetworkDevice FormFactor = iota
	Speakers
	LineLevel
	Headphones
	Microphone
	Headset
	Handset
	UnknownDigitalPassthrough
	SPDIF
	DigitalAudioDisplayDevice
	UnknownFormFactor
)

var formFactorNames = [...]string{
	"remote network device", "speakers", "line level", "headphones", "microphone", "headset", "handset",
	"digital passthrough", "S/PDIF", "digital display", "unknown",
}

// String returns the form factor name.
func (f FormFactor) String() string {
	if int(f) < len(formFactorNames) {
		return formFactorNames[f]
	}

	return "unknown"
}

// Device describes an audio endpoint.
type Device struct {
	ID         string
	Name       string
	Flow       Flow
	State      DeviceState
	FormFactor FormFactor
}

// Devices returns the endpoints of a direction in the given states.
func Devices(flow Flow, states DeviceState) ([]Device, error) {
	var out []Device

	err := com.do(func() error {
		e, err := newEnumerator()
		if err != nil {
			return err
		}
		defer e.release()

		c, err := e.enumAudioEndpoints(flow, states)
		if err != nil {
			return err
		}
		defer c.release()

		n, err := c.count()
		if err != nil {
			return err
		}

		for i := range n {
			d, err := c.item(i)
			if err != nil {
				return err
			}

			dev, err := describe(d, flow)
			d.release()

			if err != nil {
				return err
			}

			out = append(out, dev)
		}

		return nil
	})

	return out, err
}

// DefaultDevice returns the default endpoint of a direction for a role.
func DefaultDevice(flow Flow, role Role) (Device, error) {
	var dev Device

	err := com.do(func() error {
		e, err := newEnumerator()
		if err != nil {
			return err
		}
		defer e.release()

		d, err := e.defaultAudioEndpoint(flow, role)
		if err != nil {
			return err
		}
		defer d.release()

		dev, err = describe(d, flow)

		return err
	})

	return dev, err
}

func describe(d *mmDevice, flow Flow) (Device, error) {
	dev := Device{Flow: flow, FormFactor: UnknownFormFactor}

	var err error

	if dev.ID, err = d.id(); err != nil {
		return dev, err
	}

	if dev.State, err = d.state(); err != nil {
		return dev, err
	}

	ps, err := d.properties()
	if err != nil {
		return dev, err
	}
	defer ps.release()

	var v propVariant

	if err := ps.value(&pkeyDeviceFriendlyName, &v); err == nil {
		dev.Name = v.string()
		v.clear()
	}

	if err := ps.value(&pkeyAudioEndpointFormFactor, &v); err == nil {
		if f, ok := v.uint32(); ok {
			dev.FormFactor = FormFactor(f)
		}

		v.clear()
	}

	return dev, nil
}
