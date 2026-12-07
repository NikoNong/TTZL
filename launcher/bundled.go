package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"ttzlpc/internal/bundledruntime"
	"ttzlpc/internal/diagnostics"
	"ttzlpc/internal/savemanager"
)

func (a *app) configureBundle(dir string) {
	info, err := bundledruntime.Inspect(dir)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.bundleDir = dir
	a.bundleInfo = info
	a.bundleError = ""
	if err != nil {
		a.bundleError = "运行文件不完整，请重新解压安装包。"
	}
}

// startBundledGame is the sole product launch path. The runtime is part of
// the distribution; no separately installed emulator participates.
func (a *app) startBundledGame() error {
	a.mu.Lock()
	if a.runActive || a.closing {
		a.mu.Unlock()
		return errors.New("游戏还在运行，请先退出游戏")
	}
	p := *a.activeLocked()
	dir := a.bundleDir
	a.mu.Unlock()
	if p.APKPath == "" || p.Game == nil {
		return errors.New("请先导入游戏包")
	}
	// Covering the source on disk is an update. APKS runs use a private
	// snapshot: updates to the user's source cannot mix the base and split while
	// Lunaria installs them. Verify every APK again before opening save data.
	launchPath, expectedHash := p.APKPath, ""
	cleanup := func() {}
	if strings.EqualFold(filepath.Ext(p.APKPath), ".apks") {
		var err error
		launchPath, expectedHash, cleanup, err = snapshotGameSet(p.APKPath, filepath.Join(a.home, "set-cache"))
		if err != nil {
			return err
		}
	}
	cleanupOnError := true
	defer func() {
		if cleanupOnError {
			cleanup()
		}
	}()
	if err := a.importGameFile(p.APKPath, launchPath, expectedHash); err != nil {
		return err
	}
	a.configureBundle(dir)
	a.mu.Lock()
	info, bundleErr := a.bundleInfo, a.bundleError
	p = *a.activeLocked()
	a.mu.Unlock()
	if !info.Ready {
		return errors.New(bundleErr)
	}
	profileDir, err := a.saveProfileDir(p.ID)
	if err != nil {
		return err
	}
	if err = a.saves.Recover(savemanager.Target(p.ID), profileDir); err != nil {
		return fmt.Errorf("存档恢复未完成，暂不启动游戏：%w", err)
	}
	s, err := diagnostics.New(filepath.Join(a.home, "sessions"), map[string]any{
		"kind": "game-run", "appVersion": appVersion, "profile": p.ID,
		"game": p.Game, "engine": "Lunaria", "runtime": info,
	})
	if err != nil {
		return fmt.Errorf("无法创建运行日志：%w", err)
	}
	done := make(chan struct{})
	a.mu.Lock()
	old := a.session
	a.session, a.runDone = s, done
	a.runCancel = nil // Exiting the launcher must not force-stop an unsaved game.
	a.runActive = true
	a.message = "正在打开游戏…"
	a.mu.Unlock()
	if old != nil {
		old.Finish("next-session", nil)
	}
	a.event("正在打开游戏…")
	process, err := bundledruntime.Start(bundledruntime.Config{
		BundleDir: dir, APKPath: launchPath,
		DataDir: filepath.Join(a.home, "games", p.ID), Profile: p.ID,
		VerifiedAPKHash: p.Game.SHA256,
	}, func(line string) {
		if e := s.AppendLog(line); e != nil && !errors.Is(e, diagnostics.ErrLineTruncated) {
			a.mu.Lock()
			a.logError = e.Error()
			a.mu.Unlock()
		}
	})
	if err != nil {
		s.Finish("startup-failed", map[string]string{"error": err.Error()})
		a.mu.Lock()
		a.runActive = false
		a.mu.Unlock()
		close(done)
		return fmt.Errorf("游戏未能启动：%w", err)
	}
	s.Record("runtime-started", map[string]int{"pid": process.PID})
	a.mu.Lock()
	a.message = "游戏运行中。"
	a.mu.Unlock()
	cleanupOnError = false
	go func() {
		defer close(done)
		defer cleanup()
		runErr := process.Wait() // Includes the final buffered output.
		code, _ := process.ExitCode()
		result, message := "exited", "游戏已退出，日志已保存。"
		details := map[string]any{"pid": process.PID, "exitCode": code}
		if runErr != nil {
			result, message = "runtime-error", "游戏异常退出，日志已保存。"
			details["error"] = runErr.Error()
		}
		finishErr := s.Finish(result, details)
		a.mu.Lock()
		a.runActive = false
		a.message = message
		if finishErr != nil {
			a.logError = finishErr.Error()
		}
		// Keep the completed run selected for immediate export. A subsequent
		// operation will create its own launcher session via event().
		a.events = append(a.events, event{time.Now().Format("15:04:05"), message})
		a.mu.Unlock()
	}()
	return nil
}
