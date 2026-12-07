// Package testapk makes small, genuinely signed synthetic inputs for tests.
// These fixtures contain no playable game and no production signing keys.
package testapk

import (
	"archive/zip"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"fmt"
	"math/big"
	"testing"
	"time"
)

type Signer struct {
	key          *ecdsa.PrivateKey
	cert, public []byte
}

func NewSigner(t *testing.T) Signer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Desktop signed test fixture only"}, NotBefore: time.Unix(0, 0), NotAfter: time.Unix(1, 0)}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(key.Public())
	if err != nil {
		t.Fatal(err)
	}
	return Signer{key, cert, public}
}

func u32(n uint32) []byte   { b := make([]byte, 4); binary.LittleEndian.PutUint32(b, n); return b }
func u64(n uint64) []byte   { b := make([]byte, 8); binary.LittleEndian.PutUint64(b, n); return b }
func lp(data []byte) []byte { return append(u32(uint32(len(data))), data...) }

func APK(t *testing.T, signer Signer, pkg string, code uint64, split string, payload ...[]byte) []byte {
	t.Helper()
	return apk(t, signer, pkg, code, split, "", payload...)
}

func BoundBase(t *testing.T, signer Signer, pkg string, code uint64, splitHash string) []byte {
	t.Helper()
	return apk(t, signer, pkg, code, "", splitHash)
}

func apk(t *testing.T, signer Signer, pkg string, code uint64, split, binding string, payload ...[]byte) []byte {
	t.Helper()
	attrs, app := "", `<application><activity android:name=".Main"><intent-filter><action android:name="android.intent.action.MAIN"/><category android:name="android.intent.category.LAUNCHER"/></intent-filter></activity></application>`
	if split != "" {
		attrs, app = fmt.Sprintf(`split="%s"`, split), `<application android:hasCode="false"/>`
	}
	manifest := fmt.Sprintf(`<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="%s" android:versionCode="%d" android:versionName="test-%d" %s>%s</manifest>`, pkg, code, code, attrs, app)
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	asset := "This is only a signed test fixture."
	if len(payload) > 0 {
		asset = string(payload[0])
	}
	entries := [][2]string{{"AndroidManifest.xml", manifest}, {"assets/fixture.txt", asset}}
	if binding != "" {
		entries = append(entries, [2]string{"assets/crownless/split2930.sha256", binding + "\n"})
	}
	for _, entry := range entries {
		f, err := w.CreateHeader(&zip.FileHeader{Name: entry[0], Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte(entry[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	base := b.Bytes()
	eocd := len(base) - 22
	central := int(binary.LittleEndian.Uint32(base[eocd+16:]))
	// Independent APK v2 content-digest construction. Each section starts a
	// new chunk boundary, even when a previous section was under 1 MiB.
	var digests []byte
	var count uint32
	for _, section := range [][]byte{base[:central], base[central:eocd], base[eocd:]} {
		for len(section) > 0 {
			n := len(section)
			if n > 1<<20 {
				n = 1 << 20
			}
			h := sha256.New()
			h.Write([]byte{0xa5})
			h.Write(u32(uint32(n)))
			h.Write(section[:n])
			digests = append(digests, h.Sum(nil)...)
			count++
			section = section[n:]
		}
	}
	h := sha256.New()
	h.Write([]byte{0x5a})
	h.Write(u32(count))
	h.Write(digests)
	record := append(u32(0x0201), lp(h.Sum(nil))...)
	signed := append(lp(lp(record)), lp(lp(signer.cert))...)
	signed = append(signed, lp(nil)...)
	digest := sha256.Sum256(signed)
	sig, err := ecdsa.SignASN1(rand.Reader, signer.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	sigRecord := append(u32(0x0201), lp(sig)...)
	signerRecord := append(lp(signed), lp(lp(sigRecord))...)
	signerRecord = append(signerRecord, lp(signer.public)...)
	scheme := lp(lp(signerRecord))
	pair := append(u32(0x7109871a), scheme...)
	pairs := append(u64(uint64(len(pair))), pair...)
	blockSize := uint64(len(pairs) + 24)
	block := append(u64(blockSize), pairs...)
	block = append(block, u64(blockSize)...)
	block = append(block, []byte("APK Sig Block 42")...)
	result := append(append(append([]byte(nil), base[:central]...), block...), base[central:]...)
	binary.LittleEndian.PutUint32(result[eocd+len(block)+16:], uint32(central+len(block)))
	return result
}

func Set(t *testing.T, base, content []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for i, name := range []string{"base.apk", "crownless_content.apk"} {
		f, err := w.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		data := base
		if i == 1 {
			data = content
		}
		if _, err = f.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
