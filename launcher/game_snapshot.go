package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"ttzlpc/internal/apkmeta"
)

// Snapshot before verification closes the source-update/launch race for APKS:
// source files can subsequently be replaced without changing the running set.
// Keep only one temporary container, not extracted copies of its huge members.
func snapshotGameSet(source, cacheRoot string) (path, hash string, cleanup func(), err error) {
	cleanup = func() {}
	in, err := os.Open(source)
	if err != nil {
		return "", "", cleanup, err
	}
	defer in.Close()
	before, err := in.Stat()
	if err != nil {
		return "", "", cleanup, err
	}
	if !before.Mode().IsRegular() || before.Size() <= 0 || before.Size() > apkmeta.MaxSetBytes {
		return "", "", cleanup, errors.New("成套游戏包大小无效，最多支持 8 GB")
	}
	if err = os.MkdirAll(cacheRoot, 0700); err != nil {
		return "", "", cleanup, fmt.Errorf("无法创建游戏缓存：%w", err)
	}
	dir, err := os.MkdirTemp(cacheRoot, "set-")
	if err != nil {
		return "", "", cleanup, err
	}
	cleanup = func() { _ = os.Chmod(filepath.Join(dir, "game.apks"), 0600); _ = os.RemoveAll(dir) }
	success := false
	defer func() {
		if !success {
			cleanup()
		}
	}()
	path = filepath.Join(dir, "game.apks")
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", "", cleanup, err
	}
	h := sha256.New()
	n, copyErr := io.CopyBuffer(io.MultiWriter(out, h), io.NewSectionReader(in, 0, before.Size()), make([]byte, 1<<20))
	if copyErr == nil {
		copyErr = out.Sync()
	}
	closeErr := out.Close()
	if copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		return "", "", cleanup, fmt.Errorf("无法准备游戏文件，请检查磁盘剩余空间：%w", copyErr)
	}
	after, err := in.Stat()
	if err != nil {
		return "", "", cleanup, err
	}
	current, err := os.Stat(source)
	if err != nil || n != before.Size() || !os.SameFile(before, current) || before.Size() != after.Size() || before.Size() != current.Size() || !before.ModTime().Equal(after.ModTime()) || !before.ModTime().Equal(current.ModTime()) {
		return "", "", cleanup, errors.New("复制时游戏包发生了变化，请复制完成后重新启动")
	}
	if err = os.Chmod(path, 0400); err != nil {
		return "", "", cleanup, err
	}
	success = true
	return path, hex.EncodeToString(h.Sum(nil)), cleanup, nil
}
