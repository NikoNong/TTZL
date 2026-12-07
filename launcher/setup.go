package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

var officialSetupURLs = map[string]string{
	"mumu":     "https://mumu.nie.netease.com/api/dl/win?channel=gw-win",
	"ldplayer": "https://lddl01.ldmnq.com/downloader/ldplayerinst9.exe?n=ldplayer9_ld_412572_ld.exe",
}

func (a *app) setupRuntime(kind string) error {
	if runtime.GOOS != "windows" {
		return errors.New("自动准备运行环境需要在 Windows 电脑运行；当前环境未执行模拟器安装")
	}
	a.mu.Lock()
	running := a.runActive
	a.mu.Unlock()
	if running {
		return errors.New("请在本次游戏运行结束后安装或升级模拟器")
	}
	address, ok := officialSetupURLs[kind]
	if !ok {
		return errors.New("没有这个运行环境的官方安装入口")
	}
	ctx, cancel := context.WithTimeout(a.context, 10*time.Minute)
	defer cancel()
	dir := filepath.Join(a.home, "runtime-installers")
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	path := filepath.Join(dir, kind+"-official-"+time.Now().Format("20060102-150405")+".exe")
	a.event("正在从官方 HTTPS 入口下载运行环境安装程序。")
	client := http.Client{Timeout: 10 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 || r.URL.Scheme != "https" {
			return errors.New("安装程序下载跳转不符合 HTTPS 要求")
		}
		return nil
	}}
	request, e := http.NewRequestWithContext(ctx, "GET", address, nil)
	if e != nil {
		return e
	}
	response, e := client.Do(request)
	if e != nil {
		return e
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return fmt.Errorf("官方安装入口返回 HTTP %d，请使用页面上的官网入口", response.StatusCode)
	}
	const limit = 128 << 20
	if response.ContentLength > limit {
		return errors.New("官方入口现已返回超过128MiB的安装文件，请从官网完成安装后再检测环境")
	}
	temp, e := os.CreateTemp(dir, "download-*.part")
	if e != nil {
		return e
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	hash := sha256.New()
	n, e := io.Copy(io.MultiWriter(temp, hash), io.LimitReader(response.Body, limit+1))
	if e == nil {
		e = temp.Sync()
	}
	closeErr := temp.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	if n > limit {
		return errors.New("安装程序超出允许大小")
	}
	if n < 1024 {
		return errors.New("官方入口返回的文件过小，不执行")
	}
	if e = os.Rename(tempName, path); e != nil {
		return e
	}
	signature, e := verifyWindowsInstaller(ctx, path)
	if e != nil {
		return fmt.Errorf("下载已保留，但 Windows 签名检查未通过，不执行：%w", e)
	}
	a.mu.Lock()
	s := a.session
	a.mu.Unlock()
	if s != nil {
		s.Record("official-runtime-installer", map[string]any{"kind": kind, "bytes": n, "sha256": hex.EncodeToString(hash.Sum(nil)), "signature": signature})
	}
	if e = openInstaller(path); e != nil {
		return e
	}
	a.mu.Lock()
	a.message = "官方安装程序已打开。按 Windows 提示完成一次安装，然后点击“检测运行环境”。后续游戏更新不用重装模拟器。"
	a.mu.Unlock()
	a.event("已交给官方安装程序；启动器没有使用未核实的静默安装参数。")
	return nil
}
