package savemanager

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func New(options Options) (*Manager, error) {
	if options.BackupDir == "" {
		return nil, errors.New("未配置独立存档备份目录")
	}
	dir, err := filepath.Abs(options.BackupDir)
	if err != nil {
		return nil, err
	}
	if err = checkPath(dir); err != nil {
		return nil, err
	}
	options.BackupDir = filepath.Clean(dir)
	return &Manager{options: options}, nil
}
func (m *Manager) stopped(t Target) error {
	if !validTarget(t) {
		return errors.New("游戏目标无效")
	}
	if m.options.IsRunning != nil && m.options.IsRunning(t) {
		return ErrRunning
	}
	return nil
}

func (m *Manager) Preview(req ImportRequest) (*Plan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !validTarget(req.Destination) {
		return nil, errors.New("请先选择导入原版或 Crownless")
	}
	if req.Operation != "" && req.Operation != DirectOriginal {
		return nil, errors.New("存档导入操作无效")
	}
	directOriginal := req.Operation == DirectOriginal
	if directOriginal && req.Destination != Original {
		return nil, errors.New("原版完整导入必须选择原版目标")
	}
	if req.ExpectedSource != "" && !validTarget(req.ExpectedSource) {
		return nil, errors.New("存档来源类型无效")
	}
	src, err := readArchive(req.ZIP, req.Destination == Crownless)
	if err != nil {
		return nil, err
	}
	source, err := identifySource(src.files)
	if err != nil {
		return nil, err
	}
	if req.ExpectedSource != "" && req.ExpectedSource != source {
		return nil, errors.New("所选存档内容与选择的来源不符，请选择对应的原版或 Crownless 存档")
	}
	if directOriginal {
		if err = originalImportReference(src.files); err != nil {
			return nil, err
		}
	}
	p := &Plan{owner: m, target: req.Destination, Preview: Preview{Destination: req.Destination, Operation: req.Operation, Source: source, FullArchive: src.full, SourceSHA256: digest(req.ZIP), Files: []FileChange{}, Ignored: []string{}, Warnings: []string{}}}
	_, p.Preview.TestProfile = src.files[testProfile]
	if req.Destination == Original && !directOriginal {
		out, summary, err := mergeOriginal(req.ZIP, req.OriginalZIP, req.OriginalCatalog)
		if err != nil {
			return nil, err
		}
		p.merged = out
		p.exportOnly = true
		p.Preview.ExportOnly = true
		p.Preview.Merge = &summary
		p.Preview.Catalog = req.OriginalCatalog
		p.Preview.Summary = mergeSummary(summary)
		p.Preview.Warnings = append(p.Preview.Warnings, "原版底档必须从所选版本刚导出；ZIP 存档头无法证明其游戏版本。", "只另存完整 ZIP；导入原版前请保留底档，避免覆盖底档导出之后的新进度。")
		if req.OriginalCatalog == Catalog296 {
			p.Preview.Warnings = append(p.Preview.Warnings, "将进度合并到 Purgatory 12.4。只同步能对应上的关卡，其余进度沿用你的原版存档。")
		}
		if summary.Changed {
			p.Preview.Files = []FileChange{{Name: headquarters, Action: "merge-progress"}, {Name: headquartersBackup, Action: "merge-progress"}}
		}
		return p, nil
	}
	if err = m.stopped(req.Destination); err != nil {
		return nil, err
	}
	dir, err := profilePath(req.ProfileDir)
	if err != nil {
		return nil, err
	}
	if pending(dir) {
		return nil, ErrPending
	}
	before, err := snapshot(dir)
	if err != nil {
		return nil, err
	}
	p.dir = dir
	p.before = before
	p.after = map[string][]byte{}
	for _, name := range sortedNames(src.files) {
		if deviceBound(name) || name == difficultyFile || directOriginal && name == "settings.cfg" || !allowedName(name) {
			p.Preview.Ignored = append(p.Preview.Ignored, name)
			continue
		}
		p.after[name] = src.files[name]
	}
	id, err := deviceID(p.after[headquarters])
	if err != nil {
		return nil, err
	}
	targetID := uuid(before[uuidFile])
	if directOriginal && targetID == "" {
		return nil, errors.New("原版尚无有效本机存档身份，请先启动原版进入主界面后退出，再导入；原存档未改动")
	}
	if directOriginal {
		for _, name := range []string{headquarters, headquartersBackup, "other.sav"} {
			b, ok := p.after[name]
			if !ok || checkHQ(b) != nil {
				continue
			}
			profileID, e := deviceID(b)
			if e != nil {
				return nil, e
			}
			if profileID != targetID {
				p.after[name], err = withDeviceID(b, targetID)
				if err != nil {
					return nil, err
				}
				p.Preview.DeviceRebound = true
			}
		}
	} else if id != "" && id != targetID {
		if targetID == "" {
			return nil, errors.New("Crownless 尚无有效本机存档身份，请先启动游戏进入主界面后退出，再导入；原存档未改动")
		}
		for _, name := range []string{headquarters, headquartersBackup} {
			b, ok := p.after[name]
			if ok && checkHQ(b) == nil {
				p.after[name], err = withDeviceID(b, targetID)
				if err != nil {
					return nil, err
				}
			}
		}
		p.Preview.DeviceRebound = true
	}
	if b, ok := p.after[headquartersBackup]; ok && checkHQ(b) != nil {
		p.after[headquartersBackup] = p.after[headquarters]
		p.Preview.Warnings = append(p.Preview.Warnings, "输入的总部备份无效，将使用已校验的总部存档补齐备份。")
	}
	if _, exists := before[headquartersBackup]; exists {
		if _, included := p.after[headquartersBackup]; !included {
			p.after[headquartersBackup] = p.after[headquarters]
		}
	}
	if !directOriginal {
		if err = sealProfiles(p.after); err != nil {
			return nil, err
		}
	}
	removed := map[string]bool{}
	if src.full {
		for _, name := range profileSidecars {
			if _, exists := before[name]; exists {
				if _, included := p.after[name]; !included {
					removed[name] = true
				}
			}
		}
	}
	if _, exists := before[testProfile]; exists {
		if _, included := p.after[testProfile]; !included {
			removed[testProfile] = true
		}
	}
	for name := range removed {
		p.remove = append(p.remove, name)
	}
	prospective := make(map[string][]byte, len(before)+len(p.after))
	for name, b := range before {
		if !removed[name] {
			prospective[name] = b
		}
	}
	for name, b := range p.after {
		prospective[name] = b
	}
	if err = validateFileSet(prospective); err != nil {
		return nil, fmt.Errorf("导入后的存档超出安全限制：%w", err)
	}
	sort.Strings(p.remove)
	for _, name := range sortedNames(p.after) {
		action := "create"
		if _, ok := before[name]; ok {
			action = "replace"
		}
		p.Preview.Files = append(p.Preview.Files, FileChange{Name: name, Action: action, Bytes: len(p.after[name])})
	}
	for _, name := range p.remove {
		p.Preview.Files = append(p.Preview.Files, FileChange{Name: name, Action: "remove"})
	}
	p.Preview.Summary = "导入 Crownless；应用前自动备份当前存档，可在备份列表中恢复。"
	if directOriginal {
		p.Preview.Summary = "完整导入原版存档；保留本机身份与设置，应用前自动备份，可在备份列表中恢复。"
	}
	if src.full {
		p.Preview.Warnings = append(p.Preview.Warnings, "完整存档会替换人物养成和进度，并清除该存档未包含的已知个人进度附档。")
	}
	if p.Preview.TestProfile {
		p.Preview.Warnings = append(p.Preview.Warnings, "这是个人全解锁测试档，不能导回原版。")
	}
	for name := range p.after {
		if manualSlotMeta(name) {
			p.Preview.Warnings = append(p.Preview.Warnings, "手动战局与槽位摘要将按原样导入；跨版本读档仍需在游戏中确认。")
			break
		}
	}
	return p, nil
}

