package wasapi

import (
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

const loadLibrarySearchSystem32 = 0x800

var (
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procLoadLibraryExW = kernel32.NewProc("LoadLibraryExW")
	procCreateEventW   = kernel32.NewProc("CreateEventW")

	ole32 = systemDLL{name: "ole32.dll"}

	procCoInitializeEx   = ole32.proc("CoInitializeEx")
	procCoCreateInstance = ole32.proc("CoCreateInstance")
	procCoTaskMemFree    = ole32.proc("CoTaskMemFree")
	procPropVariantClear = ole32.proc("PropVariantClear")
)

type systemDLL struct {
	name   string
	once   sync.Once
	handle uintptr
	err    error
}

func (d *systemDLL) load() (uintptr, error) {
	d.once.Do(func() {
		name, err := syscall.UTF16PtrFromString(d.name)
		if err != nil {
			d.err = err

			return
		}

		h, _, e := procLoadLibraryExW.Call(uintptr(unsafe.Pointer(name)), 0, loadLibrarySearchSystem32)
		if h == 0 {
			d.err = fmt.Errorf("wasapi: load %s: %w", d.name, e)

			return
		}

		d.handle = h
	})

	return d.handle, d.err
}

type systemProc struct {
	dll  *systemDLL
	name string
	once sync.Once
	addr uintptr
	err  error
}

func (d *systemDLL) proc(name string) *systemProc {
	return &systemProc{dll: d, name: name}
}

func (p *systemProc) find() (uintptr, error) {
	p.once.Do(func() {
		h, err := p.dll.load()
		if err != nil {
			p.err = err

			return
		}

		a, err := syscall.GetProcAddress(syscall.Handle(h), p.name)
		if err != nil {
			p.err = fmt.Errorf("wasapi: %s!%s: %w", p.dll.name, p.name, err)

			return
		}

		p.addr = a
	})

	return p.addr, p.err
}

func (p *systemProc) call(args ...uintptr) (uintptr, error) {
	a, err := p.find()
	if err != nil {
		return 0, err
	}

	r, _, _ := syscall.SyscallN(a, args...)

	return r, nil
}

func guid(s string) syscall.GUID {
	var g syscall.GUID

	hex := func(i, n int) uint64 {
		var v uint64
		for _, c := range s[i : i+n] {
			v <<= 4
			switch {
			case c >= '0' && c <= '9':
				v |= uint64(c - '0')
			case c >= 'a' && c <= 'f':
				v |= uint64(c-'a') + 10
			case c >= 'A' && c <= 'F':
				v |= uint64(c-'A') + 10
			}
		}

		return v
	}

	g.Data1 = uint32(hex(0, 8))
	g.Data2 = uint16(hex(9, 4))
	g.Data3 = uint16(hex(14, 4))
	g.Data4[0] = byte(hex(19, 2))
	g.Data4[1] = byte(hex(21, 2))

	for i := range 6 {
		g.Data4[2+i] = byte(hex(24+2*i, 2))
	}

	return g
}

var (
	clsidMMDeviceEnumerator = guid("BCDE0395-E52F-467C-8E3D-C4579291692E")
	iidIMMDeviceEnumerator  = guid("A95664D2-9614-4F35-A746-DE8DB63617E6")
)

const (
	coinitMultithreaded = 0x0
	clsctxAll           = 0x17
	stgmRead            = 0

	vtLPWSTR = 31
	vtUI4    = 19
)

type propertyKey struct {
	fmtid syscall.GUID
	pid   uint32
}

var (
	pkeyDeviceFriendlyName      = propertyKey{guid("A45C254E-DF1C-4EFD-8020-67D146A850E0"), 14}
	pkeyAudioEndpointFormFactor = propertyKey{guid("1DA5D803-D492-4EDD-8C23-E0C0FFEE7F0E"), 0}
)

type propVariant struct {
	vt       uint16
	reserved [3]uint16
	val      [2]uintptr
}

func (v *propVariant) clear() {
	_, _ = procPropVariantClear.call(uintptr(unsafe.Pointer(v)))
}

func (v *propVariant) string() string {
	if v.vt != vtLPWSTR {
		return ""
	}

	return utf16PtrToString(*(**uint16)(unsafe.Pointer(&v.val[0])))
}

func (v *propVariant) uint32() (uint32, bool) {
	if v.vt != vtUI4 {
		return 0, false
	}

	return *(*uint32)(unsafe.Pointer(&v.val[0])), true
}

func utf16PtrToString(p *uint16) string {
	if p == nil {
		return ""
	}

	n := 0
	for ptr := unsafe.Pointer(p); *(*uint16)(ptr) != 0; n++ {
		ptr = unsafe.Add(ptr, 2)
	}

	return syscall.UTF16ToString(unsafe.Slice(p, n))
}

func coTaskMemFree(p unsafe.Pointer) {
	_, _ = procCoTaskMemFree.call(uintptr(p))
}

type comThread struct {
	once  sync.Once
	reqs  chan func()
	err   error
	ready chan struct{}
}

var com comThread

func (t *comThread) start() error {
	t.once.Do(func() {
		t.reqs = make(chan func())
		t.ready = make(chan struct{})

		go func() {
			runtime.LockOSThread()

			if err := comInit(); err != nil {
				t.err = err
				close(t.ready)

				return
			}

			close(t.ready)

			for f := range t.reqs {
				f()
			}
		}()

		<-t.ready
	})

	return t.err
}

func (t *comThread) do(f func() error) error {
	if err := t.start(); err != nil {
		return err
	}

	done := make(chan error, 1)
	t.reqs <- func() { done <- f() }

	return <-done
}

func comInit() error {
	r, err := procCoInitializeEx.call(0, coinitMultithreaded)
	if err != nil {
		return err
	}

	return check(r)
}

type iUnknownVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
}

func release(obj unsafe.Pointer) {
	if obj == nil {
		return
	}

	vtbl := *(**iUnknownVtbl)(obj)
	_, _, _ = syscall.SyscallN(vtbl.Release, uintptr(obj))
}

func queryInterface(obj unsafe.Pointer, iid *syscall.GUID) (unsafe.Pointer, error) {
	var out unsafe.Pointer

	vtbl := *(**iUnknownVtbl)(obj)
	r, _, _ := syscall.SyscallN(vtbl.QueryInterface, uintptr(obj), uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))

	if err := check(r); err != nil {
		return nil, err
	}

	return out, nil
}
