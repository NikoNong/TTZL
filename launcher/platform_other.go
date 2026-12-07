//go:build !windows

package main

import (
	"context"
	"errors"
	"os/exec"
)

func openWindow(url string) error { return exec.Command("xdg-open", url).Start() }
func browseAPK() (string, error) {
	return "", errors.New("原生文件选择器仅在 Windows 中提供；此环境可填写 APK 或 APKS 路径导入")
}
func browseZIP() (string, error) {
	return "", errors.New("此环境请填写存档 ZIP 的完整路径")
}
func showError(message string) {}
func verifyWindowsInstaller(ctx context.Context, path string) (string, error) {
	return "", errors.New("只支持 Windows Authenticode 验证")
}
func openInstaller(path string) error { return errors.New("此环境不运行 Windows 安装程序") }
