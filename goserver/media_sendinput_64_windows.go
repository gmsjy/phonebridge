//go:build windows && (amd64 || arm64)

package main

import (
	"errors"
	"syscall"
	"unsafe"
)

const (
	inputKeyboard    = 1
	keyEventExtended = 0x0001
	keyEventKeyUp    = 0x0002
	vkMediaPlayPause = 0xB3
)

type keybdInput struct {
	wVk         uint16
	wScan       uint16
	dwFlags     uint32
	time        uint32
	dwExtraInfo uintptr
}

type input struct {
	typ uint32
	_   uint32
	ki  keybdInput
	_   [8]byte
}

var (
	user32SendInput = syscall.NewLazyDLL("user32.dll")
	procSendInput   = user32SendInput.NewProc("SendInput")
)

func sendMediaPlayPause() error {
	inputs := [2]input{
		{
			typ: inputKeyboard,
			ki: keybdInput{
				wVk:     vkMediaPlayPause,
				dwFlags: keyEventExtended,
			},
		},
		{
			typ: inputKeyboard,
			ki: keybdInput{
				wVk:     vkMediaPlayPause,
				dwFlags: keyEventExtended | keyEventKeyUp,
			},
		},
	}
	r1, _, callErr := procSendInput.Call(
		uintptr(len(inputs)),
		uintptr(unsafe.Pointer(&inputs[0])),
		unsafe.Sizeof(inputs[0]),
	)
	if r1 != uintptr(len(inputs)) {
		if callErr != nil && callErr != syscall.Errno(0) {
			return callErr
		}
		return errors.New("SendInput 未注入输入事件")
	}
	return nil
}
