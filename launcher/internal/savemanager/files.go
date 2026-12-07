package savemanager

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

// Reject links at every existing component, including parent directories.
func checkPath(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	for p := abs; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return errors.New("存档路径包含符号链接，已拒绝操作")
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
	}
	return nil
}
func profilePath(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("未选择存档目录")
	}
	p, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	p = filepath.Clean(p)
	if err = checkPath(p); err != nil {
		return "", err
	}
	info, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("存档目录无效")
	}
	return p, nil
}
func readRegular(path string, limit int) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > int64(limit) {
		return nil, errors.New("文件不是普通文件或超过大小限制")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, opened) {
		return nil, errors.New("读取期间文件已改变")
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, errors.New("文件超过大小限制")
	}
	return b, nil
}
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	err = f.Sync()
	if runtime.GOOS == "windows" {
		return nil
	}
	return err
}
func mkdirSafe(dir string) error {
	if err := checkPath(dir); err != nil {
		return err
	}
	return os.MkdirAll(dir, 0700)
}
func writeAtomic(path string, data []byte) error {
	if err := checkPath(path); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := mkdirSafe(dir); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return errors.New("写入目标不是普通文件")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	f, err := os.CreateTemp(dir, ".ttzl-save-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closed := f.Close()
	if err != nil {
		return err
	}
	if closed != nil {
		return closed
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	return syncDir(dir)
}
func safeTarget(dir, name string) (string, error) {
	if !allowedName(name) && !deviceBound(name) {
		return "", fmt.Errorf("拒绝不受支持的存档名称：%s", name)
	}
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := checkPath(p); err != nil {
		return "", err
	}
	return p, nil
}
