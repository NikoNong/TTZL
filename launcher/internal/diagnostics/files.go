package diagnostics

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Check every existing component, including the root, rather than just the
// basename. Paths are normalized once and all callers use the normalized path.
func checkNoSymlink(path string, allowMissing bool) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	volume := filepath.VolumeName(abs)
	current := volume + string(filepath.Separator)
	rest := strings.TrimPrefix(abs, current)
	for _, part := range strings.Split(rest, string(filepath.Separator)) {
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) && allowMissing {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", ErrUnsafePath, current)
		}
	}
	return nil
}

func makeSecureDir(path string) error {
	if err := checkNoSymlink(path, true); err != nil {
		return err
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	if err := checkNoSymlink(path, false); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("diagnostic directory is not a directory: %s", path)
	}
	return nil
}

// Existing files are opened without truncation, then checked against both
// directory entries. New files use O_EXCL so a pre-existing symlink is rejected.
func openSafe(path string, appendMode bool) (*os.File, os.FileInfo, error) {
	if err := checkNoSymlink(filepath.Dir(path), false); err != nil {
		return nil, nil, err
	}
	before, err := os.Lstat(path)
	flag := os.O_RDONLY
	if appendMode {
		flag = os.O_WRONLY | os.O_APPEND
	}
	if os.IsNotExist(err) && appendMode {
		flag |= os.O_CREATE | os.O_EXCL
		before = nil
	} else if err != nil {
		return nil, nil, err
	} else if !before.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%w: %s", ErrUnsafePath, path)
	}
	f, err := os.OpenFile(path, flag, 0600)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil {
		after, statErr := os.Lstat(path)
		if statErr != nil {
			err = statErr
		} else if !info.Mode().IsRegular() || !after.Mode().IsRegular() || !os.SameFile(info, after) || (before != nil && !os.SameFile(info, before)) {
			err = fmt.Errorf("%w: %s", ErrUnsafePath, path)
		}
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

func openSafeAppend(path string) (*os.File, os.FileInfo, error) { return openSafe(path, true) }

func writeSyncClose(f *os.File, data []byte) error {
	before, statErr := f.Stat()
	if statErr != nil {
		f.Close()
		return statErr
	}
	n, err := f.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = f.Sync()
	}
	if err != nil && n > 0 && before.Mode().IsRegular() {
		// Keep a failed append from leaving half of a JSONL record behind.
		if rollbackErr := f.Truncate(before.Size()); rollbackErr != nil {
			err = fmt.Errorf("%w; could not remove partial diagnostic write: %v", err, rollbackErr)
		} else if rollbackErr := f.Sync(); rollbackErr != nil {
			err = fmt.Errorf("%w; could not sync diagnostic rollback: %v", err, rollbackErr)
		}
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := checkNoSymlink(dir, false); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s", ErrUnsafePath, path)
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	f, err := os.CreateTemp(dir, ".metadata-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := writeSyncClose(f, data); err != nil {
		return err
	}
	if err := checkNoSymlink(dir, false); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s", ErrUnsafePath, path)
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.Rename(f.Name(), path)
}
