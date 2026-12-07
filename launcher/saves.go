package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ttzlpc/internal/savemanager"
)

type apiRequest struct {
	Path            string `json:"path"`
	ID              string `json:"id"`
	Kind            string `json:"kind"`
	Mode            string `json:"mode"`
	SourcePath      string `json:"sourcePath"`
	OriginalPath    string `json:"originalPath"`
	OriginalCatalog string `json:"originalCatalog"`
	PreviewID       string `json:"previewId"`
	Target          string `json:"target"`
	BackupID        string `json:"backupId"`
}

type pendingSave struct {
	id      string
	created time.Time
	plan    *savemanager.Plan
}

// The native runtime uses this exact data-root/package/profile layout.
func (a *app) saveProfileDir(id string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, p := range a.settings.Profiles {
		if p.ID != id {
			continue
		}
		if p.Game == nil {
			return "", errors.New("请先导入并启动这个游戏，进入主界面后退出")
		}
		pkg := p.Game.Package
		if pkg == "" || pkg == "." || pkg == ".." {
			return "", errors.New("游戏包名无效")
		}
		for _, c := range pkg {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_') {
				return "", errors.New("游戏包名无效")
			}
		}
		return filepath.Join(a.home, "games", id, "profiles", pkg, id), nil
	}
	return "", errors.New("请选择 TTZL 原版或 Crownless")
}

func (a *app) saveStatus() any {
	out := map[string]any{"profiles": []any{}}
	a.mu.Lock()
	for _, p := range a.settings.Profiles {
		if p.ID != "ttzl" || p.Game == nil {
			continue
		}
		// A filename, version string or ZIP header is not enough to select a
		// conversion table. Only suggest APKs whose tables were actually audited.
		switch p.Game.SHA256 {
		case "67beb3fc0783d908da71051b16fa2df8821e60ba28c3e9079add8cd9f9e7c947":
			out["suggestedOriginalCatalog"] = savemanager.Catalog296
		case "c1897b61c98bb30f9d00aaad19aa8ccb7f54732db2f6f8fc18855874988b6b0d":
			out["suggestedOriginalCatalog"] = savemanager.Catalog11181
		}
	}
	a.mu.Unlock()
	profiles := []any{}
	for _, id := range []string{"ttzl", "crownless"} {
		p := map[string]any{"id": id, "hasSave": false, "summary": []string{"还没有本机存档"}, "backup": nil, "backups": []savemanager.Backup{}}
		dir, err := a.saveProfileDir(id)
		if err == nil {
			if info, e := os.Stat(filepath.Join(dir, "headquarter.sav")); e == nil && info.Mode().IsRegular() && info.Size() > 0 {
				p["hasSave"] = true
				p["updatedAt"] = info.ModTime().UTC().Format(time.RFC3339)
				p["summary"] = []string{"已找到本机存档"}
			}
			backups, e := a.saves.ListBackups(savemanager.Target(id), dir)
			if e == nil && len(backups) > 0 {
				p["backups"] = backups
				b := backups[0]
				p["backup"] = map[string]any{"id": b.ID, "available": true, "createdAt": b.CreatedAt, "summary": []string{b.Reason}}
			} else if e != nil && !os.IsNotExist(e) {
				p["summary"] = []string{"存档备份读取失败：" + e.Error()}
			}
		}
		profiles = append(profiles, p)
	}
	out["profiles"] = profiles
	return out
}

// Save operations must keep the game-start barrier for their full duration.
// They are synchronous so a failed write cannot be reported as completed.
func (a *app) beginSaveOperation() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.idleLocked(); err != nil {
		return err
	}
	a.busy = true
	return nil
}
func (a *app) endSaveOperation() {
	a.mu.Lock()
	a.busy = false
	a.mu.Unlock()
}

func readSaveZIP(path string) ([]byte, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("请选择存档 ZIP")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > savemanager.MaxArchiveSize {
		return nil, errors.New("请选择正常的存档 ZIP，文件不能超过 129 MB")
	}
	b, err := io.ReadAll(io.LimitReader(f, savemanager.MaxArchiveSize+1))
	if err != nil {
		return nil, err
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) || int64(len(b)) != before.Size() {
		return nil, errors.New("读取时存档文件发生变化，请重新选择")
	}
	return b, nil
}

