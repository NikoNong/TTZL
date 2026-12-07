//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

var user32 = syscall.NewLazyDLL("user32.dll")
var kernel32 = syscall.NewLazyDLL("kernel32.dll")
var createWindow = user32.NewProc("CreateWindowExW")
var defWindowProc = user32.NewProc("DefWindowProcW")
var postMessage = user32.NewProc("PostMessageW")
var setText = user32.NewProc("SetWindowTextW")
var sendMessage = user32.NewProc("SendMessageW")
var destroyWindow = user32.NewProc("DestroyWindow")
var showWindow = user32.NewProc("ShowWindow")

const wmProgress = 0x8001
const wmReady = 0x8002
const wmDone = 0x8003

var cancelRequested atomic.Bool
var labelHandle, progressHandle uintptr
var finished = make(chan installResult, 1)

type installResult struct {
	code    int
	message string
}
type point struct{ X, Y int32 }
type winMessage struct {
	Hwnd           uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	Pt             point
	Private        uint32
}
type windowClass struct {
	Size, Style                        uint32
	Proc                               uintptr
	ClsExtra, WndExtra                 int32
	Instance, Icon, Cursor, Background uintptr
	MenuName, ClassName                *uint16
	SmallIcon                          uintptr
}

func utf(s string) *uint16 { p, _ := syscall.UTF16PtrFromString(s); return p }
func message(text string) {
	user32.NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(utf(text))), uintptr(unsafe.Pointer(utf("TTZL Desktop 安装"))), 0x10)
}
func winProc(hwnd uintptr, msg uint32, wparam, lparam uintptr) uintptr {
	switch msg {
	case 0x10:
		cancelRequested.Store(true)
		setText.Call(labelHandle, uintptr(unsafe.Pointer(utf("正在取消，请稍等…"))))
		return 0
	case 2:
		user32.NewProc("PostQuitMessage").Call(0)
		return 0
	case wmProgress:
		sendMessage.Call(progressHandle, 0x0402, wparam, 0)
		setText.Call(labelHandle, uintptr(unsafe.Pointer(utf(fmt.Sprintf("正在准备游戏文件… %d%%", wparam)))))
		return 0
	case wmReady:
		showWindow.Call(hwnd, 0)
		return 0
	case wmDone:
		result := <-finished
		if result.message != "" {
			message(result.message)
		}
		exitCode = result.code
		destroyWindow.Call(hwnd)
		return 0
	}
	v, _, _ := defWindowProc.Call(hwnd, uintptr(msg), wparam, lparam)
	return v
}

var exitCode int

