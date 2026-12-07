//go:build windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

var shell32 = syscall.NewLazyDLL("shell32.dll")
var user32 = syscall.NewLazyDLL("user32.dll")
var comdlg = syscall.NewLazyDLL("comdlg32.dll")

func openWindow(url string) error {
	for _, root := range []string{os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles"), os.Getenv("LOCALAPPDATA")} {
		p := filepath.Join(root, "Microsoft", "Edge", "Application", "msedge.exe")
		if _, e := os.Stat(p); e == nil {
			c := exec.Command(p, "--app="+url, "--window-size=1360,900")
			c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
			return c.Start()
		}
	}
	verb, _ := syscall.UTF16PtrFromString("open")
	target, _ := syscall.UTF16PtrFromString(url)
	result, _, err := shell32.NewProc("ShellExecuteW").Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, 1)
	if result <= 32 {
		return fmt.Errorf("打开浏览器失败: %v", err)
	}
	return nil
}
func showError(message string) {
	m, _ := syscall.UTF16PtrFromString(message)
	t, _ := syscall.UTF16PtrFromString("TTZL 电脑启动器")
	user32.NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), 0x10)
}

type openFileName struct {
	Size          uint32
	Owner         uintptr
	Instance      uintptr
	Filter        *uint16
	CustomFilter  *uint16
	MaxCustom     uint32
	FilterIndex   uint32
	File          *uint16
	MaxFile       uint32
	FileTitle     *uint16
	MaxFileTitle  uint32
	InitialDir    *uint16
	Title         *uint16
	Flags         uint32
	FileOffset    uint16
	FileExtension uint16
	DefaultExt    *uint16
	CustData      uintptr
	Hook          uintptr
	TemplateName  *uint16
	Reserved      uintptr
	Reserved2     uint32
	FlagsEx       uint32
}

func browseAPK() (string, error) {
	return browseFile("选择作者发布的游戏包", "游戏包 (*.apk;*.apks)", "*.apk;*.apks")
}
func browseZIP() (string, error) {
	return browseFile("选择游戏存档 ZIP", "游戏存档 (*.zip)", "*.zip")
}
func browseFile(caption, label, pattern string) (string, error) {
	name := make([]uint16, 32768)
	filter := syscall.StringToUTF16(label)
	filter = append(filter[:len(filter)-1], 0)
	filter = append(filter, syscall.StringToUTF16(pattern)...)
	filter = append(filter, 0)
	title, _ := syscall.UTF16PtrFromString(caption)
	n := openFileName{Size: uint32(unsafe.Sizeof(openFileName{})), Filter: &filter[0], File: &name[0], MaxFile: uint32(len(name)), Title: title, Flags: 0x00001000 | 0x00000800 | 0x00080000 | 0x00000008}
	ok, _, _ := comdlg.NewProc("GetOpenFileNameW").Call(uintptr(unsafe.Pointer(&n)))
	if ok == 0 {
		code, _, _ := comdlg.NewProc("CommDlgExtendedError").Call()
		if code != 0 {
			return "", fmt.Errorf("文件选择失败，代码 %d", code)
		}
		return "", nil
	}
	return syscall.UTF16ToString(name), nil
}
func verifyWindowsInstaller(ctx context.Context, path string) (string, error) {
	script := "$ErrorActionPreference='Stop'; $s=Get-AuthenticodeSignature -LiteralPath '" + strings.ReplaceAll(path, "'", "''") + "'; [pscustomobject]@{Status=[string]$s.Status; Subject=[string]$s.SignerCertificate.Subject} | ConvertTo-Json -Compress"
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, e := cmd.Output()
	if e != nil {
		return "", e
	}
	var result struct{ Status, Subject string }
	if e = json.Unmarshal(out, &result); e != nil {
		return "", e
	}
	if result.Status != "Valid" || result.Subject == "" {
		return "", fmt.Errorf("Authenticode 状态：%s", result.Status)
	}
	return result.Subject, nil
}
func openInstaller(path string) error {
	verb, _ := syscall.UTF16PtrFromString("open")
	target, _ := syscall.UTF16PtrFromString(path)
	result, _, e := shell32.NewProc("ShellExecuteW").Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, 1)
	if result <= 32 {
		return fmt.Errorf("Windows 未能打开官方安装程序：%v（%d）", e, result)
	}
	return nil
}
