package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"ttzlpc/internal/apkmeta"
	"ttzlpc/internal/bundledruntime"
	"ttzlpc/internal/diagnostics"
	"ttzlpc/internal/runtimeadapter"
	"ttzlpc/internal/savemanager"
)

type installedRecord struct {
	Package     string   `json:"package"`
	VersionCode uint64   `json:"versionCode"`
	SHA256      string   `json:"sha256"`
	Signers     []string `json:"signers"`
	UpdatedAt   string   `json:"updatedAt"`
}
type profile struct {
	ID        string                     `json:"id"`
	Label     string                     `json:"label"`
	APKPath   string                     `json:"apkPath"`
	Game      *apkmeta.Info              `json:"game"`
	Runtime   runtimeadapter.Config      `json:"runtime"`
	Installed map[string]installedRecord `json:"installed"`
	Warnings  []string                   `json:"warnings"`
}
type settings struct {
	ActiveProfile string    `json:"activeProfile"`
	Profiles      []profile `json:"profiles"`
}
type event struct {
	Time    string `json:"time"`
	Message string `json:"message"`
}
type app struct {
	mu                         sync.Mutex
	context                    context.Context
	home, gameDir, token, host string
	settings                   settings
	busy                       bool
	message                    string
	events                     []event
	runtimes                   []runtimeadapter.Config
	instances                  []runtimeadapter.Instance
	session                    *diagnostics.Session
	runCancel                  context.CancelFunc
	runDone                    chan struct{}
	closing                    bool
	runActive                  bool
	quit                       func()
	logError                   string
	bundleDir                  string
	bundleInfo                 bundledruntime.Info
	bundleError                string
	verifySigners              func(string) ([]string, error)
	saves                      *savemanager.Manager
	savePreview                *pendingSave
}

