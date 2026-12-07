package apkmeta

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const setPackage = "com.easytech.androidttzldomesday.ew6u3"

func TestReadActualReleaseSet(t *testing.T) {
	path := os.Getenv("TTZL_RELEASE_SET_PATH")
	if path == "" {
		t.Skip("actual release APKS was not requested")
	}
	var expected struct {
		Bytes   int64  `json:"bytes"`
		SHA256  string `json:"sha256"`
		Members []struct {
			Path   string `json:"path"`
			Bytes  int64  `json:"bytes"`
			SHA256 string `json:"sha256"`
		} `json:"members"`
	}
	receipt, err := os.ReadFile(path + ".build.json")
	if err != nil || json.Unmarshal(receipt, &expected) != nil || expected.SHA256 == "" || len(expected.Members) != 2 {
		t.Fatalf("invalid actual release receipt: %v", err)
	}
	started := time.Now()
	info, err := ReadSet(path)
	if err != nil {
		t.Fatalf("actual %d-byte release ReadSet failed: %v", expected.Bytes, err)
	}
	if info.SHA256 != expected.SHA256 || info.Bytes != expected.Bytes || info.Package != setPackage || info.Container != "apks" || len(info.Parts) != 2 || len(info.Signers) == 0 {
		t.Fatalf("actual release differs: %+v", info)
	}
	for i, part := range info.Parts {
		want := expected.Members[i]
		if part.Name != want.Path || part.SHA256 != want.SHA256 || part.Bytes != want.Bytes {
			t.Fatalf("actual release member differs: %+v", part)
		}
	}
	if output := os.Getenv("TTZL_RELEASE_SET_REPORT"); output != "" {
		data, err := json.MarshalIndent(map[string]any{"passed": true, "path": path, "metadata": info,
			"elapsedSeconds": time.Since(started).Seconds(), "everyAPKSignatureAndCRCVerified": true,
			"actualWholeContainerSHA256Verified": true, "runtimeTested": false}, "", "  ")
		if err != nil || os.WriteFile(output, append(data, '\n'), 0600) != nil {
			t.Fatal("cannot write actual release verification report")
		}
	}
}

