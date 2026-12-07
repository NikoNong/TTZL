package bundledruntime

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// The copied test executable becomes a real, platform-native subprocess. This
// exercises actual process arguments and pipes without invoking an APK/game.
func init() {
	mode := os.Getenv("TTZL_BUNDLED_RUNTIME_TEST_HELPER")
	if mode == "" {
		return
	}
	cwd, _ := os.Getwd()
	metadata, _ := json.Marshal(map[string]any{"args": os.Args[1:], "cwd": cwd, "trace": os.Getenv("LUNARIA_DVM_TRACE"), "config": os.Getenv("LUNARIA_CONF"), "cache": os.Getenv("LUNARIA_CACHE_DIR"), "screenshots": os.Getenv("LUNARIA_DUMP_DIR")})
	fmt.Println(string(metadata))
	fmt.Println("stdout-start")
	fmt.Fprintln(os.Stderr, "stderr-start")
	if mode == "hold" {
		if len(os.Args) > 2 {
			os.WriteFile(filepath.Join(os.Args[2], "persistent-data.txt"), []byte("keep me"), 0600)
		}
		fmt.Println("holding")
		for {
			time.Sleep(time.Hour)
		}
	}
	fmt.Println(strings.Repeat("漢", MaxLineBytes))
	fmt.Fprintln(os.Stderr, "stderr-tail")
	fmt.Print("stdout-tail-without-newline")
	if mode == "success" {
		os.Exit(0)
	}
	os.Exit(7)
}

