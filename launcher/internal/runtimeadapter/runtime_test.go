package runtimeadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// This process is a synthetic CLI fixture, not an actual emulator. Running the
// Go test executable as the fake binary exercises argv, cancellation and stderr.
func TestMain(m *testing.M) {
	if os.Getenv("TTZL_ADAPTER_FAKE") == "1" {
		fakeCommand()
		return
	}
	os.Exit(m.Run())
}

func fakeCommand() {
	args := os.Args[1:]
	if path := os.Getenv("TTZL_FAKE_LOG"); path != "" {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(12)
		}
		_ = json.NewEncoder(f).Encode(args)
		_ = f.Close()
	}
	if os.Getenv("TTZL_FAKE_SLEEP") == "1" {
		time.Sleep(10 * time.Second)
	}
	if os.Getenv("TTZL_FAKE_EXIT") == "1" {
		fmt.Fprintln(os.Stderr, "synthetic native process failure")
		os.Exit(7)
	}
	if len(args) == 0 {
		os.Exit(10)
	}
	switch args[0] {
	case "list2":
		if os.Getenv("TTZL_FAKE_STOPPED") == "1" {
			fmt.Println("2,测试实例,0,0,0,-1,-1")
			return
		}
		fmt.Println("2,测试实例,100,101,1,500,501,1280,720,240")
		return
	case "info":
		fmt.Println(`{"2":{"index":"2","name":"MuMu 测试","is_process_started":true,"is_android_started":true,"player_state":"start_finished","adb_host_ip":"127.0.0.1","adb_port":16666,"error_code":0,"launch_err_code":0}}`)
		return
	case "launch", "control":
		fmt.Println("accepted")
		return
	case "connect":
		fmt.Printf("connected to %s\n", args[1])
		return
	case "devices":
		fmt.Println("List of devices attached\n127.0.0.1:7555\tdevice model:fixture")
		return
	}
	if len(args) < 3 || args[0] != "-s" || args[1] == "" {
		fmt.Fprintln(os.Stderr, "explicit serial missing")
		os.Exit(11)
	}
	args = args[2:]
	switch args[0] {
	case "get-state":
		fmt.Println("device")
	case "install":
		if os.Getenv("TTZL_FAKE_INSTALL_FAILURE") == "1" {
			fmt.Println("Failure [INSTALL_FAILED_UPDATE_INCOMPATIBLE]")
			return
		}
		fmt.Println("Performing Streamed Install\nSuccess")
	case "shell":
		if len(args) >= 3 && args[1] == "getprop" {
			if os.Getenv("TTZL_FAKE_BOOT_PENDING") == "1" {
				fmt.Println("0")
			} else {
				fmt.Println("1")
			}
			return
		}
		if len(args) >= 3 && args[1] == "am" && args[2] == "start" {
			if os.Getenv("TTZL_FAKE_LAUNCH_FAILURE") == "1" {
				fmt.Println("Error type 3\nError: Activity class does not exist.")
				return
			}
			fmt.Println("Starting: Intent { synthetic }\nStatus: ok\nComplete")
			return
		}
		fmt.Fprintln(os.Stderr, "unexpected synthetic shell command")
		os.Exit(13)
	default:
		fmt.Fprintln(os.Stderr, "unexpected synthetic command")
		os.Exit(14)
	}
}

func fixture(t *testing.T, kind string) (Config, string) {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "commands.jsonl")
	t.Setenv("TTZL_ADAPTER_FAKE", "1")
	t.Setenv("TTZL_FAKE_LOG", log)
	return Config{Kind: kind, ControlPath: bin, ADBPath: bin, Index: 2}, log
}

func readCommands(t *testing.T, path string) [][]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	result := [][]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var args []string
		if err := json.Unmarshal([]byte(line), &args); err != nil {
			t.Fatal(err)
		}
		result = append(result, args)
	}
	return result
}

func TestLDListFormats(t *testing.T) {
	instances, err := parseLDList("0,已停止,0,0,0,-1,-1\r\n2,中文 名称,12,13,1,54,55,1280,720,240\r\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) != 2 || instances[0].Running || instances[0].AndroidReady {
		t.Fatalf("unexpected stopped instance: %#v", instances)
	}
	if instances[1].Serial != "127.0.0.1:5559" || !instances[1].Running || !instances[1].AndroidReady || instances[1].Name != "中文 名称" {
		t.Fatalf("bad selected instance: %#v", instances[1])
	}
	for _, bad := range []string{"error: command unavailable", "0,name,0,0,yes,1,1", "99999,desktop,0,0,1,2,3", "0,a,0,0,0,-1,-1\n0,b,0,0,0,-1,-1"} {
		if _, err := parseLDList(bad); err == nil {
			t.Errorf("accepted malformed list %q", bad)
		}
	}
}

