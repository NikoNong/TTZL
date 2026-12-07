package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"ttzlpc/internal/apkmeta"
	"ttzlpc/internal/testapk"
)

const signedSetPackage = "com.easytech.androidttzldomesday.ew6u3"

func signedAppSet(t *testing.T, signer testapk.Signer, code uint64) []byte {
	t.Helper()
	return testapk.Set(t, testapk.APK(t, signer, signedSetPackage, code, ""), testapk.APK(t, signer, signedSetPackage, code, apkmeta.ContentSplit))
}

func writeAppInput(t *testing.T, path string, data []byte) string {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSignedAPKSImportAPIStatusDiscoveryAndUpdateIdentity(t *testing.T) {
	a := integrationApp(t)
	if err := a.setProfile("crownless"); err != nil {
		t.Fatal(err)
	}
	a.verifySigners = apkmeta.VerifySigners
	signer := testapk.NewSigner(t)
	dir := filepath.Join(a.gameDir, "crownless")
	source := writeAppInput(t, filepath.Join(dir, "Crownless.apks"), signedAppSet(t, signer, 149))
	writeAppInput(t, filepath.Join(dir, "unrelated.zip"), []byte("not a game"))
	writeAppInput(t, filepath.Join(dir, "old.APK"), testapk.APK(t, signer, signedSetPackage, 148, ""))
	files, err := a.gameFiles()
	if err != nil || len(files) != 2 || files[0].Path != source {
		t.Fatalf("APKS discovery failed: %+v %v", files, err)
	}
	body, _ := json.Marshal(map[string]string{"path": source})
	r := appRequest(a, "POST", "/api/import", string(body), a.token, a.host, "", "application/json")
	if r.Code != 200 {
		t.Fatalf("APKS API import failed: %s", r.Body.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		a.mu.Lock()
		busy := a.busy
		a.mu.Unlock()
		if !busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("import operation did not complete")
		}
		time.Sleep(time.Millisecond)
	}
	a.mu.Lock()
	meta := a.activeLocked().Game
	message := a.message
	a.mu.Unlock()
	if meta == nil {
		t.Fatalf("APKS import failed: %s", message)
	}

	if meta.Container != "apks" || len(meta.Parts) != 2 || a.activeLocked().APKPath != source {
		t.Fatalf("lost metadata: %+v", meta)
	}
	status := appRequest(a, "GET", "/api/status", "", a.token, a.host, "", "")
	if !bytes.Contains(status.Body.Bytes(), []byte(`"container":"apks"`)) || !bytes.Contains(status.Body.Bytes(), []byte(`"split":"crownless_content"`)) || !bytes.Contains(status.Body.Bytes(), []byte(meta.SHA256)) {
		t.Fatal("status did not return complete set metadata")
	}
	oldHash := meta.SHA256
	writeAppInput(t, source, signedAppSet(t, signer, 150))
	if err = a.importAPK(source); err != nil {
		t.Fatalf("same-signer set upgrade rejected: %v", err)
	}
	if a.activeLocked().Game.VersionCode != 150 || a.activeLocked().Game.SHA256 == oldHash {
		t.Fatal("whole-container update not recorded")
	}
	accepted, _ := os.ReadFile(filepath.Join(a.home, "settings.json"))
	other := testapk.NewSigner(t)
	for _, tc := range []struct {
		name      string
		data      []byte
		extension string
	}{
		{"downgrade", signedAppSet(t, signer, 149), ".apks"},
		{"signer-change", signedAppSet(t, other, 151), ".apks"},
		{"missing-resource", testapk.APK(t, signer, signedSetPackage, 151, ""), ".apk"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writeAppInput(t, filepath.Join(t.TempDir(), "update"+tc.extension), tc.data)
			if err := a.importAPK(p); err == nil {
				t.Fatal("unsafe update accepted")
			}
			after, _ := os.ReadFile(filepath.Join(a.home, "settings.json"))
			if !bytes.Equal(accepted, after) || a.activeLocked().Game.VersionCode != 150 || a.activeLocked().APKPath != source {
				t.Fatal("rejected update changed stored game")
			}
		})
	}
}

