//go:build windows && arm64

package wasapi

import (
	"math"
	"syscall"
	"unsafe"
)

func floatThunkAddr() uintptr

func uintFloatThunkAddr() uintptr

func callFloat(fn uintptr, this unsafe.Pointer, f float32) uintptr {
	r, _, _ := syscall.SyscallN(floatThunkAddr(), fn, uintptr(this), uintptr(math.Float32bits(f)), 0)

	return r
}

func callUintFloat(fn uintptr, this unsafe.Pointer, u uint32, f float32) uintptr {
	r, _, _ := syscall.SyscallN(uintFloatThunkAddr(), fn, uintptr(this), uintptr(u), uintptr(math.Float32bits(f)), 0)

	return r
}