func helperConfig(t *testing.T, mode string) Config {
	t.Helper()
	if runtime.GOARCH != "amd64" || (runtime.GOOS != "linux" && runtime.GOOS != "windows") {
		t.Skip("bundled runtime target is Windows/Linux amd64")
	}
	t.Setenv("TTZL_BUNDLED_RUNTIME_TEST_HELPER", mode)
	base := t.TempDir()
	bundle := filepath.Join(base, "bundle with spaces ; $literal")
	if err := os.MkdirAll(filepath.Join(bundle, "runtime"), 0700); err != nil {
		t.Fatal(err)
	}
	name := "lunaria"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	executable := filepath.Join(bundle, name)
	source, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile(executable, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
	if err != nil {
		in.Close()
		t.Fatal(err)
	}
	_, copyErr := io.Copy(out, in)
	in.Close()
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		t.Fatalf("copy helper: %v %v", copyErr, closeErr)
	}
	if runtime.GOOS == "linux" {
		for _, name := range linuxShims {
			if err := os.Link(executable, filepath.Join(bundle, "runtime", name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	apk := filepath.Join(base, "original game ; $literal.apk")
	if err := os.WriteFile(apk, []byte("original APK fixture bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	return Config{BundleDir: bundle, APKPath: apk, DataDir: filepath.Join(base, "persistent data with spaces"), Profile: "crownless"}
}

func awaitProcess(t *testing.T, p *Process) error {
	t.Helper()
	select {
	case <-p.Done():
		return p.Wait()
	case <-time.After(10 * time.Second):
		p.Terminate()
		t.Fatal("subprocess completion timed out")
		return nil
	}
}

func TestNativeArgumentsMergedOutputAndTailDrain(t *testing.T) {
	config := helperConfig(t, "exit-seven")
	t.Setenv("LUNARIA_DVM_TRACE", "1")
	t.Setenv("LUNARIA_CACHE_DIR", filepath.Join(t.TempDir(), "wrong cache"))
	t.Setenv("LUNARIA_CONF", filepath.Join(t.TempDir(), "wrong config"))
	tailEntered := make(chan struct{})
	releaseTail := make(chan struct{})
	var lines []string
	p, err := Start(config, func(line string) {
		lines = append(lines, line)
		if line == "stderr-tail" {
			close(tailEntered)
			<-releaseTail
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Terminate() })
	if p.PID <= 0 {
		t.Fatal("PID not exposed")
	}
	select {
	case <-tailEntered:
	case <-time.After(10 * time.Second):
		close(releaseTail)
		t.Fatal("tail callback not reached")
	}
	select {
	case <-p.Done():
		close(releaseTail)
		t.Fatal("Done closed while tail callback was still blocked")
	default:
	}
	if _, ready := p.ExitCode(); ready {
		close(releaseTail)
		t.Fatal("exit published before tail drain")
	}
	close(releaseTail)
	err = awaitProcess(t, p)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("nonzero exit was lost: %v", err)
	}
	if code, ready := p.ExitCode(); !ready || code != 7 {
		t.Fatalf("exit code=%d ready=%v", code, ready)
	}
	if p.Err() != err {
		t.Fatal("Err and Wait differ")
	}
	if len(lines) != 6 {
		t.Fatalf("got %d output lines; expected metadata, stdout, stderr, long line and two tail lines", len(lines))
	}
	var metadata struct {
		Args                                   []string
		Cwd, Trace, Config, Cache, Screenshots string
	}
	if err := json.Unmarshal([]byte(lines[0]), &metadata); err != nil {
		t.Fatal(err)
	}
	want := []string{"--data-root", config.DataDir, "--profile", config.Profile, config.APKPath}
	if !reflect.DeepEqual(metadata.Args, want) || metadata.Cwd != config.BundleDir {
		t.Fatalf("argument/cwd changed: %+v", metadata)
	}
	if metadata.Trace != "" || metadata.Config != filepath.Join(config.DataDir, "lunaria.conf") || metadata.Cache != filepath.Join(config.DataDir, "cache", "packages") || metadata.Screenshots != filepath.Join(config.DataDir, "screenshots") {
		t.Fatalf("unsafe inherited runtime settings: %+v", metadata)
	}
	if lines[1] != "stdout-start" || lines[2] != "stderr-start" || !strings.Contains(lines[3], "line truncated") || lines[4] != "stderr-tail" || lines[5] != "stdout-tail-without-newline" {
		t.Fatalf("stdout/stderr tail missing: %q %q %q %q", lines[1], lines[2], lines[4], lines[5])
	}
	for _, line := range lines {
		if len(line) > MaxLineBytes || !utf8.ValidString(line) {
			t.Fatal("log line was not bounded valid UTF-8")
		}
	}
	data, err := os.ReadFile(config.APKPath)
	if err != nil || string(data) != "original APK fixture bytes" {
		t.Fatalf("APK was modified: %q %v", data, err)
	}
}

func TestExplicitTerminatePreservesData(t *testing.T) {
	config := helperConfig(t, "hold")
	holding := make(chan struct{})
	p, err := Start(config, func(line string) {
		if line == "holding" {
			close(holding)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Terminate() })
	select {
	case <-holding:
	case <-time.After(10 * time.Second):
		t.Fatal("helper did not reach running state")
	}
	select {
	case <-p.Done():
		t.Fatal("runtime terminated without an explicit request")
	default:
	}
	if err := p.Terminate(); err != nil {
		t.Fatal(err)
	}
	if err := awaitProcess(t, p); err == nil {
		t.Fatal("forced termination was reported as success")
	}
	data, err := os.ReadFile(filepath.Join(config.DataDir, "persistent-data.txt"))
	if err != nil || string(data) != "keep me" {
		t.Fatalf("data not retained: %q %v", data, err)
	}
	if err := p.Terminate(); err != nil {
		t.Fatalf("termination after completion: %v", err)
	}
}

func TestNilCallbackAndCallbackFailureStillDrain(t *testing.T) {
	config := helperConfig(t, "success")
	p, err := Start(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := awaitProcess(t, p); err != nil {
		t.Fatal(err)
	}
	if code, ready := p.ExitCode(); !ready || code != 0 {
		t.Fatalf("successful exit: %d %v", code, ready)
	}
	p, err = Start(config, func(string) { panic("logger failure") })
	if err != nil {
		t.Fatal(err)
	}
	if err := awaitProcess(t, p); err == nil || !strings.Contains(err.Error(), "callback panicked") {
		t.Fatalf("capture failure not surfaced: %v", err)
	}
	if code, ready := p.ExitCode(); !ready || code != 0 {
		t.Fatalf("logging failure killed runtime: %d %v", code, ready)
	}
}

func TestInspectAndInvalidConfig(t *testing.T) {
	config := helperConfig(t, "success")
	info, err := Inspect(config.BundleDir)
	if err != nil || !info.Ready {
		t.Fatalf("valid fixture rejected: %+v %v", info, err)
	}
	bad := config
	bad.Profile = "../other"
	if _, err := Start(bad, nil); err == nil {
		t.Fatal("unsafe profile accepted")
	}
	bad = config
	bad.APKPath = filepath.Join(t.TempDir(), "missing.apk")
	if _, err := Start(bad, nil); err == nil {
		t.Fatal("missing APK accepted")
	}
	if runtime.GOOS == "linux" {
		if err := os.Remove(filepath.Join(config.BundleDir, "runtime", "libjvm.so")); err != nil {
			t.Fatal(err)
		}
		info, err = Inspect(config.BundleDir)
		if err == nil || info.Ready || !reflect.DeepEqual(info.Missing, []string{"runtime/libjvm.so"}) {
			t.Fatalf("missing runtime shim not reported: %+v %v", info, err)
		}
	}
	if err := os.WriteFile(info.Executable, []byte("wrong platform executable"), 0700); err != nil {
		t.Fatal(err)
	}
	if info, err := Inspect(config.BundleDir); err == nil || info.Ready {
		t.Fatal("invalid executable accepted")
	}
}

func TestEnvironmentUsesDocumentedSettingsAndRemovesTracing(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	got := runtimeEnvironment([]string{"PATH=keep", "DISPLAY=:99", "LUNARIA_DVM_TRACE=1", "LUNARIA_DVM_OUTTRACE=1", "LUNARIA_TRACE_LOOPER=1", "LUNARIA_MAX_FRAMES=8", "LUNARIA_TOUCH_TEST=5,5", "LUNARIA_CONF=elsewhere", "LUNARIA_UNKNOWN_OPTION=preserve"}, dataDir)
	joined := strings.Join(got, "\n")
	for _, key := range []string{"LUNARIA_DVM_TRACE=", "LUNARIA_DVM_OUTTRACE=", "LUNARIA_TRACE_LOOPER=", "LUNARIA_MAX_FRAMES=", "LUNARIA_TOUCH_TEST=", "elsewhere"} {
		if strings.Contains(joined, key) {
			t.Fatalf("inherited debug/redirect setting: %s", key)
		}
	}
	for _, entry := range []string{"PATH=keep", "DISPLAY=:99", "LUNARIA_UNKNOWN_OPTION=preserve", "LUNARIA_CONF=" + filepath.Join(dataDir, "lunaria.conf")} {
		if !strings.Contains(joined, entry) {
			t.Fatalf("environment setting lost: %s", entry)
		}
	}
}

func TestSaveCompatibilityIsLimitedToVerifiedAPK(t *testing.T) {
	const known = "67beb3fc0783d908da71051b16fa2df8821e60ba28c3e9079add8cd9f9e7c947"
	for _, tc := range []struct{ hash, expected string }{{known, "1"}, {"", "0"}, {strings.Repeat("a", 64), "0"}} {
		// A previous run's environment must not activate a correction for an
		// unknown update, even on case-insensitive Windows environment keys.
		env := runtimeEnvironment([]string{"PATH=keep", "LUNARIA_TTZL_SAVE_V296_COMPAT=1", "lunaria_ttzl_save_v296_compat=1"}, t.TempDir())
		env = compatibilityEnvironment(env, tc.hash)
		count := 0
		for _, entry := range env {
			key, value, _ := strings.Cut(entry, "=")
			if strings.EqualFold(key, "LUNARIA_TTZL_SAVE_V296_COMPAT") {
				count++
				if value != tc.expected {
					t.Fatalf("hash %q enabled %q, want %q", tc.hash, value, tc.expected)
				}
			}
		}
		if count != 1 {
			t.Fatalf("found %d compatibility flags", count)
		}
	}
}

func TestContainerCacheHashMustComeFromVerifiedAPKS(t *testing.T) {
	const valid = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, tc := range []struct{ name, path, hash, want string }{
		{"verified", "private/game.apks", valid, valid},
		{"uppercase", "private/game.APKS", strings.ToUpper(valid), valid},
		{"single-apk", "game.apk", valid, ""},
		{"unknown-container", "game.xapk", valid, ""},
		{"missing", "game.apks", "", ""},
		{"bad-hex", "game.apks", strings.Repeat("z", 64), ""},
		{"short", "game.apks", valid[:62], ""},
		{"long", "game.apks", valid + "00", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := []string{"PATH=keep", "LUNARIA_VERIFIED_PACKAGE_SHA256=stale", "lunaria_verified_package_sha256=attacker", "Lunaria_Verified_Package_SHA256=other"}
			got := packageCacheEnvironment(env, tc.path, tc.hash)
			count := 0
			for _, entry := range got {
				key, value, _ := strings.Cut(entry, "=")
				if strings.EqualFold(key, "LUNARIA_VERIFIED_PACKAGE_SHA256") {
					count++
					if tc.want == "" || key != "LUNARIA_VERIFIED_PACKAGE_SHA256" || value != tc.want {
						t.Fatalf("unexpected cache assertion: %q", entry)
					}
				}
			}
			if (tc.want == "" && count != 0) || (tc.want != "" && count != 1) || got[0] != "PATH=keep" {
				t.Fatalf("cache environment: %q", got)
			}
			for _, entry := range runtimeEnvironment(env, t.TempDir()) {
				key, _, _ := strings.Cut(entry, "=")
				if strings.EqualFold(key, "LUNARIA_VERIFIED_PACKAGE_SHA256") {
					t.Fatal("runtime environment retained unverified hash")
				}
			}
		})
	}
}

func TestLongLineDrainsThroughFinalUnterminatedLine(t *testing.T) {
	input := append(bytes.Repeat([]byte("x"), MaxLineBytes*10), []byte("\r\n\nlast line")...)
	var lines []string
	if err := drainLines(bytes.NewReader(input), func(line string) { lines = append(lines, line) }); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 3 || len(lines[0]) > MaxLineBytes || !strings.Contains(lines[0], "truncated") || lines[1] != "" || lines[2] != "last line" {
		t.Fatal("long-line handling lost the following output")
	}
}
