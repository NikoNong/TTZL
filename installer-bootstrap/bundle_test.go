package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

type zeroReader struct{}

func (zeroReader) ReadAt(p []byte, off int64) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

type segment struct {
	offset, size int64
	reader       io.ReaderAt
}
type segmentedReader struct{ segments []segment }

func (r segmentedReader) ReadAt(p []byte, off int64) (int, error) {
	total := 0
	for len(p) > 0 {
		found := false
		for _, s := range r.segments {
			if off < s.offset || off >= s.offset+s.size {
				continue
			}
			found = true
			n := int64(len(p))
			if n > s.offset+s.size-off {
				n = s.offset + s.size - off
			}
			got, e := s.reader.ReadAt(p[:int(n)], off-s.offset)
			total += got
			off += int64(got)
			p = p[got:]
			if e != nil && e != io.EOF {
				return total, e
			}
			if got < int(n) {
				return total, io.EOF
			}
			break
		}
		if !found {
			return total, io.EOF
		}
	}
	return total, nil
}

type changedReader struct {
	reader io.ReaderAt
	offset int64
}

func (r changedReader) ReadAt(p []byte, off int64) (int, error) {
	n, e := r.reader.ReadAt(p, off)
	if r.offset >= off && r.offset < off+int64(n) {
		p[r.offset-off] ^= 0x80
	}
	return n, e
}
func shaBytes(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func encodeFooter(po, pb, mo, mb, total uint64) []byte {
	f := make([]byte, footerBytes)
	copy(f, bundleMagic[:])
	binary.LittleEndian.PutUint32(f[16:20], 1)
	for i, v := range []uint64{po, pb, mo, mb, total} {
		binary.LittleEndian.PutUint64(f[24+i*8:32+i*8], v)
	}
	return f
}
func makeMapped(prefix io.ReaderAt, prefixSize int64, setup, apk io.ReaderAt, m payloadManifest, mutate func(*payloadManifest)) (segmentedReader, int64, string, int64) {
	if mutate != nil {
		mutate(&m)
	}
	raw, _ := json.Marshal(m)
	po := uint64(prefixSize)
	mo := po + m.PayloadBytes
	total := mo + uint64(len(raw)) + footerBytes
	footer := encodeFooter(po, m.PayloadBytes, mo, uint64(len(raw)), total)
	r := segmentedReader{[]segment{{0, prefixSize, prefix}, {prefixSize, int64(m.Files[0].Bytes), setup}, {prefixSize + int64(m.Files[0].Bytes), int64(m.Files[1].Bytes), apk}, {int64(mo), int64(len(raw)), bytes.NewReader(raw)}, {int64(mo) + int64(len(raw)), footerBytes, bytes.NewReader(footer)}}}
	return r, int64(total), shaBytes(raw), int64(mo)
}
func fixture(t *testing.T, prefix int64, mutate func(*payloadManifest)) (segmentedReader, int64, string, int64) {
	t.Helper()
	setup := []byte("MZ real fixture setup bytes")
	apk := bytes.Repeat([]byte("APK fixture bytes"), 501)
	m := payloadManifest{1, "TTZL Desktop", "0.2.0", uint64(len(setup) + len(apk)), []payloadEntry{{"Setup.exe", 0, uint64(len(setup)), shaBytes(setup)}, {"游戏包/ttzl/TTZL.apk", uint64(len(setup)), uint64(len(apk)), shaBytes(apk)}}}
	return makeMapped(zeroReader{}, prefix, bytes.NewReader(setup), bytes.NewReader(apk), m, mutate)
}
func TestRealExtractionAndNoClobber(t *testing.T) {
	r, size, expected, _ := fixture(t, 4096, nil)
	b, e := readBundle(r, size, expected)
	if e != nil {
		t.Fatal(e)
	}
	root := filepath.Join(t.TempDir(), "中文 安装 临时目录")
	if e = os.Mkdir(root, 0700); e != nil {
		t.Fatal(e)
	}
	if e = b.extract(root, nil); e != nil {
		t.Fatal(e)
	}
	for _, entry := range b.manifest.Files {
		raw, e := os.ReadFile(filepath.Join(root, filepath.FromSlash(entry.Path)))
		if e != nil || shaBytes(raw) != entry.SHA256 {
			t.Fatal("wrong extraction", e)
		}
	}
	if e = b.extract(root, nil); e == nil {
		t.Fatal("existing paths were overwritten")
	}
}
func TestLarge64BitOffsets(t *testing.T) {
	r, size, expected, _ := fixture(t, (1<<32)+4096, nil)
	b, e := readBundle(r, size, expected)
	if e != nil {
		t.Fatal(e)
	}
	if e = b.verifyPayloads(); e != nil {
		t.Fatal(e)
	}
}
func TestTruncationAndTamper(t *testing.T) {
	r, size, expected, mo := fixture(t, 4096, nil)
	if _, e := readBundle(r, size-1, expected); e == nil {
		t.Fatal("truncated bundle accepted")
	}
	if _, e := readBundle(changedReader{r, mo}, size, expected); e == nil {
		t.Fatal("changed manifest accepted")
	}
	b, e := readBundle(changedReader{r, 4096}, size, expected)
	if e != nil {
		t.Fatal(e)
	}
	if e = b.verifyPayloads(); !errors.Is(e, errInvalidBundle) {
		t.Fatal("changed setup accepted", e)
	}
}
func TestInvalidLayoutAndTraversal(t *testing.T) {
	for _, change := range []func(*payloadManifest){func(m *payloadManifest) { m.Files[1].Path = "../TTZL.apk" }, func(m *payloadManifest) { m.Files[1].Offset-- }, func(m *payloadManifest) { m.Files[1].Bytes = ^uint64(0) }, func(m *payloadManifest) { m.Files = append(m.Files, m.Files[1]) }} {
		r, size, expected, _ := fixture(t, 4096, change)
		if _, e := readBundle(r, size, expected); e == nil {
			t.Fatal("invalid manifest accepted")
		}
	}
}
func TestCancel(t *testing.T) {
	r, size, expected, _ := fixture(t, 4096, nil)
	b, e := readBundle(r, size, expected)
	if e != nil {
		t.Fatal(e)
	}
	if e = b.extract(t.TempDir(), func(done, total uint64) error { return errCancelled }); !errors.Is(e, errCancelled) {
		t.Fatal("cancellation ignored", e)
	}
}

// Uses the real 2.7GB original APK and real NSIS bytes through bounded ReaderAt
// segments. No synthetic APK, second multi-GB artifact, or Windows execution.
func TestApprovedRealPayloadStream(t *testing.T) {
	setupPath, apkPath, stubPath, manifestPath := os.Getenv("SFX_TEST_SETUP"), os.Getenv("SFX_TEST_APK"), os.Getenv("SFX_TEST_STUB"), os.Getenv("SFX_TEST_MANIFEST")
	if setupPath == "" || apkPath == "" || stubPath == "" || manifestPath == "" {
		t.Skip("real source files not supplied")
	}
	setup, e := os.Open(setupPath)
	if e != nil {
		t.Fatal(e)
	}
	defer setup.Close()
	apk, e := os.Open(apkPath)
	if e != nil {
		t.Fatal(e)
	}
	defer apk.Close()
	stub, e := os.Open(stubPath)
	if e != nil {
		t.Fatal(e)
	}
	defer stub.Close()
	info, _ := stub.Stat()
	raw, e := os.ReadFile(manifestPath)
	if e != nil {
		t.Fatal(e)
	}
	var m payloadManifest
	if e = json.Unmarshal(raw, &m); e != nil {
		t.Fatal(e)
	}
	if m.Files[1].Bytes != 2721091488 || m.Files[1].SHA256 != "67beb3fc0783d908da71051b16fa2df8821e60ba28c3e9079add8cd9f9e7c947" {
		t.Fatal("not the approved original APK")
	}
	r, _, _, _ := makeMapped(stub, info.Size(), setup, apk, m, nil)
	// Preserve the Python builder's exact canonical UTF-8 manifest bytes.
	mo := info.Size() + int64(m.PayloadBytes)
	size := mo + int64(len(raw)) + footerBytes
	expected := shaBytes(raw)
	r.segments[3] = segment{mo, int64(len(raw)), bytes.NewReader(raw)}
	r.segments[4] = segment{mo + int64(len(raw)), footerBytes, bytes.NewReader(encodeFooter(uint64(info.Size()), m.PayloadBytes, uint64(mo), uint64(len(raw)), uint64(size)))}
	stubBytes, e := os.ReadFile(stubPath)
	if e != nil || !bytes.Contains(stubBytes, []byte(expected)) {
		t.Fatal("manifest SHA is not bound into the real compiled stub", e)
	}
	b, e := readBundle(r, size, expected)
	if e != nil {
		t.Fatal(e)
	}
	if e = b.verifyPayloads(); e != nil {
		t.Fatal("real bytes failed", e)
	}
	if _, e = readBundle(r, size-17, expected); e == nil {
		t.Fatal("truncated real container accepted")
	}
	if _, e = readBundle(changedReader{r, mo}, size, expected); e == nil {
		t.Fatal("tampered real manifest accepted")
	}
	b, e = readBundle(changedReader{r, info.Size()}, size, expected)
	if e != nil {
		t.Fatal(e)
	}
	if e = b.verifyPayloads(); !errors.Is(e, errInvalidBundle) {
		t.Fatal("tampered real NSIS accepted", e)
	}
	b, e = readBundle(changedReader{r, info.Size() + int64(m.Files[0].Bytes) + int64(m.Files[1].Bytes) - 1}, size, expected)
	if e != nil {
		t.Fatal(e)
	}
	if e = b.verifyPayloads(); !errors.Is(e, errInvalidBundle) {
		t.Fatal("tampered real APK accepted", e)
	}
	t.Logf("verified real NSIS=%d APK=%d bytes; truncation, manifest, NSIS, APK corruption rejected; Windows execution not performed", m.Files[0].Bytes, m.Files[1].Bytes)
}
