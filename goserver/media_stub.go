//go:build !windows

package main

func togglePlayPause() (bool, string) {
	return false, "仅支持 Windows 电脑"
}
