//go:build windows && 386

package wasapi

import (
	"syscall"
	"unsafe"
)

func clientInitialize(c *audioClient, mode, flags uint32, buffer, period int64, w *waveFormatExtensible) uintptr {
	r, _, _ := syscall.SyscallN(c.vtbl.Initialize, uintptr(unsafe.Pointer(c)), uintptr(mode), uintptr(flags),
		uintptr(uint32(buffer)), uintptr(uint32(buffer>>32)), uintptr(uint32(period)), uintptr(uint32(period>>32)),
		uintptr(unsafe.Pointer(w)), 0)

	return r
}