func (m *Manager) Apply(plan *Plan) (*Backup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if plan == nil || plan.owner != m || plan.consumed {
		return nil, errors.New("存档预览已失效，请重新预览")
	}
	if plan.exportOnly {
		return nil, ErrExportOnly
	}
	if err := m.stopped(plan.target); err != nil {
		return nil, err
	}
	if pending(plan.dir) {
		return nil, ErrPending
	}
	before, err := snapshot(plan.dir)
	if err != nil {
		return nil, err
	}
	if !sameFiles(before, plan.before) {
		return nil, ErrStale
	}
	backup, err := m.createBackup(plan.target, plan.dir, "导入前", before)
	if err != nil {
		return nil, err
	}
	if err = m.stopped(plan.target); err != nil {
		return nil, err
	}
	again, err := snapshot(plan.dir)
	if err != nil {
		return nil, err
	}
	if !sameFiles(before, again) {
		return nil, ErrStale
	}
	if err = m.transact(plan.target, plan.dir, plan.after, plan.remove, before); err != nil {
		return nil, err
	}
	plan.consumed = true
	return backup, nil
}

func (m *Manager) ExportMerged(plan *Plan) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if plan == nil || plan.owner != m || !plan.exportOnly || plan.merged == nil {
		return nil, errors.New("请先完成导回原版的预览")
	}
	return append([]byte(nil), plan.merged...), nil
}

