package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"ttzlpc/internal/apkmeta"
	"ttzlpc/internal/diagnostics"
	"ttzlpc/internal/runtimeadapter"
)

func integrationApp(t *testing.T) *app {
	t.Helper()
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	a, err := newApp(ctx, filepath.Join(root, "data"), filepath.Join(root, "games"), "integration-session-token", "127.0.0.1:37591")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	// These tiny unsigned fixtures isolate update-policy behavior. Production
	// always uses VerifySigners; its cryptographic tests use real signatures.
	a.verifySigners = func(path string) ([]string, error) {
		meta, err := apkmeta.Read(path)
		if err != nil {
			return nil, err
		}
		return meta.Signers, nil
	}
	t.Cleanup(func() { cancel(); a.close() })
	return a
}

func appRequest(a *app, method, path, body, token, host, origin, contentType string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://"+a.host+path, strings.NewReader(body))
	r.Host = host
	r.Header.Set("X-TTZL-Token", token)
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	return w
}

func TestHTTPGuardsAndRequestValidation(t *testing.T) {
	a := integrationApp(t)
	cases := []struct {
		name, method, path, body, token, host, origin, contentType string
		status                                                     int
	}{
		{"status", "GET", "/api/status", "", a.token, a.host, "", "", 200},
		{"same-origin", "GET", "/api/status", "", a.token, a.host, "http://" + a.host, "", 200},
		{"missing-token", "GET", "/api/status", "", "", a.host, "", "", 403},
		{"wrong-token", "GET", "/api/status", "", "wrong", a.host, "", "", 403},
		{"missing-host", "GET", "/api/status", "", a.token, "", "", "", 403},
		{"foreign-host", "GET", "/api/status", "", a.token, "attacker.invalid", "", "", 403},
		{"foreign-origin", "GET", "/api/status", "", a.token, a.host, "https://attacker.invalid", "", 403},
		{"null-origin", "GET", "/api/status", "", a.token, a.host, "null", "", 403},
		{"foreign-static-host", "GET", "/", "", "", "attacker.invalid", "", "", 403},
		{"foreign-static-origin", "GET", "/", "", "", a.host, "https://attacker.invalid", "", 403},
		{"method-put", "PUT", "/api/profile", `{"id":"crownless"}`, a.token, a.host, "", "application/json", 405},
		{"method-delete", "DELETE", "/api/profile", `{"id":"crownless"}`, a.token, a.host, "", "application/json", 405},
		{"method-head-api", "HEAD", "/api/status", "", a.token, a.host, "", "", 405},
		{"method-get-mutation", "GET", "/api/profile", "", a.token, a.host, "", "", 404},
		{"method-post-static", "POST", "/", "{}", a.token, a.host, "", "application/json", 405},
		{"not-json", "POST", "/api/profile", `{"id":"crownless"}`, a.token, a.host, "", "text/plain", 415},
		{"json-prefix-is-not-json", "POST", "/api/profile", `{"id":"crownless"}`, a.token, a.host, "", "application/json-invalid", 415},
		{"invalid-json", "POST", "/api/profile", `{`, a.token, a.host, "", "application/json", 400},
		{"unknown-json-field", "POST", "/api/profile", `{"id":"crownless","unknown":1}`, a.token, a.host, "", "application/json", 400},
		{"multiple-json-values", "POST", "/api/profile", `{"id":"crownless"}{}`, a.token, a.host, "", "application/json", 400},
		{"json-null", "POST", "/api/profile", `null`, a.token, a.host, "", "application/json", 400},
		{"json-array", "POST", "/api/profile", `[]`, a.token, a.host, "", "application/json", 400},
		{"oversized-json", "POST", "/api/import", `{"path":"` + strings.Repeat("x", 70<<10) + `"}`, a.token, a.host, "", "application/json", 400},
		{"unknown-endpoint", "POST", "/api/does-not-exist", `{}`, a.token, a.host, "", "application/json", 404},
		{"unknown-asset", "GET", "/settings.json", "", "", a.host, "", "", 404},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := appRequest(a, tc.method, tc.path, tc.body, tc.token, tc.host, tc.origin, tc.contentType)
			if w.Code != tc.status {
				t.Errorf("status = %d, want %d; body %s", w.Code, tc.status, w.Body.String())
			}
			if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "no-store" {
				t.Error("missing response protections")
			}
			if a.settings.ActiveProfile != "ttzl" {
				t.Error("rejected request changed active profile")
				a.settings.ActiveProfile = "ttzl"
			}
		})
	}
	w := appRequest(a, "POST", "/api/profile", `{"id":"crownless"}`, a.token, a.host, "http://"+a.host, "application/json; charset=utf-8")
	if w.Code != 200 || a.settings.ActiveProfile != "crownless" {
		t.Fatalf("valid authenticated request failed: %d %s", w.Code, w.Body.String())
	}
}