func progressWindow() (uintptr, error) {
	module, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)
	cursor, _, _ := user32.NewProc("LoadCursorW").Call(0, 32512)
	wc := windowClass{Proc: syscall.NewCallback(winProc), Instance: module, Cursor: cursor, Background: 16, ClassName: utf("TTZLDesktopPrepare")}
	wc.Size = uint32(unsafe.Sizeof(wc))
	if ok, _, _ := user32.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&wc))); ok == 0 {
		return 0, errors.New("window registration")
	}
	// Standard controls; no shell, browser, webview, or command window.
	type initControls struct{ Size, Classes uint32 }
	ic := initControls{8, 0x20}
	syscall.NewLazyDLL("comctl32.dll").NewProc("InitCommonControlsEx").Call(uintptr(unsafe.Pointer(&ic)))
	sx, _, _ := user32.NewProc("GetSystemMetrics").Call(0)
	sy, _, _ := user32.NewProc("GetSystemMetrics").Call(1)
	hwnd, _, _ := createWindow.Call(0, uintptr(unsafe.Pointer(wc.ClassName)), uintptr(unsafe.Pointer(utf("TTZL Desktop 安装"))), 0x00c80000, uintptr((int(sx)-480)/2), uintptr((int(sy)-170)/2), 480, 170, 0, 0, module, 0)
	if hwnd == 0 {
		return 0, errors.New("window creation")
	}
	labelHandle, _, _ = createWindow.Call(0, uintptr(unsafe.Pointer(utf("STATIC"))), uintptr(unsafe.Pointer(utf("正在准备游戏文件…"))), 0x50000000, 24, 25, 424, 25, hwnd, 0, module, 0)
	progressHandle, _, _ = createWindow.Call(0, uintptr(unsafe.Pointer(utf("msctls_progress32"))), 0, 0x50000000, 24, 68, 424, 22, hwnd, 0, module, 0)
	if labelHandle == 0 || progressHandle == 0 {
		destroyWindow.Call(hwnd)
		return 0, errors.New("controls")
	}
	font, _, _ := syscall.NewLazyDLL("gdi32.dll").NewProc("GetStockObject").Call(17)
	sendMessage.Call(labelHandle, 0x0030, font, 1)
	sendMessage.Call(progressHandle, 0x0406, 0, 100)
	showWindow.Call(hwnd, 1)
	user32.NewProc("UpdateWindow").Call(hwnd)
	return hwnd, nil
}
func cleanTemp(path string) error {
	var err error
	for i := 0; i < 8; i++ {
		err = os.RemoveAll(path)
		if err == nil {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return err
}
func runInstallation(hwnd uintptr) (result installResult) {
	result = installResult{code: 1}
	executable, e := os.Executable()
	if e != nil {
		return installResult{1, "没能读取安装包，请重新打开后再试。"}
	}
	self, e := os.Open(executable)
	if e != nil {
		return installResult{1, "没能读取安装包，请重新打开后再试。"}
	}
	defer self.Close()
	info, e := self.Stat()
	if e != nil {
		return installResult{1, "没能读取安装包，请重新打开后再试。"}
	}
	payload, e := readBundle(self, info.Size(), expectedManifestSHA)
	if e != nil {
		return installResult{1, "安装包不完整或已损坏，请重新下载。"}
	}
	temp, e := os.MkdirTemp("", "TTZL-Desktop-安装-")
	if e != nil {
		return installResult{1, "没能创建临时文件夹，请检查磁盘空间后重试。"}
	}
	defer func() {
		if e := cleanTemp(temp); e != nil && result.message == "" {
			result.message = "安装已结束，临时文件还被占用。关闭安装窗口后，可删除这个文件夹：\n\n" + temp
		}
	}()
	var free uint64
	ok, _, _ := kernel32.NewProc("GetDiskFreeSpaceExW").Call(uintptr(unsafe.Pointer(utf(temp))), uintptr(unsafe.Pointer(&free)), 0, 0)
	if ok != 0 && free < payload.manifest.PayloadBytes+(128<<20) {
		return installResult{1, "临时空间不够，请腾出至少 3 GB 后再试。"}
	}
	last := -1
	e = payload.extract(temp, func(done, total uint64) error {
		if cancelRequested.Load() {
			return errCancelled
		}
		p := int(done * 100 / total)
		if p != last {
			last = p
			postMessage.Call(hwnd, wmProgress, uintptr(p), 0)
		}
		return nil
	})
	if errors.Is(e, errCancelled) {
		return installResult{1, ""}
	}
	if errors.Is(e, errInvalidBundle) {
		return installResult{1, "安装包校验没通过，请重新下载。"}
	}
	if e != nil {
		return installResult{1, "游戏文件没能写入。请检查磁盘空间后重试。"}
	}
	if cancelRequested.Load() {
		return installResult{1, ""}
	}
	postMessage.Call(hwnd, wmReady, 0, 0)
	// Go uses wide Windows APIs and quotes this path. No cmd.exe and no hidden NSIS UI.
	cmd := exec.Command(filepath.Join(temp, "Setup.exe"))
	cmd.Dir = temp
	if e = cmd.Start(); e != nil {
		return installResult{1, "安装程序没能启动，请重新打开安装包再试。"}
	}
	if e = cmd.Wait(); e != nil {
		if status, ok := e.(*exec.ExitError); ok {
			return installResult{status.ExitCode(), ""}
		}
		return installResult{1, "安装程序意外退出，请再试一次。"}
	}
	return installResult{0, ""}
}
func main() {
	runtime.LockOSThread()
	hwnd, e := progressWindow()
	if e != nil {
		message("安装窗口没能打开，请重新运行安装包。")
		os.Exit(1)
	}
	go func() { result := runInstallation(hwnd); finished <- result; postMessage.Call(hwnd, wmDone, 0, 0) }()
	var msg winMessage
	for {
		r, _, _ := user32.NewProc("GetMessageW").Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		user32.NewProc("TranslateMessage").Call(uintptr(unsafe.Pointer(&msg)))
		user32.NewProc("DispatchMessageW").Call(uintptr(unsafe.Pointer(&msg)))
	}
	os.Exit(exitCode)
}