func newApp(ctx context.Context, home, gameDir, token, host string) (*app, error) {
	a := &app{context: ctx, home: home, gameDir: gameDir, token: token, host: host, message: "请选择游戏。", events: []event{}, runtimes: []runtimeadapter.Config{}, instances: []runtimeadapter.Instance{}, verifySigners: apkmeta.VerifySigners}
	path := filepath.Join(home, "settings.json")
	b, e := os.ReadFile(path)
	if e == nil {
		if len(b) > 4<<20 {
			return nil, errors.New("启动器设置文件异常过大")
		}
		if e = json.Unmarshal(b, &a.settings); e != nil {
			return nil, fmt.Errorf("设置文件无法读取，原文件已保留：%w", e)
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	if len(a.settings.Profiles) == 0 {
		a.settings = settings{ActiveProfile: "ttzl", Profiles: []profile{{ID: "ttzl", Label: "TTZL 原版", Installed: map[string]installedRecord{}, Warnings: []string{}}, {ID: "crownless", Label: "Crownless", Installed: map[string]installedRecord{}, Warnings: []string{}}}}
	}
	if a.settings.ActiveProfile != "ttzl" && a.settings.ActiveProfile != "crownless" {
		return nil, errors.New("设置中的游戏入口无效")
	}
	profileIDs := map[string]bool{}
	for i := range a.settings.Profiles {
		p := &a.settings.Profiles[i]
		if p.ID != "ttzl" && p.ID != "crownless" {
			return nil, errors.New("设置包含未知游戏入口")
		}
		if profileIDs[p.ID] {
			return nil, errors.New("游戏入口配置重复，原设置文件已保留")
		}
		profileIDs[p.ID] = true
		if p.Installed == nil {
			p.Installed = map[string]installedRecord{}
		}
		if p.Warnings == nil {
			p.Warnings = []string{}
		}
	}
	if len(a.settings.Profiles) != 2 {
		return nil, errors.New("需要两个独立的游戏入口配置")
	}
	if !profileIDs[a.settings.ActiveProfile] {
		return nil, errors.New("当前游戏入口缺失，原设置文件已保留")
	}
	for _, id := range []string{"ttzl", "crownless"} {
		if e = os.MkdirAll(filepath.Join(gameDir, id), 0700); e != nil {
			a.message = "游戏包目录不可写，仍可从其他目录导入游戏包。"
		}
	}
	s, e := diagnostics.New(filepath.Join(home, "sessions"), map[string]any{"appVersion": appVersion, "hostOS": runtime.GOOS, "hostArch": runtime.GOARCH, "kind": "launcher-session"})
	if e != nil {
		return nil, fmt.Errorf("无法创建运行日志：%w", e)
	}
	a.session = s
	a.saves, e = savemanager.New(savemanager.Options{
		BackupDir: filepath.Join(home, "save-backups"),
		IsRunning: func(savemanager.Target) bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.runActive
		},
	})
	if e != nil {
		s.Finish("startup-failed", nil)
		return nil, e
	}
	a.event("启动器已打开。")
	if executable, err := os.Executable(); err == nil {
		a.configureBundle(filepath.Join(filepath.Dir(executable), "runtime"))
	}
	return a, nil
}
func writeJSON(path string, value any) error {
	b, e := json.MarshalIndent(value, "", "  ")
	if e != nil {
		return e
	}
	if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	tmp, e := os.CreateTemp(filepath.Dir(path), ".ttzl-config-*")
	if e != nil {
		return e
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, e = tmp.Write(append(b, '\n')); e == nil {
		e = tmp.Sync()
	}
	closeErr := tmp.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(name, path)
}
func (a *app) saveLocked() error {
	return writeJSON(filepath.Join(a.home, "settings.json"), a.settings)
}
func (a *app) activeLocked() *profile {
	for i := range a.settings.Profiles {
		if a.settings.Profiles[i].ID == a.settings.ActiveProfile {
			return &a.settings.Profiles[i]
		}
	}
	panic("profile invariant")
}
func (a *app) event(message string) {
	a.mu.Lock()
	a.events = append(a.events, event{time.Now().Format("15:04:05"), message})
	if len(a.events) > 100 {
		a.events = a.events[len(a.events)-100:]
	}
	s := a.session
	closing := a.closing
	a.mu.Unlock()
	if closing {
		return
	}
	if s != nil {
		if e := s.Record("launcher", map[string]string{"message": message}); e != nil {
			if errors.Is(e, diagnostics.ErrSessionFinished) {
				a.mu.Lock()
				if a.session == s {
					next, nerr := diagnostics.New(filepath.Join(a.home, "sessions"), map[string]any{"kind": "launcher-session", "previousRun": s.ID, "appVersion": appVersion})
					if nerr == nil {
						a.session = next
						s = next
					} else {
						a.logError = nerr.Error()
						s = nil
					}
				} else {
					s = a.session
				}
				a.mu.Unlock()
				if s != nil {
					s.Record("launcher", map[string]string{"message": message})
				}
			} else {
				a.mu.Lock()
				a.logError = e.Error()
				a.mu.Unlock()
			}
		}
	}
}
func (a *app) status() any {
	a.mu.Lock()
	defer a.mu.Unlock()
	sid := ""
	if a.session != nil {
		sid = a.session.ID
	}
	verify := ""
	if a.logError != "" {
		verify += " 日志写入出现错误：" + a.logError
	}
	// Encode while holding the lock so a new profile import cannot race the response.
	out := map[string]any{"appVersion": appVersion, "platform": runtime.GOOS, "busy": a.busy, "message": a.message, "activeProfile": a.settings.ActiveProfile, "profiles": a.settings.Profiles, "events": a.events, "currentSession": sid, "runActive": a.runActive, "gameDirectory": filepath.Join(a.gameDir, a.settings.ActiveProfile), "dataDirectory": a.home, "verification": verify, "runtimeMode": "bundled", "bundledRuntime": map[string]any{"ready": a.bundleInfo.Ready, "engine": "Lunaria", "error": a.bundleError}}
	b, _ := json.Marshal(out)
	return json.RawMessage(b)
}
func (a *app) operation(label string, fn func() error) error {
	a.mu.Lock()
	if a.closing || a.runActive {
		a.mu.Unlock()
		return errors.New("请先退出游戏")
	}
	if a.busy {
		a.mu.Unlock()
		return errors.New("上一项操作还在进行，请稍候")
	}
	a.busy = true
	a.message = label
	a.mu.Unlock()
	a.event(label)
	go func() {
		err := fn()
		a.mu.Lock()
		a.busy = false
		if err != nil {
			a.message = err.Error()
		}
		a.mu.Unlock()
		if err != nil {
			a.event("未完成：" + err.Error())
		}
	}()
	return nil
}
func (a *app) idleLocked() error {
	if a.closing {
		return errors.New("启动器正在退出")
	}
	if a.runActive {
		return errors.New("游戏还在运行，请先退出游戏")
	}
	if a.busy {
		return errors.New("当前操作尚未完成")
	}
	return nil
}
func (a *app) setProfile(id string) error {
	if id != "ttzl" && id != "crownless" {
		return errors.New("未知游戏入口")
	}
	a.mu.Lock()
	if e := a.idleLocked(); e != nil {
		a.mu.Unlock()
		return e
	}
	a.settings.ActiveProfile = id
	a.instances = []runtimeadapter.Instance{}
	e := a.saveLocked()
	a.mu.Unlock()
	if e == nil {
		a.event("已切换游戏。")
	}
	return e
}

type gameFile struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

func (a *app) gameFiles() ([]gameFile, error) {
	a.mu.Lock()
	dir := filepath.Join(a.gameDir, a.settings.ActiveProfile)
	a.mu.Unlock()
	entries, e := os.ReadDir(dir)
	if os.IsNotExist(e) {
		return []gameFile{}, nil
	}
	if e != nil {
		return nil, e
	}
	out := []gameFile{}
	for _, entry := range entries {
		if len(out) >= 1000 {
			break
		}
		if entry.IsDir() || !isGameFile(entry.Name()) {
			continue
		}
		info, e := entry.Info()
		if e != nil {
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		out = append(out, gameFile{filepath.Join(dir, entry.Name()), entry.Name(), info.Size()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
func (a *app) autoImport() {
	a.mu.Lock()
	path := a.activeLocked().APKPath
	a.mu.Unlock()
	files, e := a.gameFiles()
	if e == nil && len(files) == 1 {
		path = files[0].Path
	}
	if path != "" {
		if _, e = os.Stat(path); e == nil {
			a.operation("正在检查游戏包…", func() error { return a.importAPK(path) })
		}
	}
}
func isGameFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".apk" || ext == ".apks"
}

func (a *app) importAPK(path string) error { return a.importGameFile(path, path, "") }

// source remains the user's update path. At APKS launch, checkedPath names the
// private immutable snapshot that will actually be handed to the runtime.
func (a *app) importGameFile(path, checkedPath, expectedHash string) error {
	a.mu.Lock()
	if a.runActive {
		a.mu.Unlock()
		return errors.New("请先退出游戏，再导入新版")
	}
	id := a.settings.ActiveProfile
	a.mu.Unlock()
	path, e := filepath.Abs(strings.TrimSpace(path))
	if e != nil {
		return e
	}
	if !isGameFile(path) {
		return errors.New("请选择游戏 APK 或完整的 APKS 文件")
	}
	checkedPath, e = filepath.Abs(strings.TrimSpace(checkedPath))
	if e != nil {
		return e
	}
	if !strings.EqualFold(filepath.Ext(path), filepath.Ext(checkedPath)) {
		return errors.New("游戏包格式不一致")
	}
	before, e := os.Stat(checkedPath)
	if e != nil {
		return e
	}
	var meta *apkmeta.Info
	if strings.EqualFold(filepath.Ext(checkedPath), ".apks") {
		// ReadSet verifies both members through the same real v2/v3 verifier.
		// The single-APK test hook must never bypass APKS authentication.
		meta, e = apkmeta.ReadSet(checkedPath)
		if e != nil {
			return fmt.Errorf("无法导入成套游戏包：%w", e)
		}
	} else {
		meta, e = apkmeta.Read(checkedPath)
		if e != nil {
			return fmt.Errorf("无法读取游戏包：%w", e)
		}
		if meta.SplitPresent || meta.SplitRequired || meta.RequiresContent || len(meta.UsesSplits) != 0 {
			return errors.New("这是需要配套资源的 APK，请选择完整的 APKS 文件")
		}
		meta.Signers, e = a.verifySigners(checkedPath)
		if e != nil {
			return fmt.Errorf("游戏包签名校验失败：%w", e)
		}
	}
	after, e := os.Stat(checkedPath)
	if e != nil || !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return errors.New("检查过程中游戏包发生了变化，请等文件复制完成后重新导入")
	}
	if expectedHash != "" && meta.SHA256 != expectedHash {
		return errors.New("准备好的游戏包校验失败，请重新启动")
	}
	if meta.Container == "apks" && id != "crownless" {
		return errors.New("请先选择 Crownless，再导入这份游戏包")
	}
	if len(meta.Signers) == 0 {
		return errors.New("游戏包没有可读取的签名证书身份，未导入")
	}
	if meta.LaunchActivity == "" {
		return errors.New("未找到游戏启动入口，未导入")
	}
	// The authoring installer is an APK too, but it is not a playable engine.
	if !strings.Contains(strings.ToLower(meta.Package), "easytech") && !strings.Contains(strings.ToLower(meta.Package), "ew6") {
		return errors.New("这看起来不是 TTZL/Crownless 的实际游戏包。Crownless 请先用安装工具生成游戏 APK，再导入生成结果。")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.settings.ActiveProfile != id {
		return errors.New("游戏入口已切换，请重新导入")
	}
	p := a.activeLocked()
	warnings := []string{}
	if p.Game != nil {
		if p.Game.Container == "apks" && meta.Container != "apks" {
			return errors.New("当前游戏需要配套资源，请导入完整的新版 APKS")
		}
		if p.Game.Package != meta.Package {
			return fmt.Errorf("新版包名从 %s 变为 %s，无法作为原安装的覆盖更新；请先确认作者的迁移说明", p.Game.Package, meta.Package)
		}
		if meta.VersionCode < p.Game.VersionCode {
			return errors.New("导入的是较低版本，已阻止自动降级；现有游戏和存档保持不变")
		}
		if !sameSigners(p.Game.Signers, meta.Signers) {
			return errors.New("新版签名与当前游戏不同，已停止更新")
		}
	}
	previous := *p
	p.Game = meta
	p.APKPath = path
	p.Warnings = warnings
	if e = a.saveLocked(); e != nil {
		*p = previous
		return e
	}
	a.savePreview = nil
	a.message = fmt.Sprintf("已导入 %s %s。", p.Label, meta.VersionName)
	if a.session != nil {
		if e = a.session.Record("apk-imported", map[string]any{"profile": id, "metadata": meta}); e != nil {
			a.logError = e.Error()
		}
	}
	a.events = append(a.events, event{time.Now().Format("15:04:05"), a.message})
	return nil
}
func sameSigners(a, b []string) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	aa := append([]string{}, a...)
	bb := append([]string{}, b...)
	sort.Strings(aa)
	sort.Strings(bb)
	return strings.Join(aa, ",") == strings.Join(bb, ",")
}
func runtimeKey(c runtimeadapter.Config) string {
	if c.Kind == "adb" {
		return "adb|" + strings.ToLower(c.ADBPath) + "|" + c.Serial
	}
	return strings.ToLower(c.Kind+"|"+filepath.Dir(c.ControlPath)) + fmt.Sprintf("|%d", c.Index)
}
func sameInstance(a, b runtimeadapter.Config) bool {
	if a.Kind == "" || b.Kind == "" {
		return false
	}
	if a.Serial != "" && b.Serial != "" && a.Serial == b.Serial {
		return true
	}
	return a.Kind == b.Kind && runtimeKey(a) == runtimeKey(b) && a.Kind != "adb"
}
func (a *app) runtimeConflictLocked(c runtimeadapter.Config) error {
	p := a.activeLocked()
	for _, o := range a.settings.Profiles {
		if o.ID != p.ID && p.Game != nil && o.Game != nil && p.Game.Package == o.Game.Package && sameInstance(c, o.Runtime) {
			return fmt.Errorf("这个安卓实例里的 %s 使用相同包名。请选另一个实例，避免原版和二创互相覆盖", o.Label)
		}
	}
	return nil
}
func (a *app) refreshRuntime(c runtimeadapter.Config) error {
	a.mu.Lock()
	if a.runActive {
		a.mu.Unlock()
		return errors.New("运行期间不切换模拟器")
	}
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(a.context, 30*time.Second)
	defer cancel()
	var configs []runtimeadapter.Config
	var e error
	if c.ControlPath != "" || c.ADBPath != "" {
		configs = []runtimeadapter.Config{c}
	} else {
		configs, e = runtimeadapter.Discover(ctx)
		if e != nil {
			return e
		}
	}
	a.mu.Lock()
	a.runtimes = configs
	if len(configs) == 0 {
		a.instances = []runtimeadapter.Instance{}
		a.message = "未检测到可用的 Windows 模拟器。可安装 MuMu/雷电，或指定已有安装路径。"
		a.mu.Unlock()
		a.event("没有找到运行环境；尚未安装或启动游戏。")
		return nil
	}
	a.mu.Unlock()
	c = configs[0]
	instances, e := runtimeadapter.Enumerate(ctx, c)
	if e != nil {
		return e
	}
	a.mu.Lock()
	a.instances = instances
	if a.activeLocked().Runtime.Kind == "" {
		a.activeLocked().Runtime = c
		if len(instances) > 0 {
			a.activeLocked().Runtime.Index = instances[0].Index
			a.activeLocked().Runtime.Serial = instances[0].Serial
		}
		if e = a.saveLocked(); e != nil {
			a.mu.Unlock()
			return e
		}
	}
	a.message = fmt.Sprintf("找到 %d 个已有实例，请选择本游戏使用的实例。", len(instances))
	a.mu.Unlock()
	return nil
}
func (a *app) saveRuntime(c runtimeadapter.Config) error {
	if c.Kind != "mumu" && c.Kind != "ldplayer" && c.Kind != "adb" {
		return errors.New("请选择 MuMu、雷电或已连接的 ADB 设备")
	}
	if c.Index < 0 || c.Index > 10000 {
		return errors.New("实例编号无效")
	}
	if c.Kind == "adb" {
		if c.ADBPath == "" || c.Serial == "" {
			return errors.New("ADB 模式需要工具路径与明确的设备序列号")
		}
	} else if c.ControlPath == "" {
		return errors.New("缺少模拟器控制程序路径")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.idleLocked(); e != nil {
		return e
	}
	if e := a.runtimeConflictLocked(c); e != nil {
		return e
	}
	a.activeLocked().Runtime = c
	a.message = "运行环境已保存。更新游戏不会更换这个实例或清空存档。"
	return a.saveLocked()
}
func (a *app) close() {
	a.mu.Lock()
	a.closing = true
	cancel := a.runCancel
	done := a.runDone
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(10 * time.Second):
		}
	}
	a.mu.Lock()
	s := a.session
	a.mu.Unlock()
	if s != nil {
		s.Finish("launcher-closed", map[string]any{"gameWasNotForceStopped": true})
	}
}