func TestHTTPStaticPageAndStatusDoNotExposeDataFiles(t *testing.T) {
	a := integrationApp(t)
	w := appRequest(a, "GET", "/", "", "", a.host, "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "window.TTZL_TOKEN=\""+a.token+"\"") || strings.Contains(w.Body.String(), "<!-- TTZL_TOKEN -->") {
		t.Fatalf("index token injection failed: %d", w.Code)
	}
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatal("index can be embedded by a foreign frame")
	}
	head := appRequest(a, "HEAD", "/", "", "", a.host, "", "")
	if head.Code != 200 || head.Body.Len() != 0 {
		t.Fatal("HEAD returned an unexpected body")
	}
	status := appRequest(a, "GET", "/api/status", "", a.token, a.host, "", "")
	var payload map[string]any
	if err := json.Unmarshal(status.Body.Bytes(), &payload); err != nil || payload["activeProfile"] != "ttzl" || strings.Contains(status.Body.String(), a.token) {
		t.Fatalf("invalid status or token disclosure: %s, %v", status.Body.String(), err)
	}
	for _, path := range []string{"/../settings.json", "/exports/private.zip", "/sessions/session.json", "/connection.json"} {
		if got := appRequest(a, "GET", path, "", "", a.host, "", ""); got.Code != 404 {
			t.Errorf("non-asset %s was served: %d", path, got.Code)
		}
	}
}

