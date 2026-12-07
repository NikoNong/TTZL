package apkmeta

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const textManifest = `<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.game" android:versionName="2.9.6" android:versionCode="189" android:versionCodeMajor="2"><uses-sdk android:minSdkVersion="21" android:targetSdkVersion="34"/><application><activity android:name=".Hidden" android:enabled="false"><intent-filter><action android:name="android.intent.action.MAIN"/><category android:name="android.intent.category.LAUNCHER"/></intent-filter></activity><activity-alias android:name="Launcher" android:targetActivity=".Game"><intent-filter><action android:name="android.intent.action.MAIN"/><category android:name="android.intent.category.LAUNCHER"/></intent-filter></activity-alias></application></manifest>`

func TestPlainManifest(t *testing.T) {
	info, err := parseManifest([]byte(textManifest))
	if err != nil {
		t.Fatal(err)
	}
	if info.Package != "com.example.game" || info.VersionName != "2.9.6" || info.VersionCode != 2<<32|189 || info.MinSDK != 21 || info.TargetSDK != 34 || info.LaunchActivity != "com.example.game.Launcher" {
		t.Fatalf("unexpected manifest: %+v", info)
	}
	info, err = parseManifest([]byte(`<manifest package="com.example"/>`))
	if err != nil || info.MinSDK != 1 || info.TargetSDK != 1 {
		t.Fatalf("SDK defaults: %+v, %v", info, err)
	}
}

func TestManifestRejectsMalformed(t *testing.T) {
	cases := []string{
		"", "hello", `<manifest/>`, `<manifest package="../escape"/>`,
		`<manifest package="com.example"><application></manifest>`,
		`<manifest package="com.example"/><manifest package="com.second"/>`,
		`<!DOCTYPE manifest><manifest package="com.example"/>`,
		`<manifest package="com.example" package="com.other"/>`,
		`<manifest xmlns:a="http://schemas.android.com/apk/res/android" package="com.example" a:versionCode="4294967296"/>`,
		`<manifest xmlns:a="http://schemas.android.com/apk/res/android" package="com.example"><uses-sdk a:minSdkVersion="Future"/></manifest>`,
		`<manifest package="com.example"><uses-sdk/><uses-sdk/></manifest>`,
		`<manifest package="com.example">` + strings.Repeat("<item>", 256) + strings.Repeat("</item>", 256) + `</manifest>`,
	}
	for i, data := range cases {
		if _, err := parseManifest([]byte(data)); err == nil {
			t.Errorf("case %d accepted malformed input", i)
		}
	}
	if _, err := parseManifest(make([]byte, maxManifestSize+1)); err == nil {
		t.Error("accepted oversized manifest")
	}
}

type testEntry struct{ name, contents string }

func testZIP(t *testing.T, entries []testEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, entry := range entries {
		f, err := w.Create(entry.name)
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
	return b.Bytes()
}

func writeTestAPK(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "input.apk")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadAPKStreamsAndFindsABIs(t *testing.T) {
	data := testZIP(t, []testEntry{{"AndroidManifest.xml", textManifest}, {"lib/arm64-v8a/libgame.so", "fake"}, {"lib/armeabi-v7a/libgame.so", "fake"}, {"assets/data", strings.Repeat("asset", 10000)}})
	info, err := Read(writeTestAPK(t, data))
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(data)
	if info.Bytes != int64(len(data)) || info.SHA256 != hex.EncodeToString(h[:]) || strings.Join(info.ABIs, ",") != "arm64-v8a,armeabi-v7a" || len(info.Signers) != 0 {
		t.Fatalf("unexpected APK info: %+v", info)
	}
}

func TestZIPRejectsUnsafeAndDuplicateEntries(t *testing.T) {
	for _, name := range []string{"../outside", "/absolute", "C:/drive", "lib\\x.so", "assets/../../escape", "assets//file", "./file", "AndroidManifest.xml"} {
		t.Run(name, func(t *testing.T) {
			data := testZIP(t, []testEntry{{"AndroidManifest.xml", textManifest}, {name, "x"}})
			if _, err := Read(writeTestAPK(t, data)); err == nil {
				t.Fatal("unsafe or duplicate member accepted")
			}
		})
	}
}

func TestZIPManifestBombIsBounded(t *testing.T) {
	data := testZIP(t, []testEntry{{"AndroidManifest.xml", strings.Repeat("x", maxManifestSize+1)}})
	if _, err := Read(writeTestAPK(t, data)); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("oversized compressed manifest: %v", err)
	}
}

func TestDirectoryRejectsBoundsAndZIP64(t *testing.T) {
	base := testZIP(t, []testEntry{{"AndroidManifest.xml", textManifest}})
	for _, mutate := range []func([]byte){
		func(b []byte) { binary.LittleEndian.PutUint32(b[len(b)-6:], 0xffffffff) },
		func(b []byte) { binary.LittleEndian.PutUint32(b[len(b)-10:], maxCentralSize+1) },
		func(b []byte) { binary.LittleEndian.PutUint16(b[len(b)-18:], 1) },
		func(b []byte) { binary.LittleEndian.PutUint16(b[len(b)-12:], 0xffff) },
		func(b []byte) { binary.LittleEndian.PutUint16(b[len(b)-2:], 100) },
	} {
		data := append([]byte(nil), base...)
		mutate(data)
		if _, err := readDirectory(bytes.NewReader(data), int64(len(data))); err == nil {
			t.Fatal("invalid ZIP directory accepted")
		}
	}
	for _, data := range [][]byte{nil, make([]byte, 21), make([]byte, 22)} {
		if _, err := readDirectory(bytes.NewReader(data), int64(len(data))); err == nil {
			t.Fatal("missing ZIP directory accepted")
		}
	}
}

// APKMETA_FIXTURES is a path-list of existing APKs; integration tests read them
// in place and never copy or modify them. Normal unit tests need no large APK.
func TestRealAPKFixtures(t *testing.T) {
	paths := os.Getenv("APKMETA_FIXTURES")
	if paths == "" {
		t.Skip("set APKMETA_FIXTURES to inspect existing APKs")
	}
	for _, path := range filepath.SplitList(paths) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			info, err := Read(path)
			if err != nil {
				t.Fatal(err)
			}
			encoded, _ := json.Marshal(info)
			t.Log(string(encoded))
			if info.Package == "" || len(info.SHA256) != 64 || info.Bytes == 0 {
				t.Fatal("incomplete metadata")
			}
		})
	}
}
