package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
)

// openLocalTarget opens a fixed local system page for the /setup dashboard.
// Callers must restrict requests to loopback clients that also hold the token.
func openLocalTarget(target, recordDir string) error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("当前系统（%s）不支持一键打开 Windows 设置", runtime.GOOS)
	}
	switch target {
	case "sound":
		cmd := exec.Command("explorer.exe", "ms-settings:sound")
		if err := cmd.Start(); err != nil {
			return err
		}
		return cmd.Process.Release()
	case "recordings":
		if recordDir == "" {
			return fmt.Errorf("未配置录音目录")
		}
		if err := os.MkdirAll(recordDir, 0o755); err != nil {
			return err
		}
		cmd := exec.Command("explorer.exe", recordDir)
		if err := cmd.Start(); err != nil {
			return err
		}
		return cmd.Process.Release()
	default:
		return fmt.Errorf("不支持的打开目标：%s", target)
	}
}