func TestMuMuDocumentedFieldsAndEnvelopeFixtures(t *testing.T) {
	record := `{"index":"3","name":"测试","is_process_started":true,"is_android_started":true,"player_state":"start_finished","adb_host_ip":"127.0.0.1","adb_port":19191}`
	for _, raw := range []string{record, "[" + record + "]", `{"3":` + record + `}`, `{"data":[` + record + `]}`} {
		instances, err := parseMuMuList(raw)
		if err != nil {
			t.Fatal(err)
		}
		if len(instances) != 1 || instances[0].Index != 3 || instances[0].Serial != "127.0.0.1:19191" || !instances[0].AndroidReady {
			t.Fatalf("bad synthetic envelope: %#v", instances)
		}
	}
	stopped, err := parseMuMuList(`{"index":"4","name":"off","is_process_started":false,"is_android_started":false}`)
	if err != nil || len(stopped) != 1 || stopped[0].Serial != "" || stopped[0].Running {
		t.Fatalf("stopped: %#v, %v", stopped, err)
	}
	failure, err := parseMuMuList(`{"index":5,"launch_err_code":42,"launch_err_msg":"VT disabled"}`)
	if err != nil || !strings.Contains(failure[0].Error, "VT disabled") {
		t.Fatalf("vendor error lost: %#v, %v", failure, err)
	}
	for _, bad := range []string{"not JSON", `{"error_code":5,"error_msg":"blocked"}`, `{"index":0,"adb_port":99999}`, `{"index":0,"is_android_started":"perhaps"}`, `{"unexpected":true}`} {
		if _, err := parseMuMuList(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestADBDevicesDoesNotClaimBootReady(t *testing.T) {
	instances, err := parseADBDevices("List of devices attached\nphone\tdevice model:Pixel\n127.0.0.1:7555\tunauthorized\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) != 2 || !instances[0].Running || instances[0].AndroidReady || instances[1].Error != "ADB unauthorized" {
		t.Fatalf("unexpected instances: %#v", instances)
	}
}

func TestStartRequiresExistingSelectedInstance(t *testing.T) {
	cfg, log := fixture(t, KindLDPlayer)
	cfg.Index = 9
	if err := Start(context.Background(), &cfg); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("want missing-instance error: %v", err)
	}
	commands := readCommands(t, log)
	if !reflect.DeepEqual(commands, [][]string{{"list2"}}) {
		t.Fatalf("unexpected mutation: %v", commands)
	}
}

func TestStartStoppedInstance(t *testing.T) {
	cfg, log := fixture(t, KindLDPlayer)
	t.Setenv("TTZL_FAKE_STOPPED", "1")
	if err := Start(context.Background(), &cfg); err != nil {
		t.Fatal(err)
	}
	commands := readCommands(t, log)
	if !reflect.DeepEqual(commands[len(commands)-1], []string{"launch", "--index", "2"}) {
		t.Fatalf("wrong launch: %v", commands)
	}
}

func TestWaitReadyRoutesChosenInstance(t *testing.T) {
	for _, kind := range []string{KindLDPlayer, KindMuMu} {
		t.Run(kind, func(t *testing.T) {
			cfg, log := fixture(t, kind)
			cfg.Serial = "stale-device"
			if err := WaitReady(context.Background(), &cfg); err != nil {
				t.Fatal(err)
			}
			want := "127.0.0.1:5559"
			if kind == KindMuMu {
				want = "127.0.0.1:16666"
			}
			if cfg.Serial != want {
				t.Fatalf("serial=%s, want=%s", cfg.Serial, want)
			}
			for _, args := range readCommands(t, log) {
				if args[0] == "-s" && args[1] != want {
					t.Fatalf("wrong routing: %v", args)
				}
			}
		})
	}
}

func TestWaitReadyTimeoutPreservesCause(t *testing.T) {
	cfg, _ := fixture(t, KindADB)
	cfg.Serial = "fixture-device"
	t.Setenv("TTZL_FAKE_BOOT_PENDING", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	err := WaitReady(ctx, &cfg)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "Android") {
		t.Fatalf("want contextual deadline: %v", err)
	}
}

func TestInstallPreservesDataAndArgumentBoundaries(t *testing.T) {
	cfg, log := fixture(t, KindADB)
	cfg.Serial = "chosen-device"
	apk := filepath.Join(t.TempDir(), "新版 apk ; & $ test.apk")
	if err := os.WriteFile(apk, []byte("synthetic apk fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	var events []CommandEvent
	cfg.Trace = func(e CommandEvent) { events = append(events, e) }
	if err := Install(context.Background(), cfg, apk); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"-s", "chosen-device", "install", "-r", apk}}
	if got := readCommands(t, log); !reflect.DeepEqual(got, want) {
		t.Fatalf("argv=%v, want=%v", got, want)
	}
	if len(events) != 1 || events[0].ExitCode != 0 || !strings.Contains(events[0].Stdout, "Success") {
		t.Fatalf("missing command trace: %#v", events)
	}
}

func TestInstallRejectsFailureDespiteZeroExit(t *testing.T) {
	cfg, _ := fixture(t, KindADB)
	cfg.Serial = "chosen-device"
	t.Setenv("TTZL_FAKE_INSTALL_FAILURE", "1")
	apk := filepath.Join(t.TempDir(), "next.apk")
	if err := os.WriteFile(apk, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Install(context.Background(), cfg, apk); err == nil || !strings.Contains(err.Error(), "INSTALL_FAILED_UPDATE_INCOMPATIBLE") {
		t.Fatalf("install failure lost: %v", err)
	}
}

func TestSubprocessFailureIncludesStderrAndTrace(t *testing.T) {
	cfg, _ := fixture(t, KindLDPlayer)
	t.Setenv("TTZL_FAKE_EXIT", "1")
	var event CommandEvent
	cfg.Trace = func(e CommandEvent) { event = e }
	_, err := Enumerate(context.Background(), cfg)
	var commandErr *CommandError
	if !errors.As(err, &commandErr) || !strings.Contains(err.Error(), "synthetic native process failure") {
		t.Fatalf("lost command error: %v", err)
	}
	if event.ExitCode != 7 || event.Error == "" || !strings.Contains(event.Stderr, "synthetic") {
		t.Fatalf("lost trace: %#v", event)
	}
}

func TestCancellationKillsFakeCommand(t *testing.T) {
	cfg, _ := fixture(t, KindLDPlayer)
	t.Setenv("TTZL_FAKE_SLEEP", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := Enumerate(ctx, cfg)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("context cause lost: %v", err)
	}
}

func TestLaunchArgumentsAndAndroidError(t *testing.T) {
	cfg, log := fixture(t, KindADB)
	cfg.Serial = "selected"
	if err := Launch(context.Background(), cfg, "com.example.game", ".MainActivity"); err != nil {
		t.Fatal(err)
	}
	want := []string{"-s", "selected", "shell", "am", "start", "-W", "-n", "com.example.game/.MainActivity"}
	if got := readCommands(t, log); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("bad launch argv: %v", got)
	}
	if err := Launch(context.Background(), cfg, "com.example.game;echo", ".MainActivity"); err == nil {
		t.Fatal("unsafe package accepted")
	}
	if err := Launch(context.Background(), cfg, "com.example.game", "other.package/.MainActivity"); err == nil {
		t.Fatal("foreign activity accepted")
	}
	t.Setenv("TTZL_FAKE_LAUNCH_FAILURE", "1")
	if err := Launch(context.Background(), cfg, "com.example.game", ""); err == nil || !strings.Contains(err.Error(), "Error type 3") {
		t.Fatalf("Android zero-exit error lost: %v", err)
	}
}

func TestMissingSerialNeverRunsADB(t *testing.T) {
	cfg, log := fixture(t, KindADB)
	cmd := ADBCommand(context.Background(), cfg, "shell", "id")
	if err := cmd.Run(); err == nil {
		t.Fatal("missing serial accepted")
	}
	if got := readCommands(t, log); len(got) != 0 {
		t.Fatalf("unexpected invocation: %v", got)
	}
}

func TestActivityInnerClassIsQuotedForAndroidShell(t *testing.T) {
	cfg, log := fixture(t, KindADB)
	cfg.Serial = "selected"
	if err := Launch(context.Background(), cfg, "com.example.game", ".Main$Nested"); err != nil {
		t.Fatal(err)
	}
	commands := readCommands(t, log)
	if got := commands[0][len(commands[0])-1]; got != "'com.example.game/.Main$Nested'" {
		t.Fatalf("remote shell could expand activity: %q", got)
	}
}

func TestDiscoveryAndEncodingFixtures(t *testing.T) {
	root := filepath.Join(t.TempDir(), "中文 emulator")
	if err := os.MkdirAll(filepath.Join(root, "nx_main"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"mumu-cli.exe", "MuMuManager.exe", "adb.exe"} {
		if err := os.WriteFile(filepath.Join(root, "nx_main", name), []byte("fixture"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	configs := discoverRoots([]string{root, root})
	if len(configs) != 1 || filepath.Base(configs[0].ControlPath) != "mumu-cli.exe" || filepath.Base(configs[0].ADBPath) != "adb.exe" {
		t.Fatalf("discovery=%#v", configs)
	}
	if got, err := decodeCLIOutput([]byte{0xff, 0xfe, 'O', 0, 'K', 0}); err != nil || got != "OK" {
		t.Fatalf("UTF16 decode %q: %v", got, err)
	}
	if runtime.GOOS != "windows" {
		if _, err := decodeCLIOutput([]byte{0x81, 0x82}); err == nil {
			t.Fatal("invalid UTF8 silently lost")
		}
		found, err := Discover(context.Background())
		if err != nil || len(found) != 0 {
			t.Fatalf("Linux should not claim a Windows emulator: %v %v", found, err)
		}
	}
}
