package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"ttzlpc/internal/diagnostics"
	"ttzlpc/internal/runtimeadapter"
)

var packagePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)+$`)
var versionPattern = regexp.MustCompile(`\bversionCode=(\d+)`)

func (a *app) startGame() (err error) {
	a.mu.Lock()
	if a.runActive {
		a.mu.Unlock()
		return errors.New("本次游戏还在记录中")
	}
	p := *a.activeLocked()
	a.mu.Unlock()
	if p.APKPath == "" || p.Game == nil {
		return errors.New("请先导入实际游戏 APK")
	}
	// Re-read the original package every start. A player may replace it in place.
	if err = a.importAPK(p.APKPath); err != nil {
		return err
	}
	a.mu.Lock()
	p = *a.activeLocked()
	if err = a.runtimeConflictLocked(p.Runtime); err != nil {
		a.mu.Unlock()
		return err
	}
	a.mu.Unlock()
	if !packagePattern.MatchString(p.Game.Package) {
		return errors.New("APK 包名格式无效")
	}
	s, err := diagnostics.New(filepath.Join(a.home, "sessions"), map[string]any{"kind": "game-run", "appVersion": appVersion, "profile": p.ID, "game": p.Game, "runtime": p.Runtime})
	if err != nil {
		return err
	}
	a.mu.Lock()
	old := a.session
	a.session = s
	a.mu.Unlock()
	if old != nil {
		old.Finish("next-session", nil)
	}
	runCtx, cancel := context.WithCancel(a.context)
	done := make(chan struct{})
	var collectorDone chan struct{}
	a.mu.Lock()
	a.runCancel = cancel
	a.runDone = done
	a.runActive = true
	a.mu.Unlock()
	handedOff := false
	defer func() {
		if !handedOff {
			cancel()
			if collectorDone != nil {
				select {
				case <-collectorDone:
				case <-time.After(3 * time.Second):
				}
			}
			a.mu.Lock()
			a.runActive = false
			a.runCancel = nil
			a.mu.Unlock()
			if err != nil {
				s.Finish("startup-failed", map[string]string{"error": err.Error()})
			}
			close(done)
		}
	}()
	cfg := p.Runtime
	if cfg.Kind == "" {
		return errors.New("尚未选择运行环境。请安装或指定 MuMu / 雷电，再选择已有实例")
	}
	cfg.Trace = func(e runtimeadapter.CommandEvent) {
		if logErr := s.Record("runtime-command", e); logErr != nil {
			a.mu.Lock()
			a.logError = logErr.Error()
			a.mu.Unlock()
		}
	}
	prepCtx, prepCancel := context.WithTimeout(runCtx, 4*time.Minute)
	defer prepCancel()
	a.event("正在启动所选安卓实例；现有游戏与存档不会被清理。")
	if err = runtimeadapter.Start(prepCtx, &cfg); err != nil {
		return err
	}
	if err = runtimeadapter.WaitReady(prepCtx, &cfg); err != nil {
		return err
	}
	a.mu.Lock()
	if err = a.runtimeConflictLocked(cfg); err == nil {
		a.activeLocked().Runtime = cfg
		err = a.saveLocked()
	}
	a.mu.Unlock()
	if err != nil {
		return err
	}
	props := map[string]string{}
	for _, name := range []string{"ro.build.version.sdk", "ro.build.version.release", "ro.product.cpu.abilist", "ro.product.cpu.abi", "ro.dalvik.vm.native.bridge", "ro.opengles.version"} {
		var value string
		value, err = adbCapture(prepCtx, cfg, "shell", "getprop", name)
		if err != nil {
			return fmt.Errorf("无法读取安卓运行条件：%w", err)
		}
		props[name] = strings.TrimSpace(value)
	}
	if err = s.Record("android-environment", props); err != nil {
		return err
	}
	sdk, _ := strconv.Atoi(props["ro.build.version.sdk"])
	minimum := int(p.Game.MinSDK)
	if minimum < 24 {
		minimum = 24
	}
	if sdk < minimum {
		return fmt.Errorf("当前实例 Android API %d，游戏需要至少 API %d；请改选较新的安卓实例", sdk, minimum)
	}
	supported := props["ro.product.cpu.abilist"] + "," + props["ro.product.cpu.abi"]
	if !hasCompatibleABI(p.Game.ABIs, supported) {
		return fmt.Errorf("当前实例未声明游戏所需的 %s 支持，已停止安装；请选择能运行 ARM64 游戏的 64 位实例", strings.Join(p.Game.ABIs, " / "))
	}
	filter := diagnostics.NewLogcatFilter(p.Game.Package)
	collectorDone = make(chan struct{})
	go a.collectLogcat(runCtx, cfg, s, filter, collectorDone)
	details, probeErr := adbCapture(prepCtx, cfg, "shell", "dumpsys", "package", p.Game.Package)
	if probeErr != nil {
		return fmt.Errorf("无法确认当前安装，未尝试覆盖：%w", probeErr)
	}
	currentVersion, installed := installedVersion(details)
	if installed && currentVersion > p.Game.VersionCode {
		return fmt.Errorf("模拟器中已有更新的版本 %d，已阻止把它降到 %d", currentVersion, p.Game.VersionCode)
	}
	if err = s.Record("installed-before", map[string]any{"present": installed, "versionCode": currentVersion}); err != nil {
		return err
	}
	a.mu.Lock()
	record, recorded := a.activeLocked().Installed[runtimeKey(cfg)]
	a.mu.Unlock()
	needsInstall := !installed || currentVersion != p.Game.VersionCode || !recorded || record.SHA256 != p.Game.SHA256
	if needsInstall {
		df, _ := adbCapture(prepCtx, cfg, "shell", "df", "-k", "/data")
		if e := s.Record("storage-before-install", map[string]string{"df": df}); e != nil {
			return e
		}
		if free, ok := freeDataBytes(df); ok && free < p.Game.Bytes*2+(512<<20) {
			return fmt.Errorf("安卓实例剩余空间约 %.1f GiB，安装此包建议预留 %.1f GiB；未删除任何数据", float64(free)/(1<<30), float64(p.Game.Bytes*2+(512<<20))/(1<<30))
		}
		a.event("正在覆盖安装原始 APK（install -r），保留原应用数据；首次安装大包可能需要几分钟。")
		installCtx, stop := context.WithTimeout(runCtx, 20*time.Minute)
		err = runtimeadapter.Install(installCtx, cfg, p.APKPath)
		stop()
		if err != nil {
			return fmt.Errorf("安装未成功，原安装和存档未清理：%w", err)
		}
		check, checkErr := adbCapture(runCtx, cfg, "shell", "dumpsys", "package", p.Game.Package)
		if checkErr != nil {
			return fmt.Errorf("安装后的版本尚未确认：%w", checkErr)
		}
		code, ok := installedVersion(check)
		if !ok || code != p.Game.VersionCode {
			return errors.New("安装命令已返回，但安卓中的版本与所选 APK 不一致；停止启动并保留诊断")
		}
		a.mu.Lock()
		a.activeLocked().Installed[runtimeKey(cfg)] = installedRecord{p.Game.Package, p.Game.VersionCode, p.Game.SHA256, p.Game.Signers, time.Now().UTC().Format(time.RFC3339)}
		err = a.saveLocked()
		a.mu.Unlock()
		if err != nil {
			return err
		}
		a.event("覆盖安装后的版本已确认。")
	} else {
		a.event("当前安装与上次记录一致，直接启动游戏。")
	}
	launchCtx, launchCancel := context.WithTimeout(runCtx, 90*time.Second)
	err = runtimeadapter.Launch(launchCtx, cfg, p.Game.Package, p.Game.LaunchActivity)
	launchCancel()
	if err != nil {
		return err
	}
	a.event("启动命令已发送，正在确认游戏进程；日志持续记录中。")
	a.mu.Lock()
	a.message = "已发送启动命令；等待游戏进程。"
	a.mu.Unlock()
	handedOff = true
	go a.monitorGame(runCtx, cancel, cfg, p.Game.Package, s, filter, collectorDone, done)
	return nil
}
func hasCompatibleABI(required []string, supported string) bool {
	if len(required) == 0 {
		return true
	}
	set := map[string]bool{}
	for _, v := range strings.Split(supported, ",") {
		set[strings.TrimSpace(v)] = true
	}
	for _, v := range required {
		if set[v] {
			return true
		}
	}
	return false
}
func installedVersion(text string) (uint64, bool) {
	m := versionPattern.FindStringSubmatch(text)
	if len(m) != 2 {
		return 0, false
	}
	n, e := strconv.ParseUint(m[1], 10, 64)
	return n, e == nil
}
func freeDataBytes(output string) (int64, bool) {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		fields := strings.Fields(lines[i])
		if len(fields) < 5 {
			continue
		}
		n, e := strconv.ParseInt(fields[3], 10, 64)
		if e == nil && n >= 0 && n < 1<<50 {
			return n * 1024, true
		}
	}
	return 0, false
}

type cappedBuffer struct {
	bytes.Buffer
	max int
	cut bool
}

func (b *cappedBuffer) Write(data []byte) (int, error) {
	original := len(data)
	remaining := b.max - b.Len()
	if remaining < 0 {
		remaining = 0
	}
	if len(data) > remaining {
		data = data[:remaining]
		b.cut = true
	}
	b.Buffer.Write(data)
	return original, nil
}
func adbCapture(ctx context.Context, cfg runtimeadapter.Config, args ...string) (string, error) {
	commandCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := runtimeadapter.ADBCommand(commandCtx, cfg, args...)
	output := &cappedBuffer{max: 4 << 20}
	cmd.Stdout = output
	cmd.Stderr = output
	e := cmd.Run()
	if e != nil {
		return output.String(), fmt.Errorf("ADB %s：%w；%s", strings.Join(args, " "), e, strings.TrimSpace(output.String()))
	}
	if output.cut {
		return output.String(), errors.New("ADB 返回内容超过上限，未用截断结果做安装决策")
	}
	return output.String(), nil
}
func (a *app) collectLogcat(ctx context.Context, cfg runtimeadapter.Config, s *diagnostics.Session, filter *diagnostics.LogcatFilter, done chan struct{}) {
	defer close(done)
	cmd := runtimeadapter.ADBCommand(ctx, cfg, "logcat", "-v", "threadtime", "-b", "main", "-b", "system", "-b", "crash", "-T", "1")
	stdout, e := cmd.StdoutPipe()
	if e != nil {
		a.logProblem(s, e)
		return
	}
	stderr := &cappedBuffer{max: 256 << 10}
	cmd.Stderr = stderr
	if e = cmd.Start(); e != nil {
		a.logProblem(s, e)
		return
	}
	scan := bufio.NewScanner(stdout)
	scan.Buffer(make([]byte, 4096), 256<<10)
	for scan.Scan() {
		line := scan.Text()
		if filter.Allow(line) {
			if e = s.AppendLog(line); e != nil {
				if errors.Is(e, diagnostics.ErrLineTruncated) {
					continue
				}
				if !errors.Is(e, diagnostics.ErrSessionFinished) {
					a.logProblem(s, e)
				}
				if cmd.Process != nil {
					cmd.Process.Kill()
				}
				break
			}
		}
	}
	if scan.Err() != nil && ctx.Err() == nil {
		a.logProblem(s, scan.Err())
		if cmd.Process != nil {
			cmd.Process.Kill()
		}
	}
	if ctx.Err() != nil && cmd.Process != nil {
		cmd.Process.Kill()
	}
	e = cmd.Wait()
	if e != nil && ctx.Err() == nil {
		a.logProblem(s, fmt.Errorf("logcat 已停止：%v %s", e, stderr.String()))
	}
}
func (a *app) logProblem(s *diagnostics.Session, e error) {
	s.Record("log-capture-error", map[string]string{"error": e.Error()})
	a.mu.Lock()
	a.logError = e.Error()
	a.mu.Unlock()
	a.event("运行日志采集出现问题：" + e.Error())
}
func (a *app) monitorGame(ctx context.Context, cancel context.CancelFunc, cfg runtimeadapter.Config, pkg string, s *diagnostics.Session, filter *diagnostics.LogcatFilter, collectorDone chan struct{}, done chan struct{}) {
	defer cancel()
	seen := false
	misses := 0
	failures := 0
	started := time.Now()
	result := "monitor-stopped"
	reason := "用户结束记录或启动器关闭；未强制退出游戏。"
	timer := time.NewTicker(2 * time.Second)
	defer timer.Stop()
	defer func() {
		cancel()
		select {
		case <-collectorDone:
		case <-time.After(3 * time.Second):
		}
		s.Finish(result, map[string]any{"reason": reason, "observedGameProcess": seen})
		a.mu.Lock()
		if a.session == s {
			a.runActive = false
			a.runCancel = nil
			a.message = reason
		}
		a.mu.Unlock()
		a.event(reason)
		close(done)
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			out, e := adbCapture(ctx, cfg, "shell", "pidof", pkg)
			// pidof normally returns exit status 1 when the package is not running.
			if e != nil && !pidAbsent(out, e) {
				failures++
				s.Record("process-probe-error", map[string]string{"error": e.Error()})
				if failures >= 5 {
					result = "connection-lost"
					reason = "无法继续确认游戏进程状态，已保留此前日志；不能据此认定游戏崩溃。"
					return
				}
				continue
			}
			failures = 0
			pids := strings.Fields(strings.TrimSpace(out))
			valid := []string{}
			for _, pid := range pids {
				if n, e := strconv.Atoi(pid); e == nil && n > 0 {
					valid = append(valid, pid)
				}
			}
			if len(valid) > 0 {
				filter.SetMainPIDs(valid...)
				misses = 0
				if !seen {
					seen = true
					a.mu.Lock()
					a.message = "游戏进程运行中；本次运行日志持续保存。"
					a.mu.Unlock()
					a.event("游戏进程已启动，正在记录日志。")
				}
				continue
			}
			processes, psErr := adbCapture(ctx, cfg, "shell", "ps", "-A", "-o", "PID,NAME")
			children := packageChildPIDs(processes, pkg)
			if psErr == nil && len(children) > 0 {
				filter.SetPIDs(children...)
				a.mu.Lock()
				a.message = "游戏的存档检查或辅助窗口仍在运行，继续记录日志。"
				a.mu.Unlock()
				misses = 0
				continue
			}
			misses++
			if seen && misses >= 3 {
				result = "process-exited"
				reason = "游戏进程已退出，本次日志已保存；正常退出与崩溃需结合日志判断。"
				return
			}
			if !seen && time.Since(started) > 35*time.Second {
				result = "launch-unconfirmed"
				reason = "启动后未能确认游戏进程。请导出诊断；可能是启动即退，也可能是系统尚未完成启动。"
				return
			}
		}
	}
}
func packageChildPIDs(output, pkg string) []string {
	out := []string{}
	for _, line := range strings.Split(output, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		if n, e := strconv.Atoi(f[0]); e == nil && n > 0 && strings.HasPrefix(f[1], pkg+":") {
			out = append(out, f[0])
		}
	}
	return out
}
func pidAbsent(output string, err error) bool {
	var exit *exec.ExitError
	return strings.TrimSpace(output) == "" && errors.As(err, &exit) && exit.ExitCode() == 1
}
func (a *app) stopMonitor() error {
	a.mu.Lock()
	cancel := a.runCancel
	a.mu.Unlock()
	if cancel == nil {
		return errors.New("当前没有运行中的游戏记录")
	}
	cancel()
	return nil
}

func (a *app) prepareExport() (string, string, error) {
	outDir := filepath.Join(a.home, "exports")
	if e := os.MkdirAll(outDir, 0700); e != nil {
		return "", "", e
	}
	dest := filepath.Join(outDir, "TTZL-Diagnostics-"+time.Now().Format("20060102-150405.000000000")+".zip")
	path, e := diagnostics.Export(filepath.Join(a.home, "sessions"), dest)
	if path == "" {
		return "", "", e
	}
	warning := ""
	if e != nil {
		warning = e.Error()
		a.event("诊断包已导出，但有部分内容未收入；详见包内导出报告：" + e.Error())
	} else {
		a.event("诊断包已导出到本机；没有自动上传。")
	}
	return path, warning, nil
}