func TestHTTPExportContainsActualRedactedDiagnostics(t *testing.T) {
	a := integrationApp(t)
	s := a.session
	if err := s.Record("integration-marker", map[string]string{"reason": "simulated startup failure", "token": "do-not-export-this-secret"}); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendLog("12-03 16:00:00.000 123 123 E AndroidRuntime: simulated diagnostic marker"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"original.apk", "save.dat", "connection.json"} {
		if err := os.WriteFile(filepath.Join(s.Dir, name), []byte("private-game-data"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	w := appRequest(a, "POST", "/api/export", `{}`, a.token, a.host, "http://"+a.host, "application/json")
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/zip" || !strings.Contains(w.Header().Get("Content-Disposition"), ".zip") {
		t.Fatalf("export did not return ZIP: %d %v %s", w.Code, w.Header(), w.Body.String())
	}
	files := appZIPContents(t, w.Body.Bytes())
	for _, name := range []string{s.ID + "/session.json", s.ID + "/events.jsonl", s.ID + "/logcat.log", "export-report.json"} {
		if len(files[name]) == 0 {
			t.Errorf("diagnostic ZIP missing %s", name)
		}
	}
	if !bytes.Contains(files[s.ID+"/events.jsonl"], []byte("integration-marker")) || !bytes.Contains(files[s.ID+"/logcat.log"], []byte("simulated diagnostic marker")) {
		t.Error("ZIP did not preserve actual recorded diagnostics")
	}
	for name, data := range files {
		if strings.HasSuffix(name, ".apk") || strings.HasSuffix(name, "save.dat") || strings.HasSuffix(name, "connection.json") || bytes.Contains(data, []byte("do-not-export-this-secret")) || bytes.Contains(data, []byte("private-game-data")) {
			t.Errorf("ZIP leaked private data in %s", name)
		}
	}
	var report diagnostics.ExportReport
	if err := json.Unmarshal(files["export-report.json"], &report); err != nil || report.Incomplete || report.FilesExcluded < 3 {
		t.Fatalf("unexpected export report: %+v, %v", report, err)
	}
}

func appZIPContents(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	result := map[string][]byte{}
	for _, file := range zr.File {
		r, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		value, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		result[file.Name] = value
	}
	return result
}

// integrationAPK is deliberately not a playable or cryptographically signed
// game. Its tiny PKCS#7 container exercises identity-only import logic; Android
// would reject the fake signature. The fixture never leaves t.TempDir().
func integrationAPK(t *testing.T, pkg string, code uint64, signer byte) string {
	t.Helper()
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{signer}, ed25519.SeedSize))
	template := &x509.Certificate{SerialNumber: big.NewInt(int64(signer)), Subject: pkix.Name{CommonName: "Synthetic integration fixture only"}, NotBefore: time.Unix(0, 0), NotAfter: time.Unix(2000000000, 0), KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	marshal := func(value any) []byte {
		b, err := asn1.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	container := func(class, tag int, parts ...[]byte) []byte {
		return marshal(asn1.RawValue{Class: class, Tag: tag, IsCompound: true, Bytes: bytes.Join(parts, nil)})
	}
	version := marshal(1)
	algorithm := marshal(pkix.AlgorithmIdentifier{Algorithm: asn1.ObjectIdentifier{1, 3, 101, 112}})
	identifier := container(0, asn1.TagSequence, cert.RawIssuer, marshal(cert.SerialNumber))
	signerInfo := container(0, asn1.TagSequence, version, identifier, algorithm, algorithm, marshal([]byte("FAKE SIGNATURE; NOT A GAME")))
	contentInfo := container(0, asn1.TagSequence, marshal(asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 1}))
	signedData := container(0, asn1.TagSequence, version, container(0, asn1.TagSet, algorithm), contentInfo, container(2, 0, der), container(0, asn1.TagSet, signerInfo))
	pkcs7 := container(0, asn1.TagSequence, marshal(asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 2}), container(2, 0, signedData))
	manifest := fmt.Sprintf(`<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="%s" android:versionName="fixture-%d" android:versionCode="%d"><uses-sdk android:minSdkVersion="24" android:targetSdkVersion="34"/><application><activity android:name=".Launcher"><intent-filter><action android:name="android.intent.action.MAIN"/><category android:name="android.intent.category.LAUNCHER"/></intent-filter></activity></application></manifest>`, pkg, code, code)
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for _, item := range []struct{ name, data string }{{"AndroidManifest.xml", manifest}, {"META-INF/FIXTURE.RSA", string(pkcs7)}, {"lib/arm64-v8a/libfixture.so", "NOT A NATIVE LIBRARY; TEST ONLY"}} {
		w, err := zw.Create(item.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, item.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "synthetic-fixture.apk")
	if err := os.WriteFile(path, b.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestImportUpdatePolicyPreservesCurrentSelectionOnRejection(t *testing.T) {
	a := integrationApp(t)
	current := integrationAPK(t, "com.easytech.fixture", 10, 1)
	if err := a.importAPK(current); err != nil {
		t.Fatal(err)
	}
	initial := *a.activeLocked().Game
	if err := a.importAPK(current); err != nil || a.activeLocked().Game.SHA256 != initial.SHA256 {
		t.Fatalf("reimporting current version failed: %v", err)
	}
	for _, tc := range []struct {
		name, pkg string
		code      uint64
		message   string
	}{
		{"downgrade", "com.easytech.fixture", 9, "较低版本"},
		{"changed-package", "com.easytech.other", 11, "包名"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := a.importAPK(integrationAPK(t, tc.pkg, tc.code, 1))
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("unexpected rejection: %v", err)
			}
			if a.activeLocked().APKPath != current || a.activeLocked().Game.SHA256 != initial.SHA256 {
				t.Fatal("rejected import replaced current game selection")
			}
		})
	}
	if err := a.importAPK(integrationAPK(t, "com.easytech.fixture", 11, 2)); err == nil || !strings.Contains(err.Error(), "签名") {
		t.Fatalf("signer change was not rejected: %v", err)
	}
	if a.activeLocked().Game.SHA256 != initial.SHA256 {
		t.Fatal("rejected signer change replaced current game")
	}
	updated := integrationAPK(t, "com.easytech.fixture", 11, 1)
	if err := a.importAPK(updated); err != nil {
		t.Fatal(err)
	}
	p := a.activeLocked()
	if p.Game.VersionCode != 11 || !sameSigners(initial.Signers, p.Game.Signers) {
		t.Fatalf("same-signer update failed: %+v", p)
	}
	data, err := os.ReadFile(filepath.Join(a.home, "settings.json"))
	var saved settings
	if err != nil || json.Unmarshal(data, &saved) != nil || saved.Profiles[0].Game.VersionCode != 11 {
		t.Fatal("successful import was not persisted")
	}
}

func TestImportRequiresCryptographicVerification(t *testing.T) {
	a := integrationApp(t)
	current := integrationAPK(t, "com.easytech.fixture", 10, 1)
	if err := a.importAPK(current); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(a.home, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	a.verifySigners = apkmeta.VerifySigners
	if err := a.importAPK(integrationAPK(t, "com.easytech.fixture", 11, 1)); err == nil {
		t.Fatal("unsigned fixture passed the production verifier")
	}
	after, _ := os.ReadFile(filepath.Join(a.home, "settings.json"))
	if !bytes.Equal(before, after) || a.activeLocked().APKPath != current {
		t.Fatal("failed verification changed stored game")
	}
}

func TestImportRejectsFileReplacedDuringVerification(t *testing.T) {
	a := integrationApp(t)
	current := integrationAPK(t, "com.easytech.fixture", 10, 1)
	if err := a.importAPK(current); err != nil {
		t.Fatal(err)
	}
	updating := integrationAPK(t, "com.easytech.fixture", 11, 1)
	verify := a.verifySigners
	a.verifySigners = func(path string) ([]string, error) {
		ids, err := verify(path)
		if err != nil {
			return nil, err
		}
		// A player's file-copy operation replaces the path during the check.
		bytes, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if err = os.Rename(path, path+".old"); err != nil {
			return nil, err
		}
		if err = os.WriteFile(path, bytes, 0600); err != nil {
			return nil, err
		}
		return ids, nil
	}
	if err := a.importAPK(updating); err == nil || !strings.Contains(err.Error(), "发生了变化") {
		t.Fatalf("replacement was not rejected: %v", err)
	}
	if a.activeLocked().APKPath != current || a.activeLocked().Game.VersionCode != 10 {
		t.Fatal("interrupted update changed current selection")
	}
}

func TestBundledProductRoutesAndQuitGuard(t *testing.T) {
	a := integrationApp(t)
	for _, path := range []string{"/api/setup-runtime", "/api/refresh-runtime", "/api/save-runtime", "/api/stop-monitor"} {
		w := appRequest(a, "POST", path, `{}`, a.token, a.host, "", "application/json")
		if w.Code != 404 {
			t.Fatalf("retired endpoint %s still exposed: %d", path, w.Code)
		}
	}
	a.runActive = true
	w := appRequest(a, "POST", "/api/quit", `{}`, a.token, a.host, "", "application/json")
	if w.Code != 409 || a.closing {
		t.Fatal("launcher quit accepted while game was running")
	}
	a.runActive = false
}

func TestProfilesShareOnlyInstancesWithDifferentPackageNames(t *testing.T) {
	for _, samePackage := range []bool{false, true} {
		t.Run(fmt.Sprintf("same-package=%v", samePackage), func(t *testing.T) {
			a := integrationApp(t)
			cfg := runtimeadapter.Config{Kind: "adb", ADBPath: filepath.Join(t.TempDir(), "adb"), Serial: "selected-device"}
			if err := a.importAPK(integrationAPK(t, "com.easytech.original", 10, 1)); err != nil {
				t.Fatal(err)
			}
			if err := a.saveRuntime(cfg); err != nil {
				t.Fatal(err)
			}
			if err := a.setProfile("crownless"); err != nil {
				t.Fatal(err)
			}
			pkg := "com.easytech.crownless"
			if samePackage {
				pkg = "com.easytech.original"
			}
			if err := a.importAPK(integrationAPK(t, pkg, 20, 2)); err != nil {
				t.Fatal(err)
			}
			err := a.saveRuntime(cfg)
			if samePackage {
				if err == nil || !strings.Contains(err.Error(), "相同包名") || a.activeLocked().Runtime.Kind != "" {
					t.Fatalf("same-package instance collision was not blocked: %v", err)
				}
				cfg.Serial = "separate-device"
				if err := a.saveRuntime(cfg); err != nil {
					t.Fatalf("separate instance should be allowed: %v", err)
				}
			} else if err != nil {
				t.Fatalf("different packages should share an instance: %v", err)
			}
			if err := a.setProfile("ttzl"); err != nil || a.activeLocked().Game.Package != "com.easytech.original" || a.activeLocked().Runtime.Serial != "selected-device" {
				t.Fatalf("Crownless settings overwrote original profile: %v", err)
			}
		})
	}
}

func TestDuplicateProfileSettingsAreRejected(t *testing.T) {
	root := t.TempDir()
	invalid := settings{ActiveProfile: "crownless", Profiles: []profile{{ID: "ttzl"}, {ID: "ttzl"}}}
	if err := writeJSON(filepath.Join(root, "settings.json"), invalid); err != nil {
		t.Fatal(err)
	}
	a, err := newApp(context.Background(), root, filepath.Join(root, "games"), "fixture-token", "127.0.0.1:10000")
	if a != nil {
		a.close()
	}
	if err == nil {
		t.Fatal("duplicate profile IDs must fail before activeLocked can panic")
	}
}

func TestStartupWithoutRuntimeRetainsFailureSession(t *testing.T) {
	a := integrationApp(t)
	if err := a.importAPK(integrationAPK(t, "com.easytech.fixture", 10, 1)); err != nil {
		t.Fatal(err)
	}
	oldID := a.session.ID
	err := a.startGame()
	if err == nil || !strings.Contains(err.Error(), "尚未选择运行环境") {
		t.Fatalf("unexpected startup result: %v", err)
	}
	if a.session.ID == oldID || a.runActive || a.runCancel != nil {
		t.Fatal("failed startup did not finish its independent run")
	}
	assertFailedSession(t, a.session.Dir, "尚未选择运行环境")
	if _, err := os.Stat(filepath.Join(a.home, "sessions", oldID, "session.json")); err != nil {
		t.Fatal("prior launcher session was removed")
	}
}

func assertFailedSession(t *testing.T, dir, reason string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "session.json"))
	var meta struct {
		Result     string          `json:"result"`
		FinishedAt string          `json:"finished_at"`
		Details    json.RawMessage `json:"details"`
	}
	if err != nil || json.Unmarshal(data, &meta) != nil || meta.Result != "startup-failed" || meta.FinishedAt == "" || !bytes.Contains(meta.Details, []byte(reason)) {
		t.Fatalf("failure session was not retained correctly: %s, %v", data, err)
	}
}