func setAPK(t *testing.T, signer verificationFixture, pkg string, code int, split, extra string, entries ...testEntry) []byte {
	t.Helper()
	var manifest string
	if split == "" {
		manifest = fmt.Sprintf(`<manifest xmlns:android="%s" package="%s" android:versionCode="%d" android:versionName="2.9.37" %s><application><activity android:name=".Main"><intent-filter><action android:name="android.intent.action.MAIN"/><category android:name="android.intent.category.LAUNCHER"/></intent-filter></activity></application></manifest>`, androidNS, pkg, code, extra)
	} else {
		manifest = fmt.Sprintf(`<manifest xmlns:android="%s" package="%s" android:versionCode="%d" split="%s" %s><application android:hasCode="false"/></manifest>`, androidNS, pkg, code, split, extra)
	}
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	entries = append([]testEntry{{"AndroidManifest.xml", manifest}, {"assets/test.bin", "signed original bytes"}}, entries...)
	for _, entry := range entries {
		f, err := w.CreateHeader(&zip.FileHeader{Name: entry.name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte(entry.contents)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return signedFixtureAPK(t, b.Bytes(), signer)
}

type setMember struct {
	name   string
	data   []byte
	method uint16
}

func setBytes(t *testing.T, members ...setMember) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, m := range members {
		f, err := w.CreateHeader(&zip.FileHeader{Name: m.name, Method: m.method})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(m.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func writeSet(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "game.apks")
	if err := os.WriteFile(p, data, 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadSignedSetPreservesAndIdentifiesBothAPKBytes(t *testing.T) {
	signer := verificationEC(t)
	base := setAPK(t, signer, setPackage, 149, "", "")
	content := setAPK(t, signer, setPackage, 149, ContentSplit, "")
	data := setBytes(t, setMember{"crownless_content.apk", content, zip.Store}, setMember{"base.apk", base, zip.Store})
	p := writeSet(t, data)
	info, err := ReadSet(p)
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(data)
	if info.Container != "apks" || info.Package != setPackage || info.VersionCode != 149 || info.Bytes != int64(len(data)) || info.SHA256 != hex.EncodeToString(want[:]) || len(info.Parts) != 2 || len(info.Signers) != 1 || info.LaunchActivity != setPackage+".Main" {
		t.Fatalf("wrong set metadata: %+v", info)
	}
	for i, part := range [][]byte{base, content} {
		hash := sha256.Sum256(part)
		if info.Parts[i].SHA256 != hex.EncodeToString(hash[:]) || info.Parts[i].Bytes != int64(len(part)) {
			t.Fatalf("part metadata differs: %+v", info.Parts[i])
		}
	}
	after, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(data, after) {
		t.Fatal("input APKS was modified")
	}
}

func TestRejectUnsupportedOrUnauthenticatedSets(t *testing.T) {
	signer := verificationEC(t)
	base := setAPK(t, signer, setPackage, 149, "", "")
	content := setAPK(t, signer, setPackage, 149, ContentSplit, "")
	baseMember := setMember{"base.apk", base, zip.Store}
	contentMember := setMember{"crownless_content.apk", content, zip.Store}
	tampered := append([]byte(nil), content...)
	tampered[bytes.Index(tampered, []byte("signed original bytes"))] ^= 1
	badSignature := signer
	badSignature.badSignature = true
	otherSigner := verificationEC(t)
	innerZIP64 := append([]byte(nil), content...)
	binary.LittleEndian.PutUint32(innerZIP64[len(innerZIP64)-22+16:], 0xffffffff)
	cases := []struct {
		name    string
		members []setMember
	}{
		{"missing-split", []setMember{baseMember}},
		{"duplicate-name", []setMember{baseMember, baseMember}},
		{"extra-device-variant", []setMember{baseMember, contentMember, {"config.arm64.apk", content, zip.Store}}},
		{"path-traversal", []setMember{baseMember, {"../crownless_content.apk", content, zip.Store}}},
		{"nested-path", []setMember{baseMember, {"splits/crownless_content.apk", content, zip.Store}}},
		{"compressed-member", []setMember{baseMember, {"crownless_content.apk", content, zip.Deflate}}},
		{"different-signer", []setMember{baseMember, {"crownless_content.apk", setAPK(t, otherSigner, setPackage, 149, ContentSplit, ""), zip.Store}}},
		{"different-version", []setMember{baseMember, {"crownless_content.apk", setAPK(t, signer, setPackage, 148, ContentSplit, ""), zip.Store}}},
		{"different-package", []setMember{baseMember, {"crownless_content.apk", setAPK(t, signer, "com.easytech.other", 149, ContentSplit, ""), zip.Store}}},
		{"second-base", []setMember{baseMember, {"crownless_content.apk", base, zip.Store}}},
		{"base-is-split", []setMember{{"base.apk", content, zip.Store}, contentMember}},
		{"wrong-split-name", []setMember{baseMember, {"crownless_content.apk", setAPK(t, signer, setPackage, 149, "config.arm64_v8a", ""), zip.Store}}},
		{"configuration-split", []setMember{baseMember, {"crownless_content.apk", setAPK(t, signer, setPackage, 149, ContentSplit, `android:configForSplit="base"`), zip.Store}}},
		{"extra-executable", []setMember{baseMember, {"crownless_content.apk", setAPK(t, signer, setPackage, 149, ContentSplit, "", testEntry{"classes.dex", "dex"}), zip.Store}}},
		{"extra-native-library", []setMember{baseMember, {"crownless_content.apk", setAPK(t, signer, setPackage, 149, ContentSplit, "", testEntry{"lib/arm64-v8a/libextra.so", "elf"}), zip.Store}}},
		{"invalid-signature", []setMember{baseMember, {"crownless_content.apk", setAPK(t, badSignature, setPackage, 149, ContentSplit, ""), zip.Store}}},
		{"tampered-content", []setMember{baseMember, {"crownless_content.apk", tampered, zip.Store}}},
		{"unsigned-split", []setMember{baseMember, {"crownless_content.apk", verificationBase(t, 0), zip.Store}}},
		{"inner-zip64", []setMember{baseMember, {"crownless_content.apk", innerZIP64, zip.Store}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ReadSet(writeSet(t, setBytes(t, tc.members...))); err == nil {
				t.Fatal("unsupported/invalid APKS accepted")
			}
		})
	}
}

func TestStoredAndroidFilenameLayoutKeepsAuthenticationAndCodecChecks(t *testing.T) {
	signer := verificationEC(t)
	base := setAPK(t, signer, setPackage, 149, "", "")
	split := setAPK(t, signer, setPackage, 149, ContentSplit, "")
	data := setBytes(t, setMember{"base.apk", base, zip.Store}, setMember{"split_crownless_content.apk", split, zip.Store})
	for _, input := range [][]byte{data, outerZIP64(t, data)} {
		info, err := ReadSet(writeSet(t, input))
		if err != nil || len(info.Parts) != 2 || info.Parts[1].Name != "split_crownless_content.apk" {
			t.Fatalf("desktop STORED layout rejected: %+v %v", info, err)
		}
	}
	tampered := append([]byte(nil), split...)
	tampered[bytes.Index(tampered, []byte("signed original bytes"))] ^= 1
	for _, members := range [][]setMember{
		{{"base.apk", base, zip.Store}, {"split_crownless_content.apk", tampered, zip.Store}},
		{{"base.apk", base, zip.Store}, {"split_crownless_content.apk", setAPK(t, verificationEC(t), setPackage, 149, ContentSplit, ""), zip.Store}},
		{{"base.apk", base, zip.Store}, {"split_crownless_content.apk", split, zip.Deflate}},
		{{"base.apk", base, zip.Deflate}, {"split_crownless_content.apk", split, zip.Store}},
		{{"base.apk", base, zip.Deflate}, {"crownless_content.apk", split, zip.Deflate}},
	} {
		if _, err := ReadSet(writeSet(t, setBytes(t, members...))); err == nil {
			t.Fatal("tampering, signer swap or unreviewed mixed codecs accepted")
		}
	}
}

func outerZIP64(t *testing.T, data []byte) []byte {
	t.Helper()
	i := len(data) - 22
	end := append([]byte(nil), data[i:]...)
	var rec [76]byte
	binary.LittleEndian.PutUint32(rec[:], 0x06064b50)
	binary.LittleEndian.PutUint64(rec[4:], 44)
	binary.LittleEndian.PutUint16(rec[12:], 45)
	binary.LittleEndian.PutUint16(rec[14:], 45)
	binary.LittleEndian.PutUint64(rec[24:], 2)
	binary.LittleEndian.PutUint64(rec[32:], 2)
	binary.LittleEndian.PutUint64(rec[40:], uint64(u32(end[12:])))
	binary.LittleEndian.PutUint64(rec[48:], uint64(u32(end[16:])))
	binary.LittleEndian.PutUint32(rec[56:], 0x07064b50)
	binary.LittleEndian.PutUint64(rec[64:], uint64(i))
	binary.LittleEndian.PutUint32(rec[72:], 1)
	binary.LittleEndian.PutUint16(end[8:], 0xffff)
	binary.LittleEndian.PutUint16(end[10:], 0xffff)
	binary.LittleEndian.PutUint32(end[12:], 0xffffffff)
	binary.LittleEndian.PutUint32(end[16:], 0xffffffff)
	return append(append(append([]byte(nil), data[:i]...), rec[:]...), end...)
}

func TestOuterZIP64AcceptedButAmbiguousZIPsRejected(t *testing.T) {
	signer := verificationEC(t)
	data := setBytes(t, setMember{"base.apk", setAPK(t, signer, setPackage, 149, "", ""), zip.Store}, setMember{"crownless_content.apk", setAPK(t, signer, setPackage, 149, ContentSplit, ""), zip.Store})
	if _, err := ReadSet(writeSet(t, outerZIP64(t, data))); err != nil {
		t.Fatalf("outer ZIP64 rejected: %v", err)
	}
	for _, kind := range []string{"local-name", "local-method", "CRC", "trailing-junk", "huge-directory-count", "size-bomb", "encrypted"} {
		t.Run(kind, func(t *testing.T) {
			bad := append([]byte(nil), data...)
			central := int(u32(bad[len(bad)-22+16:]))
			switch kind {
			case "local-name":
				bad[30] = 'x'
			case "local-method":
				binary.LittleEndian.PutUint16(bad[8:], zip.Deflate)
			case "CRC":
				bad[central+16] ^= 1
			case "trailing-junk":
				bad = append(bad, 'x')
			case "huge-directory-count":
				binary.LittleEndian.PutUint16(bad[len(bad)-22+10:], 0xfffe)
			case "size-bomb":
				binary.LittleEndian.PutUint32(bad[central+24:], 0xfffffffe)
			case "encrypted":
				binary.LittleEndian.PutUint16(bad[6:], 1)
				binary.LittleEndian.PutUint16(bad[central+8:], 1)
			}
			if _, err := ReadSet(writeSet(t, bad)); err == nil {
				t.Fatal("ambiguous/bomb archive accepted")
			}
		})
	}
}

func TestOuterForcedZIP64LocalHeadersPreserveOriginalAPKs(t *testing.T) {
	signer := verificationEC(t)
	// Python ZipFile.open(..., force_zip64=True) reserves ZIP64 local sizes
	// even when the final member fits in ZIP32. Our release packer can do so.
	var body, central []byte
	for _, part := range []setMember{{"base.apk", setAPK(t, signer, setPackage, 149, "", ""), zip.Store}, {"crownless_content.apk", setAPK(t, signer, setPackage, 149, ContentSplit, ""), zip.Store}} {
		offset := len(body)
		crc := crc32.ChecksumIEEE(part.data)
		h := make([]byte, 30)
		binary.LittleEndian.PutUint32(h, 0x04034b50)
		binary.LittleEndian.PutUint16(h[4:], 45)
		binary.LittleEndian.PutUint32(h[14:], crc)
		binary.LittleEndian.PutUint32(h[18:], 0xffffffff)
		binary.LittleEndian.PutUint32(h[22:], 0xffffffff)
		binary.LittleEndian.PutUint16(h[26:], uint16(len(part.name)))
		binary.LittleEndian.PutUint16(h[28:], 20)
		extra := make([]byte, 20)
		binary.LittleEndian.PutUint16(extra, 1)
		binary.LittleEndian.PutUint16(extra[2:], 16)
		binary.LittleEndian.PutUint64(extra[4:], uint64(len(part.data)))
		binary.LittleEndian.PutUint64(extra[12:], uint64(len(part.data)))
		body = append(body, h...)
		body = append(body, part.name...)
		body = append(body, extra...)
		body = append(body, part.data...)
		c := make([]byte, 46)
		binary.LittleEndian.PutUint32(c, 0x02014b50)
		binary.LittleEndian.PutUint16(c[4:], 45)
		binary.LittleEndian.PutUint16(c[6:], 45)
		binary.LittleEndian.PutUint32(c[16:], crc)
		binary.LittleEndian.PutUint32(c[20:], uint32(len(part.data)))
		binary.LittleEndian.PutUint32(c[24:], uint32(len(part.data)))
		binary.LittleEndian.PutUint16(c[28:], uint16(len(part.name)))
		binary.LittleEndian.PutUint32(c[42:], uint32(offset))
		central = append(central, c...)
		central = append(central, part.name...)
	}
	e := make([]byte, 22)
	binary.LittleEndian.PutUint32(e, 0x06054b50)
	binary.LittleEndian.PutUint16(e[8:], 2)
	binary.LittleEndian.PutUint16(e[10:], 2)
	binary.LittleEndian.PutUint32(e[12:], uint32(len(central)))
	binary.LittleEndian.PutUint32(e[16:], uint32(len(body)))
	data := append(append(body, central...), e...)
	for _, candidate := range [][]byte{data, outerZIP64(t, data)} {
		if _, err := ReadSet(writeSet(t, candidate)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSplitManifestFieldsAreReadForTextAndBinaryParsers(t *testing.T) {
	// Both XML readers feed the same manifestState.start path. This checks
	// empty split attributes too: they must never masquerade as the base.
	for _, split := range []string{"", ContentSplit} {
		m := fmt.Sprintf(`<manifest xmlns:android="%s" package="%s" split="%s" android:configForSplit="base" android:isSplitRequired="true"><uses-split android:name="other"/></manifest>`, androidNS, setPackage, split)
		info, err := parseManifest([]byte(m))
		if err != nil || !info.SplitPresent || info.Split != split || info.ConfigForSplit != "base" || !info.SplitRequired || strings.Join(info.UsesSplits, ",") != "other" {
			t.Fatalf("split metadata lost: %+v %v", info, err)
		}
	}
	for _, utf8 := range []bool{true, false} {
		pool := []string{"manifest", "package", setPackage, "split", ContentSplit, androidNS, "android", "configForSplit", "base", "isSplitRequired", "uses-split", "name", "other"}
		body := testStringPool(pool, utf8)
		body = append(body, chunk(0x0100, 16, appendU32(appendU32(nil, 6), 5))...)
		body = append(body, testStart(0, binaryAttr{noString, 1, 3, 2}, binaryAttr{noString, 3, 3, 4}, binaryAttr{5, 7, 3, 8}, binaryAttr{5, 9, 0x12, 1})...)
		body = append(body, testStart(10, binaryAttr{5, 11, 3, 12})...)
		body = append(body, testEnd(10)...)
		body = append(body, testEnd(0)...)
		body = append(body, chunk(0x0101, 16, appendU32(appendU32(nil, 6), 5))...)
		info, err := parseManifest(chunk(3, 8, body))
		if err != nil || !info.SplitPresent || info.Split != ContentSplit || info.ConfigForSplit != "base" || !info.SplitRequired || strings.Join(info.UsesSplits, ",") != "other" {
			t.Fatalf("binary split metadata lost: %+v %v", info, err)
		}
	}
}