func TestStandaloneAPKCanUpgradeToSignedSetAndSplitCannotImportAlone(t *testing.T) {
	a := integrationApp(t)
	a.verifySigners = apkmeta.VerifySigners
	if err := a.setProfile("crownless"); err != nil {
		t.Fatal(err)
	}
	signer := testapk.NewSigner(t)
	p := writeAppInput(t, filepath.Join(t.TempDir(), "legacy.apk"), testapk.APK(t, signer, signedSetPackage, 148, ""))
	if err := a.importAPK(p); err != nil {
		t.Fatal(err)
	}
	p = writeAppInput(t, filepath.Join(t.TempDir(), "split.apk"), testapk.APK(t, signer, signedSetPackage, 149, apkmeta.ContentSplit))
	if err := a.importAPK(p); err == nil || !strings.Contains(err.Error(), "完整的 APKS") {
		t.Fatalf("standalone split accepted: %v", err)
	}
	p = writeAppInput(t, filepath.Join(t.TempDir(), "base.apk"), testapk.BoundBase(t, signer, signedSetPackage, 149, strings.Repeat("0", 64)))
	if err := a.importAPK(p); err == nil || !strings.Contains(err.Error(), "完整的 APKS") {
		t.Fatalf("resource-bound bare base accepted: %v", err)
	}
	p = writeAppInput(t, filepath.Join(t.TempDir(), "upgrade.apks"), signedAppSet(t, signer, 149))
	if err := a.importAPK(p); err != nil {
		t.Fatal(err)
	}
	if a.activeLocked().Game.Container != "apks" {
		t.Fatal("APK to APKS migration failed")
	}
}

func TestPrivateSetSnapshotPinsExactOriginalBytesAndCleansUp(t *testing.T) {
	signer := testapk.NewSigner(t)
	data := signedAppSet(t, signer, 149)
	source := writeAppInput(t, filepath.Join(t.TempDir(), "game.apks"), data)
	cache := filepath.Join(t.TempDir(), "set-cache")
	path, hash, cleanup, err := snapshotGameSet(source, cache)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	writeAppInput(t, source, signedAppSet(t, signer, 150))
	info, err := apkmeta.ReadSet(path)
	if err != nil || info.VersionCode != 149 || info.SHA256 != hash {
		t.Fatalf("source replacement changed snapshot: %+v %v", info, err)
	}
	actual, _ := os.ReadFile(path)
	if !bytes.Equal(actual, data) {
		t.Fatal("snapshot edited container or APK bytes")
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("temporary set was not removed")
	}
	entries, err := os.ReadDir(cache)
	if err != nil || len(entries) != 0 {
		t.Fatal("snapshot left temporary contents")
	}
}

