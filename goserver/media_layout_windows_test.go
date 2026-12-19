//go:build windows && (amd64 || arm64)

package main

import (
	"testing"
	"unsafe"
)

func TestInputLayoutMatchesWindows64(t *testing.T) {
	if got := unsafe.Sizeof(input{}); got != 40 {
		t.Fatalf("sizeof(INPUT) = %d, want 40", got)
	}
	if got := unsafe.Offsetof(input{}.ki); got != 8 {
		t.Fatalf("offsetof(INPUT.ki) = %d, want 8", got)
	}
	if got := unsafe.Offsetof(keybdInput{}.dwExtraInfo); got != 16 {
		t.Fatalf("offsetof(KEYBDINPUT.dwExtraInfo) = %d, want 16", got)
	}
}