func shellQuoteFixture(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func TestSimulatedADBInstallFailureNeverLaunchesOrClearsData(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake-ADB script; this is command simulation, not Windows game validation")
	}
	a := integrationApp(t)
	path := integrationAPK(t, "com.easytech.fixture", 10, 1)
	if err := a.importAPK(path); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	commands := filepath.Join(dir, "commands.log")
	adb := filepath.Join(dir, "fake-adb")
	script := `#!/bin/sh
printf '%s\n' "$*" >> ` + shellQuoteFixture(commands) + `
if [ "$1" != '-s' ] || [ "$2" != 'simulated-device' ]; then exit 98; fi
shift 2
case "$*" in
  'get-state') printf 'device\n' ;;
  'shell getprop sys.boot_completed') printf '1\n' ;;
  'shell getprop ro.build.version.sdk') printf '34\n' ;;
  'shell getprop ro.build.version.release') printf '14\n' ;;
  'shell getprop ro.product.cpu.abilist') printf 'arm64-v8a,x86_64\n' ;;
  'shell getprop ro.product.cpu.abi') printf 'arm64-v8a\n' ;;
  'shell getprop ro.dalvik.vm.native.bridge') printf 'libndk_translation.so\n' ;;
  'shell getprop ro.opengles.version') printf '196610\n' ;;
  'shell dumpsys package com.easytech.fixture') printf 'versionCode=9 minSdk=24 targetSdk=34\n' ;;
  'shell df -k /data') printf 'Filesystem 1K-blocks Used Available Use%% Mounted on\n/dev/data 100000000 1000 99999000 1%% /data\n' ;;
  logcat*) printf '12-03 16:00:00.000 123 123 E AndroidRuntime: Process: com.easytech.fixture, PID: 123; SIMULATED LOGCAT FIXTURE\n' ;;
  'install -r '* )
    count=0
    while [ "$count" -lt 200 ]; do
      for file in ` + shellQuoteFixture(filepath.Join(a.home, "sessions")) + `/run-*/logcat.log; do
        if [ -s "$file" ]; then
          printf 'Failure [INSTALL_FAILED_UPDATE_INCOMPATIBLE: simulated certificate mismatch]\n'
          exit 0
        fi
      done
      count=$((count + 1))
      sleep 0.01
    done
    printf 'fake adb timed out waiting for captured logcat\n' >&2
    exit 91 ;;
  *) printf 'unexpected fake adb command\n' >&2; exit 92 ;;
esac
`
	if err := os.WriteFile(adb, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := runtimeadapter.Config{Kind: "adb", ADBPath: adb, Serial: "simulated-device"}
	if err := a.saveRuntime(cfg); err != nil {
		t.Fatal(err)
	}
	previous := installedRecord{Package: "com.easytech.fixture", VersionCode: 9, SHA256: "previous-installed-hash", Signers: []string{"previous-identity"}, UpdatedAt: "earlier"}
	a.activeLocked().Installed[runtimeKey(cfg)] = previous
	err := a.startGame()
	if err == nil || !strings.Contains(err.Error(), "INSTALL_FAILED_UPDATE_INCOMPATIBLE") {
		t.Fatalf("expected simulated installation failure, got %v", err)
	}
	if a.runActive || a.runCancel != nil || a.activeLocked().Installed[runtimeKey(cfg)].SHA256 != previous.SHA256 {
		t.Fatal("failed installation changed installed record or left run active")
	}
	trace, err := os.ReadFile(commands)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(trace, []byte("-s simulated-device install -r "+path)) {
		t.Fatalf("replacement installation did not run: %s", trace)
	}
	for _, forbidden := range []string{" am start", "uninstall", "pm clear", " -d ", " -d\n", "force-stop"} {
		if strings.Contains(string(trace), forbidden) {
			t.Errorf("unsafe or premature command %q in simulated trace: %s", forbidden, trace)
		}
	}
	assertFailedSession(t, a.session.Dir, "INSTALL_FAILED_UPDATE_INCOMPATIBLE")
	data, err := os.ReadFile(filepath.Join(a.session.Dir, "events.jsonl"))
	if err != nil || !bytes.Contains(data, []byte("runtime-command")) || !bytes.Contains(data, []byte("INSTALL_FAILED_UPDATE_INCOMPATIBLE")) {
		t.Fatalf("failed install command diagnostics were not retained: %s, %v", data, err)
	}
	logcat, err := os.ReadFile(filepath.Join(a.session.Dir, "logcat.log"))
	if err != nil || !bytes.Contains(logcat, []byte("SIMULATED LOGCAT FIXTURE")) {
		t.Fatalf("pre-failure live logcat was lost: %s, %v", logcat, err)
	}
	failedSessionID := a.session.ID
	archive, warning, err := a.prepareExport()
	if err != nil || warning != "" {
		t.Fatalf("failed run export: %s %v", warning, err)
	}
	archiveBytes, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	files := appZIPContents(t, archiveBytes)
	if !bytes.Contains(files[failedSessionID+"/session.json"], []byte("startup-failed")) || !bytes.Contains(files[failedSessionID+"/logcat.log"], []byte("SIMULATED LOGCAT FIXTURE")) {
		t.Fatal("export omitted failed run metadata or captured logcat")
	}
}

func TestRuntimeAndProbeHelpers(t *testing.T) {
	if sameSigners(nil, nil) || !sameSigners([]string{"b", "a"}, []string{"a", "b"}) || sameSigners([]string{"a"}, []string{"b"}) {
		t.Fatal("signer identity comparison is incorrect")
	}
	for _, tc := range []struct {
		required  []string
		supported string
		want      bool
	}{{nil, "", true}, {[]string{"arm64-v8a"}, "x86_64, arm64-v8a", true}, {[]string{"armeabi-v7a", "arm64-v8a"}, "arm64-v8a", true}, {[]string{"arm64-v8a"}, "x86_64", false}, {[]string{"arm64-v8a"}, "arm64-v8a-extra", false}} {
		if got := hasCompatibleABI(tc.required, tc.supported); got != tc.want {
			t.Errorf("ABI match %v/%s = %v", tc.required, tc.supported, got)
		}
	}
	for _, tc := range []struct {
		output string
		bytes  int64
		ok     bool
	}{{"Filesystem 1K-blocks Used Available Use% Mounted on\n/dev/data 10000 1000 9000 10% /data", 9000 * 1024, true}, {"", 0, false}, {"permission denied", 0, false}, {"/data 1 2 -1 3% /data", 0, false}, {"/data 1 2 99999999999999999 3% /data", 0, false}} {
		if value, ok := freeDataBytes(tc.output); value != tc.bytes || ok != tc.ok {
			t.Errorf("free space = %d,%v; want %d,%v", value, ok, tc.bytes, tc.ok)
		}
	}
	if n, ok := installedVersion("versionCode=8589934781 minSdk=24"); !ok || n != 8589934781 {
		t.Fatal("long version code was truncated")
	}
	if _, ok := installedVersion("Unable to find package"); ok {
		t.Fatal("missing package was treated as installed")
	}
	cfg := runtimeadapter.Config{Kind: "adb", ADBPath: filepath.Join("Tool Dir", "adb.exe"), Serial: "device-one"}
	other := cfg
	other.Serial = "device-two"
	if runtimeKey(cfg) == runtimeKey(other) || sameInstance(cfg, other) || !sameInstance(cfg, cfg) {
		t.Fatal("distinct explicit ADB selections were conflated")
	}
	controlDir := filepath.Join(t.TempDir(), "LDPlayer")
	ld := runtimeadapter.Config{Kind: "ldplayer", ControlPath: filepath.Join(controlDir, "ldconsole.exe"), Index: 3}
	alias := ld
	alias.ControlPath = filepath.Join(controlDir, "dnconsole.exe")
	if runtimeKey(ld) != runtimeKey(alias) || !sameInstance(ld, alias) {
		t.Error("control executable aliases in one installation bypass same-instance isolation")
	}
	alias.Index = 4
	if sameInstance(ld, alias) {
		t.Error("distinct emulator instance indices were conflated")
	}
	buf := &cappedBuffer{max: 3}
	if n, err := buf.Write([]byte("abcdef")); err != nil || n != 6 || buf.String() != "abc" || !buf.cut {
		t.Fatal("bounded command output did not report truncation")
	}
	if pidAbsent("", nil) || pidAbsent("", context.DeadlineExceeded) || pidAbsent("", errors.New("exit status 1")) {
		t.Fatal("empty output with a non-process error was treated as absent PID")
	}
	if runtime.GOOS != "windows" {
		exitOne := exec.Command("sh", "-c", "exit 1").Run()
		exitTwo := exec.Command("sh", "-c", "exit 2").Run()
		if !pidAbsent(" \n", fmt.Errorf("wrapped: %w", exitOne)) || pidAbsent("error: device offline", exitOne) || pidAbsent("", exitTwo) {
			t.Fatal("pidof absence and real ADB failures were misclassified")
		}
	}
}
