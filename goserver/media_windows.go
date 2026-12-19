//go:build windows

package main

import "fmt"

// togglePlayPause sends the global media play/pause key.
func togglePlayPause() (bool, string) {
	if err := sendMediaPlayPause(); err != nil {
		return false, fmt.Sprintf("媒体控制失败：%v", err)
	}
	return true, "已发送播放/暂停键"
}
