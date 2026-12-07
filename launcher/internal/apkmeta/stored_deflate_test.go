package apkmeta

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

// Independent RFC 1951 stored-block encoder for parser tests. Go 1.27's
// flate.NoCompression finishes with a fixed-Huffman empty block, which is
// intentionally outside the Android producer format supported here.
func plainDeflate(data []byte) []byte {
	var out []byte
	for {
		n := len(data)
		if n > 65535 {
			n = 65535
		}
		last := n == len(data)
		var h [5]byte
		if last {
			h[0] = 1
		}
		binary.LittleEndian.PutUint16(h[1:], uint16(n))
		binary.LittleEndian.PutUint16(h[3:], ^uint16(n))
		out = append(out, h[:]...)
		out = append(out, data[:n]...)
		data = data[n:]
		if last {
			return out
		}
	}
}

type testStoredWriter struct {
	bytes.Buffer
	out io.Writer
}

func (w *testStoredWriter) Close() error { _, err := w.out.Write(plainDeflate(w.Bytes())); return err }

func androidSetBytes(t *testing.T, base, split []byte, level int) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	z.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) {
		if level == flate.NoCompression {
			return &testStoredWriter{out: w}, nil
		}
		return flate.NewWriter(w, level)
	})
	for i, name := range []string{"base.apk", "split_crownless_content.apk"} {
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		data := base
		if i == 1 {
			data = split
		}
		if _, err = w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestSignedAndroidDeflateZeroSetAndNegativeCases(t *testing.T) {
	signer := verificationEC(t)
	base := setAPK(t, signer, setPackage, 149, "", "")
	split := setAPK(t, signer, setPackage, 149, ContentSplit, "", testEntry{"assets/multiple-blocks.bin", string(bytes.Repeat([]byte{5}, 200000))})
	data := androidSetBytes(t, base, split, flate.NoCompression)
	info, err := ReadSet(writeSet(t, data))
	if err != nil || len(info.Parts) != 2 || info.Parts[1].Name != "split_crownless_content.apk" {
		t.Fatalf("Android layout rejected: %+v %v", info, err)
	}
	for _, input := range [][]byte{androidSetBytes(t, base, split, flate.BestCompression), androidSetBytes(t, base, setAPK(t, verificationEC(t), setPackage, 149, ContentSplit, ""), flate.NoCompression)} {
		if _, err := ReadSet(writeSet(t, input)); err == nil {
			t.Fatal("Huffman compression or different signer accepted")
		}
	}
	tampered := append([]byte(nil), split...)
	tampered[bytes.Index(tampered, []byte("signed original bytes"))] ^= 1
	if _, err := ReadSet(writeSet(t, androidSetBytes(t, base, tampered, flate.NoCompression))); err == nil {
		t.Fatal("CRC-valid but signature-invalid split accepted")
	}
	broken := append([]byte(nil), data...)
	zr, _ := zip.NewReader(bytes.NewReader(broken), int64(len(broken)))
	offset, _ := zr.File[0].DataOffset()
	broken[offset+3] ^= 1
	if _, err := ReadSet(writeSet(t, broken)); err == nil {
		t.Fatal("invalid DEFLATE LEN/NLEN accepted")
	}
}

func TestSetHonorsSignedBaseSplitHashBinding(t *testing.T) {
	signer := verificationEC(t)
	split := setAPK(t, signer, setPackage, 149, ContentSplit, "")
	hash := sha256.Sum256(split)
	base := setAPK(t, signer, setPackage, 149, "", "", testEntry{"assets/crownless/split2930.sha256", hex.EncodeToString(hash[:]) + "\n"})
	if _, err := ReadSet(writeSet(t, androidSetBytes(t, base, split, flate.NoCompression))); err != nil {
		t.Fatal(err)
	}
	other := setAPK(t, signer, setPackage, 149, ContentSplit, "", testEntry{"assets/other.bin", "same version and signer, different build"})
	if _, err := ReadSet(writeSet(t, androidSetBytes(t, base, other, flate.NoCompression))); err == nil {
		t.Fatal("signed base binding ignored for same-signer/same-version resource swap")
	}
}

func TestStoredDeflateReaderRandomAccessAndBounds(t *testing.T) {
	rng := rand.New(rand.NewSource(124))
	payload := make([]byte, 300005)
	rng.Read(payload)
	var compressed bytes.Buffer
	compressed.Write(plainDeflate(payload))
	framed := append([]byte("prefix bytes"), compressed.Bytes()...)
	r, err := indexStoredDeflate(bytes.NewReader(framed), 12, int64(compressed.Len()), int64(len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		offset := rng.Intn(len(payload))
		size := rng.Intn(80000) + 1
		got := make([]byte, size)
		n, err := r.ReadAt(got, int64(offset))
		want := size
		if want > len(payload)-offset {
			want = len(payload) - offset
		}
		if n != want || !bytes.Equal(got[:n], payload[offset:offset+n]) || (size > want && err != io.EOF) || (size == want && err != nil) {
			t.Fatalf("cross-block ReadAt mismatch offset=%d size=%d n=%d err=%v", offset, size, n, err)
		}
	}
	if n, err := r.ReadAt(make([]byte, 1), int64(len(payload))); n != 0 || err != io.EOF {
		t.Fatal("EOF not enforced")
	}
	if _, err := r.ReadAt(make([]byte, 1), -1); err == nil {
		t.Fatal("negative offset accepted")
	}
	for _, test := range []struct {
		data     []byte
		expanded int64
	}{{compressed.Bytes()[:compressed.Len()-1], int64(len(payload))}, {append(append([]byte(nil), compressed.Bytes()...), 0), int64(len(payload))}, {compressed.Bytes(), int64(len(payload) - 1)}} {
		if _, err := indexStoredDeflate(bytes.NewReader(test.data), 0, int64(len(test.data)), test.expanded); err == nil {
			t.Fatal("truncated/trailing/size mismatch accepted")
		}
	}
}

func TestActualAndroidGameApkArchiveExport(t *testing.T) {
	path := filepath.Join("testdata", "android-export.apks")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := ReadSet(path)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(filepath.Join("testdata", "android-export.json"))
	if err != nil {
		t.Fatal(err)
	}
	var expected struct {
		SHA256 string            `json:"sha256"`
		Parts  map[string]string `json:"parts"`
	}
	if err := json.Unmarshal(manifest, &expected); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(data)
	if expected.SHA256 != hex.EncodeToString(hash[:]) || meta.SHA256 != expected.SHA256 || len(meta.Signers) != 1 || len(meta.Parts) != 2 {
		t.Fatal("actual Java writer fixture integrity differs")
	}
	for _, part := range meta.Parts {
		if expected.Parts[part.Name] != part.SHA256 {
			t.Fatal("real Android exported APK bytes changed")
		}
	}
}
