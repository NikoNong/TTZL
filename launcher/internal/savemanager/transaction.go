package savemanager

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

const transactionName = ".ttzl-save-transaction"

type transactionRecord struct {
	Name       string `json:"name"`
	Before     bool   `json:"before"`
	BeforeHash string `json:"beforeSHA256,omitempty"`
	After      bool   `json:"after"`
	AfterHash  string `json:"afterSHA256,omitempty"`
}
type journal struct {
	Schema     int                 `json:"schema"`
	Target     Target              `json:"target"`
	ProfileKey string              `json:"profileKey"`
	Committed  bool                `json:"committed"`
	Records    []transactionRecord `json:"records"`
}

func pending(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, transactionName))
	return !os.IsNotExist(err)
}
func saveJournal(dir string, j journal) error {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dir, "journal.json"), b)
}

func (m *Manager) transact(t Target, dir string, after map[string][]byte, remove []string, before map[string][]byte) error {
	if err := m.stopped(t); err != nil {
		return err
	}
	if _, err := profilePath(dir); err != nil {
		return err
	}
	tx := filepath.Join(dir, transactionName)
	if pending(dir) {
		return ErrPending
	}
	if err := os.Mkdir(tx, 0700); err != nil {
		return err
	}
	prepared := false
	defer func() {
		if !prepared {
			os.RemoveAll(tx)
		}
	}()
	names := map[string]bool{}
	for n := range after {
		names[n] = true
	}
	for _, n := range remove {
		if names[n] {
			return invalidFormat()
		}
		names[n] = true
	}
	order := make([]string, 0, len(names))
	for n := range names {
		order = append(order, n)
	}
	sort.Strings(order)
	if len(order) > 2*MaxEntries {
		return errors.New("事务文件数量超出限制")
	}
	j := journal{Schema: 1, Target: t, ProfileKey: profileKey(t, dir), Records: []transactionRecord{}}
	for _, name := range order {
		if _, err := safeTarget(dir, name); err != nil {
			return err
		}
		r := transactionRecord{Name: name}
		if b, ok := before[name]; ok {
			r.Before = true
			r.BeforeHash = digest(b)
			if err := writeAtomic(filepath.Join(tx, "before", filepath.FromSlash(name)), b); err != nil {
				return err
			}
		}
		if b, ok := after[name]; ok {
			r.After = true
			r.AfterHash = digest(b)
			if err := writeAtomic(filepath.Join(tx, "after", filepath.FromSlash(name)), b); err != nil {
				return err
			}
		}
		j.Records = append(j.Records, r)
	}
	if err := saveJournal(tx, j); err != nil {
		return err
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	prepared = true
	applyErr := func() error {
		for i, r := range j.Records {
			if err := m.stopped(t); err != nil {
				return err
			}
			path, err := safeTarget(dir, r.Name)
			if err != nil {
				return err
			}
			if r.After {
				staged := filepath.Join(tx, "after", filepath.FromSlash(r.Name))
				b, err := readRegular(staged, MaxFileSize)
				if err != nil {
					return err
				}
				if digest(b) != r.AfterHash {
					return invalidFormat()
				}
				if err = writeAtomic(path, b); err != nil {
					return err
				}
			} else {
				if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
					return err
				}
				if err = syncDir(filepath.Dir(path)); err != nil {
					return err
				}
			}
			if m.afterOperation != nil {
				if err = m.afterOperation(i); err != nil {
					return err
				}
			}
		}
		return nil
	}()
	if applyErr != nil {
		if rollbackErr := rollback(dir, tx, j); rollbackErr != nil {
			return fmt.Errorf("存档操作失败且自动回滚尚未完成，请勿启动游戏：%v；回滚：%w", applyErr, rollbackErr)
		}
		if err := os.RemoveAll(tx); err != nil {
			return fmt.Errorf("原存档已回滚，但事务目录尚待恢复清理：%w", err)
		}
		return fmt.Errorf("存档操作失败，已回滚原存档：%w", applyErr)
	}
	j.Committed = true
	if err := saveJournal(tx, j); err != nil {
		if rollbackErr := rollback(dir, tx, j); rollbackErr != nil {
			return fmt.Errorf("存档提交失败且回滚尚未完成：%v；%w", err, rollbackErr)
		}
		os.RemoveAll(tx)
		return err
	}
	if err := os.RemoveAll(tx); err != nil {
		return fmt.Errorf("存档已写入但事务收尾失败，启动前需恢复检查：%w", err)
	}
	return syncDir(dir)
}

func loadJournal(t Target, dir, tx string) (journal, error) {
	var j journal
	if err := checkPath(tx); err != nil {
		return j, err
	}
	b, err := readRegular(filepath.Join(tx, "journal.json"), 1<<20)
	if err != nil {
		return j, err
	}
	if err = json.Unmarshal(b, &j); err != nil {
		return j, err
	}
	if j.Schema != 1 || j.Target != t || j.ProfileKey != profileKey(t, dir) || len(j.Records) > 2*MaxEntries {
		return j, errors.New("事务记录与目标不符，已保留待恢复数据")
	}
	seen := map[string]bool{}
	for _, r := range j.Records {
		if _, err = safeTarget(dir, r.Name); err != nil {
			return j, err
		}
		if seen[r.Name] || r.Before && len(r.BeforeHash) != 64 || r.After && len(r.AfterHash) != 64 {
			return j, invalidFormat()
		}
		seen[r.Name] = true
	}
	return j, nil
}

func rollback(dir, tx string, j journal) error {
	// Verify every preimage before touching any destination during recovery.
	preimages := map[string][]byte{}
	for _, r := range j.Records {
		if _, err := safeTarget(dir, r.Name); err != nil {
			return err
		}
		if r.Before {
			p := filepath.Join(tx, "before", filepath.FromSlash(r.Name))
			if err := checkPath(p); err != nil {
				return err
			}
			b, err := readRegular(p, MaxFileSize)
			if err != nil {
				return err
			}
			if digest(b) != r.BeforeHash {
				return errors.New("事务回滚副本校验失败，已保留自动备份")
			}
			preimages[r.Name] = b
		}
	}
	var first error
	for _, r := range j.Records {
		path, err := safeTarget(dir, r.Name)
		if err == nil {
			if r.Before {
				err = writeAtomic(path, preimages[r.Name])
			} else {
				err = os.Remove(path)
				if os.IsNotExist(err) {
					err = nil
				}
				if err == nil {
					err = syncDir(filepath.Dir(path))
				}
			}
		}
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}

// Recover must run under the caller's game lifecycle lock before game startup.
// An interrupted uncommitted transaction is rolled back; a committed one only
// needs its durable journal removed. Never start the game if Recover fails.
func (m *Manager) Recover(t Target, dir string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.stopped(t); err != nil {
		return err
	}
	path, err := profilePath(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !pending(path) {
		return nil
	}
	tx := filepath.Join(path, transactionName)
	if err = checkPath(tx); err != nil {
		return err
	}
	j, err := loadJournal(t, path, tx)
	if os.IsNotExist(err) {
		// The journal is persisted before the first write to a live save file.
		if _, statErr := os.Lstat(filepath.Join(tx, "journal.json")); os.IsNotExist(statErr) {
			return os.RemoveAll(tx)
		}
	}
	if err != nil {
		return err
	}
	if !j.Committed {
		if err = rollback(path, tx, j); err != nil {
			return err
		}
	}
	if err = os.RemoveAll(tx); err != nil {
		return err
	}
	return syncDir(path)
}
