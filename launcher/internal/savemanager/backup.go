package savemanager

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type backupRecord struct {
	Backup
	Schema     int               `json:"schema"`
	ProfileKey string            `json:"profileKey"`
	ZIPHash    string            `json:"zipSHA256"`
	Hashes     map[string]string `json:"fileHashes"`
}

func profileKey(t Target, dir string) string {
	return digest([]byte(string(t) + "\n" + filepath.Clean(dir)))
}
func (m *Manager) backupFolder(t Target, dir string) (string, error) {
	if !validTarget(t) {
		return "", errors.New("游戏目标无效")
	}
	if m.options.BackupDir == dir || strings.HasPrefix(m.options.BackupDir, dir+string(filepath.Separator)) {
		return "", errors.New("备份目录必须位于游戏存档目录之外")
	}
	p := filepath.Join(m.options.BackupDir, string(t), profileKey(t, dir))
	return p, checkPath(p)
}
func (m *Manager) createBackup(t Target, dir, reason string, files map[string][]byte) (*Backup, error) {
	folder, err := m.backupFolder(t, dir)
	if err != nil {
		return nil, err
	}
	if err = mkdirSafe(folder); err != nil {
		return nil, err
	}
	zipBytes, err := writeZIP(files, "TTZL Desktop automatic save backup")
	if err != nil {
		return nil, err
	}
	verified, err := readZIP(zipBytes)
	if err != nil {
		return nil, err
	}
	if !sameFiles(files, verified) {
		return nil, errors.New("自动备份验证失败，原存档未改动")
	}
	var random [12]byte
	if _, err = rand.Read(random[:]); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	id := now.Format("20060102T150405") + "-" + hex.EncodeToString(random[:])
	record := backupRecord{Backup: Backup{ID: id, Target: t, CreatedAt: now.Format(time.RFC3339Nano), Reason: reason, Files: len(files), Bytes: int64(len(zipBytes))}, Schema: 1, ProfileKey: profileKey(t, dir), ZIPHash: digest(zipBytes), Hashes: map[string]string{}}
	for name, b := range files {
		record.Hashes[name] = digest(b)
	}
	meta, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(folder, id+".zip")
	if err = writeAtomic(path, zipBytes); err != nil {
		return nil, err
	}
	if err = writeAtomic(filepath.Join(folder, id+".json"), meta); err != nil {
		return nil, err
	}
	return &record.Backup, nil
}
func validBackupID(id string) bool {
	if len(id) != 40 || id[15] != '-' {
		return false
	}
	for i, c := range id {
		if i == 8 {
			if c != 'T' {
				return false
			}
			continue
		}
		if i == 15 {
			continue
		}
		if !(c >= '0' && c <= '9' || i > 15 && c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func (m *Manager) readBackupRecord(t Target, dir, id string) (backupRecord, string, error) {
	var r backupRecord
	if !validBackupID(id) {
		return r, "", errors.New("备份编号无效")
	}
	folder, err := m.backupFolder(t, dir)
	if err != nil {
		return r, "", err
	}
	metaPath := filepath.Join(folder, id+".json")
	if err = checkPath(metaPath); err != nil {
		return r, "", err
	}
	b, err := readRegular(metaPath, 1<<20)
	if err != nil {
		return r, "", err
	}
	if err = json.Unmarshal(b, &r); err != nil {
		return r, "", err
	}
	if r.Schema != 1 || r.ID != id || r.Target != t || r.ProfileKey != profileKey(t, dir) || r.Files != len(r.Hashes) || len(r.Hashes) > MaxEntries || len(r.ZIPHash) != 64 || r.Bytes < 22 || r.Bytes > MaxArchiveSize {
		return r, "", errors.New("备份记录与目标存档不匹配")
	}
	if _, err = time.Parse(time.RFC3339Nano, r.CreatedAt); err != nil {
		return r, "", errors.New("备份时间记录无效")
	}
	for name, h := range r.Hashes {
		if !allowedName(name) && !deviceBound(name) || len(h) != 64 {
			return r, "", errors.New("备份清单无效")
		}
	}
	return r, filepath.Join(folder, id+".zip"), nil
}
func (m *Manager) ListBackups(t Target, dir string) ([]Backup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	path, err := profilePath(dir)
	if err != nil {
		return nil, err
	}
	folder, err := m.backupFolder(t, path)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(folder)
	if os.IsNotExist(err) {
		return []Backup{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Backup{}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		r, _, err := m.readBackupRecord(t, path, id)
		if err != nil {
			return nil, err
		}
		out = append(out, r.Backup)
	}
	sort.Slice(out, func(i, j int) bool {
		a, _ := time.Parse(time.RFC3339Nano, out[i].CreatedAt)
		b, _ := time.Parse(time.RFC3339Nano, out[j].CreatedAt)
		return a.After(b)
	})
	return out, nil
}
func (m *Manager) Restore(t Target, dir, id string) (*Backup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.stopped(t); err != nil {
		return nil, err
	}
	path, err := profilePath(dir)
	if err != nil {
		return nil, err
	}
	if pending(path) {
		return nil, ErrPending
	}
	record, zipPath, err := m.readBackupRecord(t, path, id)
	if err != nil {
		return nil, err
	}
	if err = checkPath(zipPath); err != nil {
		return nil, err
	}
	data, err := readRegular(zipPath, MaxArchiveSize)
	if err != nil {
		return nil, err
	}
	if digest(data) != record.ZIPHash || int64(len(data)) != record.Bytes {
		return nil, errors.New("备份 ZIP 校验失败，原存档未改动")
	}
	files, err := readZIP(data)
	if err != nil {
		return nil, err
	}
	if len(files) != len(record.Hashes) {
		return nil, invalidFormat()
	}
	for name, b := range files {
		if digest(b) != record.Hashes[name] {
			return nil, errors.New("备份内容与清单不符，原存档未改动")
		}
	}
	before, err := snapshot(path)
	if err != nil {
		return nil, err
	}
	backup, err := m.createBackup(t, path, "恢复前", before)
	if err != nil {
		return nil, err
	}
	if err = m.stopped(t); err != nil {
		return nil, err
	}
	again, err := snapshot(path)
	if err != nil {
		return nil, err
	}
	if !sameFiles(before, again) {
		return nil, ErrStale
	}
	remove := []string{}
	for name := range before {
		if _, ok := files[name]; !ok {
			remove = append(remove, name)
		}
	}
	sort.Strings(remove)
	if err = m.transact(t, path, files, remove, before); err != nil {
		return nil, err
	}
	return backup, nil
}
