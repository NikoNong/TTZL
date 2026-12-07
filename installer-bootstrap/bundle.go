package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
)

// Set by the builder before appending the exact, immutable payload manifest.
var expectedManifestSHA string

const footerBytes = 64

var bundleMagic = [16]byte{'T', 'T', 'Z', 'L', 'D', 'E', 'S', 'K', 'T', 'O', 'P', 'S', 'F', 'X', '1', 0}
var errInvalidBundle = errors.New("invalid installation package")
var errCancelled = errors.New("cancelled")

type payloadEntry struct {
	Path   string `json:"path"`
	Offset uint64 `json:"offset"`
	Bytes  uint64 `json:"bytes"`
	SHA256 string `json:"sha256"`
}
type payloadManifest struct {
	Schema       int            `json:"schema"`
	Product      string         `json:"product"`
	Version      string         `json:"version"`
	PayloadBytes uint64         `json:"payloadBytes"`
	Files        []payloadEntry `json:"files"`
}
type bundle struct {
	source        io.ReaderAt
	payloadOffset int64
	manifest      payloadManifest
}

func checkedAdd(a, b uint64) (uint64, bool) {
	if a > math.MaxUint64-b {
		return 0, false
	}
	return a + b, true
}
func validHash(s string) bool {
	b, e := hex.DecodeString(s)
	return e == nil && len(b) == sha256.Size && hex.EncodeToString(b) == s
}

func readBundle(r io.ReaderAt, size int64, expected string) (*bundle, error) {
	if size < footerBytes || !validHash(expected) {
		return nil, errInvalidBundle
	}
	footer := make([]byte, footerBytes)
	if _, e := r.ReadAt(footer, size-footerBytes); e != nil {
		return nil, fmt.Errorf("footer: %w", errInvalidBundle)
	}
	if !bytes.Equal(footer[:16], bundleMagic[:]) || binary.LittleEndian.Uint32(footer[16:20]) != 1 || binary.LittleEndian.Uint32(footer[20:24]) != 0 {
		return nil, errInvalidBundle
	}
	po := binary.LittleEndian.Uint64(footer[24:32])
	pb := binary.LittleEndian.Uint64(footer[32:40])
	mo := binary.LittleEndian.Uint64(footer[40:48])
	mb := binary.LittleEndian.Uint64(footer[48:56])
	total := binary.LittleEndian.Uint64(footer[56:64])
	pEnd, ok := checkedAdd(po, pb)
	if !ok || po < 64 || pEnd != mo || mo > math.MaxInt64 || mb == 0 || mb > 65536 || total != uint64(size) {
		return nil, errInvalidBundle
	}
	mEnd, ok := checkedAdd(mo, mb)
	if !ok || mEnd != uint64(size-footerBytes) {
		return nil, errInvalidBundle
	}
	raw := make([]byte, int(mb))
	if _, e := r.ReadAt(raw, int64(mo)); e != nil {
		return nil, errInvalidBundle
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != expected {
		return nil, errInvalidBundle
	}
	var m payloadManifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if e := dec.Decode(&m); e != nil {
		return nil, errInvalidBundle
	}
	if e := dec.Decode(&struct{}{}); e != io.EOF {
		return nil, errInvalidBundle
	}
	if pb > (64<<30) || m.Schema != 1 || m.Product != "TTZL Desktop" || len(m.Version) == 0 || len(m.Version) > 80 || m.PayloadBytes != pb || len(m.Files) != 2 {
		return nil, errInvalidBundle
	}
	names := []string{"Setup.exe", "游戏包/ttzl/TTZL.apk"}
	var end uint64
	for i, f := range m.Files {
		if f.Path != names[i] || f.Offset != end || f.Bytes == 0 || !validHash(f.SHA256) {
			return nil, errInvalidBundle
		}
		end, ok = checkedAdd(f.Offset, f.Bytes)
		if !ok || end > pb {
			return nil, errInvalidBundle
		}
	}
	if end != pb {
		return nil, errInvalidBundle
	}
	return &bundle{source: r, payloadOffset: int64(po), manifest: m}, nil
}

type progressWriter struct {
	writer   io.Writer
	done     *uint64
	progress func(uint64, uint64) error
	total    uint64
}

func (w *progressWriter) Write(p []byte) (int, error) {
	if w.progress != nil {
		if e := w.progress(*w.done, w.total); e != nil {
			return 0, e
		}
	}
	n, e := w.writer.Write(p)
	*w.done += uint64(n)
	return n, e
}
func (b *bundle) streamEntry(entry payloadEntry, out io.Writer, done *uint64, progress func(uint64, uint64) error) error {
	h := sha256.New()
	src := io.NewSectionReader(b.source, b.payloadOffset+int64(entry.Offset), int64(entry.Bytes))
	w := &progressWriter{io.MultiWriter(out, h), done, progress, b.manifest.PayloadBytes}
	n, e := io.CopyBuffer(w, src, make([]byte, 1<<20))
	if e != nil {
		return e
	}
	if uint64(n) != entry.Bytes || hex.EncodeToString(h.Sum(nil)) != entry.SHA256 {
		return errInvalidBundle
	}
	if progress != nil {
		return progress(*done, b.manifest.PayloadBytes)
	}
	return nil
}
func (b *bundle) verifyPayloads() error {
	var done uint64
	for _, e := range b.manifest.Files {
		if err := b.streamEntry(e, io.Discard, &done, nil); err != nil {
			return err
		}
	}
	return nil
}

// The caller owns a fresh MkdirTemp directory. Paths are the two fixed names above.
// O_EXCL refuses pre-existing targets; no caller or user files are overwritten.
func (b *bundle) extract(root string, progress func(uint64, uint64) error) error {
	info, e := os.Lstat(root)
	if e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("invalid temporary directory")
	}
	var done uint64
	for _, entry := range b.manifest.Files {
		dest := filepath.Join(root, filepath.FromSlash(entry.Path))
		parent := filepath.Dir(dest)
		if e = os.MkdirAll(parent, 0700); e != nil {
			return e
		}
		for p := parent; p != root; p = filepath.Dir(p) {
			i, e := os.Lstat(p)
			if e != nil || !i.IsDir() || i.Mode()&os.ModeSymlink != 0 {
				return errors.New("invalid temporary subdirectory")
			}
		}
		f, e := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		e = b.streamEntry(entry, f, &done, progress)
		if e == nil {
			e = f.Sync()
		}
		closeErr := f.Close()
		if e == nil {
			e = closeErr
		}
		if e != nil {
			return e
		}
	}
	return nil
}