func TestLaunchRevalidatesBothAPKsAndCleansFailedSnapshot(t *testing.T) {
	a := integrationApp(t)
	if err := a.setProfile("crownless"); err != nil {
		t.Fatal(err)
	}
	signer := testapk.NewSigner(t)
	source := writeAppInput(t, filepath.Join(t.TempDir(), "game.apks"), signedAppSet(t, signer, 149))
	if err := a.importAPK(source); err != nil {
		t.Fatal(err)
	}
	accepted, _ := os.ReadFile(filepath.Join(a.home, "settings.json"))
	// Valid outer ZIP CRC; the resource APK's actual signed bytes are altered.
	base := testapk.APK(t, signer, signedSetPackage, 149, "")
	split := testapk.APK(t, signer, signedSetPackage, 149, apkmeta.ContentSplit)
	split[bytes.Index(split, []byte("This is only a signed test fixture."))] ^= 1
	writeAppInput(t, source, testapk.Set(t, base, split))
	if err := a.startBundledGame(); err == nil || !strings.Contains(err.Error(), "签名校验失败") {
		t.Fatalf("tampered split reached runtime: %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(a.home, "settings.json"))
	if !bytes.Equal(accepted, after) || a.runActive {
		t.Fatal("failed launch changed accepted game or started runtime")
	}
	entries, err := os.ReadDir(filepath.Join(a.home, "set-cache"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("failed startup left a large copy: %v %v", entries, err)
	}
}

// The helper only proves process arguments, input bytes, lifecycle and logs.
// It is not the actual Lunaria engine and cannot prove game compatibility.
func init() {
	if os.Getenv("TTZL_APKS_FLOW_HELPER") != "1" {
		return
	}
	if len(os.Args) != 6 || os.Args[1] != "--data-root" || os.Args[3] != "--profile" || os.Args[4] != "crownless" {
		os.Exit(11)
	}
	info, err := apkmeta.ReadSet(os.Args[5])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(12)
	}
	data, _ := json.Marshal(map[string]any{"path": os.Args[5], "metadata": info, "verifiedCacheHash": os.Getenv("LUNARIA_VERIFIED_PACKAGE_SHA256")})
	if os.WriteFile(filepath.Join(os.Args[2], "flow-result.json"), data, 0600) != nil {
		os.Exit(13)
	}
	fmt.Println("verified signed APKS subprocess fixture; not a game smoke test")
	os.Exit(0)
}

func TestSignedAPKSFullLaunchPassesOneVerifiedContainerToRuntime(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("native ELF process fixture requires Linux amd64")
	}
	t.Run("desktop-stored", func(t *testing.T) { runSignedSetProcess(t, signedAppSet(t, testapk.NewSigner(t), 149)) })
	t.Run("actual-android-export", func(t *testing.T) {
		data, err := os.ReadFile(filepath.Join("internal", "apkmeta", "testdata", "android-export.apks"))
		if err != nil {
			t.Fatal(err)
		}
		runSignedSetProcess(t, data)
	})
}

func runSignedSetProcess(t *testing.T, data []byte) {
	t.Helper()
	a := integrationApp(t)
	if err := a.setProfile("crownless"); err != nil {
		t.Fatal(err)
	}
	source := writeAppInput(t, filepath.Join(t.TempDir(), "game ; literal.apks"), data)
	if err := a.importAPK(source); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(t.TempDir(), "bundle")
	if err := os.MkdirAll(filepath.Join(bundle, "runtime"), 0700); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(executable)
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile(filepath.Join(bundle, "lunaria"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		in.Close()
		t.Fatal(err)
	}
	_, err = io.Copy(out, in)
	in.Close()
	closeErr := out.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("copy helper: %v %v", err, closeErr)
	}
	for _, name := range []string{"libpthread.so", "libdl.so", "libc.so", "libandroid.so", "liblog.so", "libEGL.so", "libOpenSLES.so", "libjvm.so", "libm.so", "libz.so", "libmediandk.so", "libGLESv3.so"} {
		if err := os.Link(filepath.Join(bundle, "lunaria"), filepath.Join(bundle, "runtime", name)); err != nil {
			t.Fatal(err)
		}
	}
	a.configureBundle(bundle)
	t.Setenv("TTZL_APKS_FLOW_HELPER", "1")
	t.Setenv("LUNARIA_VERIFIED_PACKAGE_SHA256", strings.Repeat("f", 64))
	t.Setenv("lunaria_verified_package_sha256", strings.Repeat("e", 64))
	if err := a.startBundledGame(); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	done := a.runDone
	a.mu.Unlock()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("helper did not finish")
	}
	result, err := os.ReadFile(filepath.Join(a.home, "games", "crownless", "flow-result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Path              string        `json:"path"`
		Metadata          *apkmeta.Info `json:"metadata"`
		VerifiedCacheHash string        `json:"verifiedCacheHash"`
	}
	if err = json.Unmarshal(result, &got); err != nil {
		t.Fatal(err)
	}
	wantHash := sha256.Sum256(data)
	if got.Path == source || filepath.Ext(got.Path) != ".apks" || got.Metadata.Container != "apks" || got.Metadata.SHA256 != hex.EncodeToString(wantHash[:]) || got.VerifiedCacheHash != got.Metadata.SHA256 || len(got.Metadata.Parts) != 2 {
		t.Fatalf("runtime got wrong input: %s", result)
	}
	if _, err = os.Stat(got.Path); !os.IsNotExist(err) {
		t.Fatal("finished runtime left snapshot behind")
	}
	a.mu.Lock()
	active, persisted, sessionDir := a.runActive, a.activeLocked().APKPath, a.session.Dir
	a.mu.Unlock()
	if active || persisted != source {
		t.Fatal("runtime changed source path or failed to finish")
	}
	log, err := os.ReadFile(filepath.Join(sessionDir, "logcat.log"))
	if err != nil || !bytes.Contains(log, []byte("verified signed APKS")) {
		t.Fatal("runtime log was not retained")
	}
}

// Used only to regenerate the cross-language fixture via the unchanged real
// Android GameApkArchive.write implementation. Keys are ephemeral test keys.
func TestWriteAndroidArchiveFixtures(t *testing.T) {
	dir := os.Getenv("TTZL_ANDROID_EXPORT_FIXTURES")
	if dir == "" {
		t.Skip("cross-language fixture regeneration was not requested")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	signer := testapk.NewSigner(t)
	writeAppInput(t, filepath.Join(dir, "base.apk"), testapk.APK(t, signer, signedSetPackage, 149, ""))
	writeAppInput(t, filepath.Join(dir, "content.apk"), testapk.APK(t, signer, signedSetPackage, 149, apkmeta.ContentSplit, bytes.Repeat([]byte("synthetic fixture bytes\x00"), 12000)))
}

// The runtime cache regression runner creates actual binary-manifest APKs and
// signs each one with an ephemeral test identity. Verify them through the same
// ReadSet path used before every desktop launch, before exercising Lunaria.
func TestVerifyRuntimeCacheFixtures(t *testing.T) {
	dir := os.Getenv("TTZL_RUNTIME_CACHE_FIXTURE_DIR")
	if dir == "" {
		t.Skip("runtime cache fixtures were not requested")
	}
	var hashes []string
	for _, name := range []string{"first.apks", "second.apks", "changed.apks"} {
		info, err := apkmeta.ReadSet(filepath.Join(dir, name))
		if err != nil || info == nil || info.Container != "apks" || len(info.Parts) != 2 || len(info.Signers) != 1 || info.LaunchActivity == "" {
			t.Fatalf("invalid signed runtime fixture %s: %+v %v", name, info, err)
		}
		hashes = append(hashes, info.SHA256)
	}
	if hashes[0] != hashes[1] || hashes[0] == hashes[2] {
		t.Fatal("fixture containers do not match cache test identities")
	}
}