func (a *app) previewSave(req apiRequest) (any, error) {
	a.mu.Lock()
	a.savePreview = nil
	a.mu.Unlock()
	source, err := readSaveZIP(req.SourcePath)
	if err != nil {
		return nil, err
	}
	input := savemanager.ImportRequest{ZIP: source}
	switch req.Mode {
	case "original", "from-original", "crownless":
		input.Destination = savemanager.Crownless
		input.ExpectedSource = savemanager.Crownless
		if req.Mode == "from-original" {
			input.ExpectedSource = savemanager.Original
		} else if req.Mode == "original" {
			input.Destination = savemanager.Original
			input.ExpectedSource = savemanager.Original
			input.Operation = savemanager.DirectOriginal
		}
		input.ProfileDir, err = a.saveProfileDir(string(input.Destination))
		if err == nil {
			err = a.saves.Recover(input.Destination, input.ProfileDir)
		}
	case "to-original":
		input.Destination = savemanager.Original
		input.ExpectedSource = savemanager.Crownless
		input.OriginalCatalog = savemanager.Catalog(req.OriginalCatalog)
		input.OriginalZIP, err = readSaveZIP(req.OriginalPath)
	default:
		return nil, errors.New("请选择存档来源和要导入的游戏")
	}
	if err != nil {
		return nil, err
	}
	plan, err := a.saves.Preview(input)
	if err != nil {
		return nil, err
	}
	var random [24]byte
	if _, err = rand.Read(random[:]); err != nil {
		return nil, err
	}
	id := hex.EncodeToString(random[:])
	a.mu.Lock()
	a.savePreview = &pendingSave{id: id, created: time.Now(), plan: plan}
	a.mu.Unlock()
	progress := []any{}
	if m := plan.Preview.Merge; m != nil {
		for _, item := range []struct {
			label string
			value int
		}{{"新增通关记录", m.Added}, {"提高星数的关卡", m.Improved}, {"开放后续关卡", m.Unlocked}, {"开放章节", m.Chapters}, {"不兼容的来源关卡", m.Ignored}} {
			progress = append(progress, map[string]any{"label": item.label, "before": "—", "after": item.value})
		}
	}
	return map[string]any{"previewId": id, "allowed": true, "message": plan.Preview.Summary, "files": plan.Preview.Files, "progress": progress, "warnings": plan.Preview.Warnings}, nil
}

func (a *app) serveSaves(w http.ResponseWriter, r *http.Request, req apiRequest) {
	switch r.URL.Path {
	case "/api/saves/preview", "/api/saves/import", "/api/saves/export", "/api/saves/restore":
	default:
		apiError(w, 404, errors.New("没有这个存档接口"))
		return
	}
	if err := a.beginSaveOperation(); err != nil {
		apiError(w, http.StatusConflict, err)
		return
	}
	defer a.endSaveOperation()
	var result any = map[string]bool{"ok": true}
	var zip []byte
	var filename string
	var err error
	switch r.URL.Path {
	case "/api/saves/preview":
		result, err = a.previewSave(req)
	case "/api/saves/import":
		a.mu.Lock()
		pending := a.savePreview
		a.mu.Unlock()
		if pending == nil || pending.id != req.PreviewID || time.Since(pending.created) > 15*time.Minute {
			err = errors.New("存档预览已失效，请重新预览")
			break
		}
		if pending.plan.Preview.ExportOnly {
			zip, err = a.saves.ExportMerged(pending.plan)
			filename = "ew6_savegame_Purgatory.zip"
		} else {
			var backup *savemanager.Backup
			backup, err = a.saves.Apply(pending.plan)
			result = map[string]any{"ok": err == nil, "backup": backup}
		}
		if err == nil {
			a.mu.Lock()
			a.savePreview = nil
			a.mu.Unlock()
			if filename == "" {
				label := "Crownless"
				if pending.plan.Preview.Destination == savemanager.Original {
					label = "TTZL 原版"
				}
				a.event("存档已导入 " + label + "，导入前的存档已备份。")
			} else {
				a.event("原版进度存档已生成，两个输入文件均已保留。")
			}
		}
	case "/api/saves/export", "/api/saves/restore":
		var dir string
		dir, err = a.saveProfileDir(req.Target)
		if err != nil {
			break
		}
		target := savemanager.Target(req.Target)
		if err = a.saves.Recover(target, dir); err != nil {
			break
		}
		if r.URL.Path == "/api/saves/export" {
			zip, err = a.saves.Export(target, dir)
			filename = "ew6_savegame_Purgatory.zip"
			if target == savemanager.Crownless {
				filename = "ew6_savegame_Crownless.zip"
			}
		} else {
			id := req.BackupID
			if id == "" {
				var backups []savemanager.Backup
				backups, err = a.saves.ListBackups(target, dir)
				if err == nil && len(backups) == 0 {
					err = errors.New("还没有可恢复的存档备份")
				}
				if err != nil {
					break
				}
				id = backups[0].ID
			}
			var backup *savemanager.Backup
			backup, err = a.saves.Restore(target, dir, id)
			result = map[string]any{"ok": err == nil, "backup": backup}
			if err == nil {
				a.mu.Lock()
				a.savePreview = nil
				a.mu.Unlock()
				a.event("存档已恢复，恢复前的存档也已备份。")
			}
		}
	}
	if err != nil {
		apiError(w, http.StatusConflict, err)
		return
	}
	if filename != "" {
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
		http.ServeContent(w, r, filename, time.Time{}, bytes.NewReader(zip))
		return
	}
	apiJSON(w, result)
}