func (m *Manager) Export(target Target, dir string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.stopped(target); err != nil {
		return nil, err
	}
	path, err := profilePath(dir)
	if err != nil {
		return nil, err
	}
	if pending(path) {
		return nil, ErrPending
	}
	files, err := snapshot(path)
	if err != nil {
		return nil, err
	}
	if err = checkHQ(files[headquarters]); err != nil {
		return nil, errors.New("没有可导出的有效总部存档，请先进入游戏保存")
	}
	if target == Original {
		source, err := identifySource(files)
		if err != nil {
			return nil, err
		}
		if source != Original {
			return nil, errors.New("所选原版目录中含 Crownless 存档或人物扩展，不能伪装为原版导出")
		}
	}
	outFiles := cloneFiles(files)
	if target == Crownless {
		for n := range outFiles {
			if deviceBound(n) {
				delete(outFiles, n)
			}
		}
		if err = sealProfiles(outFiles); err != nil {
			return nil, err
		}
	}
	again, err := snapshot(path)
	if err != nil {
		return nil, err
	}
	if !sameFiles(files, again) {
		return nil, ErrStale
	}
	comment := "Purgatory save backup"
	if target == Crownless {
		comment = "Crownless save backup"
	}
	return writeZIP(outFiles, comment)
}

func sameFiles(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for n, v := range a {
		w, ok := b[n]
		if !ok || !bytes.Equal(v, w) {
			return false
		}
	}
	return true
}

// No recursive resource traversal: only game save names at the profile root and
// the two audited Lua state sidecars inside files/ are ever read or exported.
func snapshot(dir string) (map[string][]byte, error) {
	if _, err := profilePath(dir); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, e := range entries {
		if allowedName(e.Name()) || deviceBound(e.Name()) {
			names = append(names, e.Name())
		}
	}
	for _, n := range []string{"files/ew6_buff_state_v1.dat", "files/ew6_buff_state_v1.dat.tmp"} {
		if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(n))); err == nil {
			names = append(names, n)
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	if len(names) > MaxEntries {
		return nil, errors.New("存档文件数量超出限制")
	}
	files := make(map[string][]byte, len(names))
	caseNames := map[string]bool{}
	var total int
	for _, n := range names {
		if caseNames[strings.ToLower(n)] {
			return nil, errors.New("存档目录包含大小写冲突的文件名")
		}
		caseNames[strings.ToLower(n)] = true
		p := filepath.Join(dir, filepath.FromSlash(n))
		if err = checkPath(p); err != nil {
			return nil, err
		}
		b, err := readRegular(p, MaxFileSize)
		if err != nil {
			return nil, fmt.Errorf("读取存档 %s：%w", n, err)
		}
		total += len(b)
		if total > MaxTotalSize {
			return nil, errors.New("存档大小超出限制")
		}
		files[n] = b
	}
	return files, nil
}
