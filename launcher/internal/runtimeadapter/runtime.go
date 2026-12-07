// Package runtimeadapter controls existing, explicitly selected Android instances.
// It neither creates emulator instances nor changes emulator or application data.
package runtimeadapter

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	KindLDPlayer = "ldplayer"
	KindMuMu     = "mumu"
	KindADB      = "adb"
)

type Config struct {
	Kind        string `json:"kind"`
	ControlPath string `json:"controlPath"`
	ADBPath     string `json:"adbPath"`
	Index       int    `json:"index"`
	Serial      string `json:"serial"`
	// Trace is called synchronously after each internal subprocess completes.
	// The caller owns synchronization if it shares a trace sink across sessions.
	Trace func(CommandEvent) `json:"-"`
}

type Instance struct {
	Index        int    `json:"index"`
	Name         string `json:"name"`
	Running      bool   `json:"running"`
	AndroidReady bool   `json:"androidReady"`
	Serial       string `json:"serial"`
	// Error is the vendor's per-instance error, when supplied, not a guessed cause.
	Error string `json:"error,omitempty"`
}

type CommandEvent struct {
	Executable      string        `json:"executable"`
	Args            []string      `json:"args"`
	Stdout          string        `json:"stdout"`
	Stderr          string        `json:"stderr"`
	ExitCode        int           `json:"exitCode"`
	Error           string        `json:"error,omitempty"`
	StartedAt       time.Time     `json:"startedAt"`
	Duration        time.Duration `json:"duration"`
	StdoutRawBase64 string        `json:"stdoutRawBase64,omitempty"`
	StderrRawBase64 string        `json:"stderrRawBase64,omitempty"`
}

type CommandError struct {
	Event CommandEvent
	Cause error
}

func (e *CommandError) Error() string {
	detail := strings.TrimSpace(e.Event.Stderr + "\n" + e.Event.Stdout)
	if len(detail) > 4096 {
		detail = detail[:4096] + "…"
	}
	if detail == "" {
		detail = e.Event.Error
	}
	return fmt.Sprintf("%s %q failed (exit %d): %s", filepath.Base(e.Event.Executable), e.Event.Args, e.Event.ExitCode, detail)
}
func (e *CommandError) Unwrap() error { return e.Cause }

func DownloadURL(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case KindLDPlayer:
		return "https://www.ldmnq.com/"
	case KindMuMu:
		return "https://mumu.163.com/download/"
	case KindADB:
		return "https://developer.android.com/tools/releases/platform-tools"
	default:
		return ""
	}
}

func run(ctx context.Context, cfg Config, executable string, args ...string) (CommandEvent, error) {
	cmd := exec.CommandContext(ctx, executable, args...)
	hideConsole(cmd)
	return runCmd(ctx, cfg, cmd)
}

func runCmd(ctx context.Context, cfg Config, cmd *exec.Cmd) (CommandEvent, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	event := CommandEvent{Executable: cmd.Path, StartedAt: time.Now(), ExitCode: -1}
	if len(cmd.Args) > 0 {
		event.Args = append([]string(nil), cmd.Args[1:]...)
	}
	err := cmd.Run()
	event.Duration = time.Since(event.StartedAt)
	var stdoutErr, stderrErr error
	event.Stdout, stdoutErr = decodeCLIOutput(stdout.Bytes())
	event.Stderr, stderrErr = decodeCLIOutput(stderr.Bytes())
	if !utf8.Valid(stdout.Bytes()) {
		event.StdoutRawBase64 = base64.StdEncoding.EncodeToString(stdout.Bytes())
	}
	if !utf8.Valid(stderr.Bytes()) {
		event.StderrRawBase64 = base64.StdEncoding.EncodeToString(stderr.Bytes())
	}
	if err == nil && stdoutErr != nil {
		err = stdoutErr
	}
	if err == nil && stderrErr != nil {
		err = stderrErr
	}
	if cmd.ProcessState != nil {
		event.ExitCode = cmd.ProcessState.ExitCode()
	}
	if err != nil {
		event.Error = err.Error()
	}
	if cfg.Trace != nil {
		cfg.Trace(event)
	}
	if err != nil {
		cause := err
		if ctx.Err() != nil {
			cause = ctx.Err()
		}
		return event, &CommandError{Event: event, Cause: cause}
	}
	return event, nil
}

func prepare(cfg *Config, needADB bool) error {
	if cfg == nil {
		return errors.New("runtime configuration is nil")
	}
	cfg.Kind = strings.ToLower(strings.TrimSpace(cfg.Kind))
	switch cfg.Kind {
	case KindLDPlayer, KindMuMu:
		if cfg.Index < 0 {
			return errors.New("select an existing emulator instance first")
		}
		control, err := resolveControl(cfg.Kind, cfg.ControlPath)
		if err != nil {
			return err
		}
		cfg.ControlPath = control
	case KindADB:
		needADB = true
	default:
		return fmt.Errorf("unsupported runtime kind %q", cfg.Kind)
	}
	if needADB {
		adb, err := resolveADB(*cfg)
		if err != nil {
			return err
		}
		cfg.ADBPath = adb
	}
	return nil
}

// Enumerate lists existing instances. It never invents an instance with index 0.
func Enumerate(ctx context.Context, cfg Config) ([]Instance, error) {
	if err := prepare(&cfg, cfg.Kind == KindADB); err != nil {
		return nil, err
	}
	var event CommandEvent
	var err error
	switch cfg.Kind {
	case KindLDPlayer:
		event, err = run(ctx, cfg, cfg.ControlPath, "list2")
		if err != nil {
			return nil, err
		}
		return parseLDList(event.Stdout)
	case KindMuMu:
		event, err = run(ctx, cfg, cfg.ControlPath, "info", "--vmindex", "all")
		if err != nil {
			return nil, err
		}
		instances, parseErr := parseMuMuList(event.Stdout)
		if parseErr != nil {
			return nil, fmt.Errorf("MuMu info/control CLI required; legacy api is not assumed: %w", parseErr)
		}
		return instances, nil
	case KindADB:
		event, err = run(ctx, cfg, cfg.ADBPath, "devices", "-l")
		if err != nil {
			return nil, err
		}
		return parseADBDevices(event.Stdout)
	}
	return nil, errors.New("unreachable runtime kind")
}

// Start launches only the selected existing instance. WaitReady is a separate step.
func Start(ctx context.Context, cfg *Config) error {
	if err := prepare(cfg, false); err != nil {
		return err
	}
	if cfg.Kind == KindADB {
		if strings.TrimSpace(cfg.Serial) == "" {
			return errors.New("select an ADB serial first")
		}
		return prepare(cfg, true)
	}
	instances, err := Enumerate(ctx, *cfg)
	if err != nil {
		return err
	}
	instance, err := selectedInstance(instances, *cfg)
	if err != nil {
		return err
	}
	cfg.Serial = instance.Serial // Discard a stale serial from an earlier selection.
	if instance.Running {
		return nil
	}
	if cfg.Kind == KindLDPlayer {
		_, err = run(ctx, *cfg, cfg.ControlPath, "launch", "--index", strconv.Itoa(cfg.Index))
	} else {
		_, err = run(ctx, *cfg, cfg.ControlPath, "control", "--vmindex", strconv.Itoa(cfg.Index), "launch")
	}
	return err
}

// WaitReady waits for vendor readiness and Android boot completion, and resolves
// cfg.Serial and cfg.ADBPath. ADB state=device alone is not Android readiness.
func WaitReady(ctx context.Context, cfg *Config) error {
	if err := prepare(cfg, true); err != nil {
		return err
	}
	if cfg.Kind == KindADB && strings.TrimSpace(cfg.Serial) == "" {
		return errors.New("select an ADB serial first")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var lastErr error
	connectedSerial := ""
	for {
		if ctx.Err() != nil {
			return waitError(ctx.Err(), lastErr)
		}
		ready := cfg.Kind == KindADB
		if cfg.Kind != KindADB {
			instances, err := Enumerate(ctx, *cfg)
			if err != nil {
				return err
			}
			instance, err := selectedInstance(instances, *cfg)
			if err != nil {
				return err
			}
			if instance.Error != "" {
				return fmt.Errorf("instance %d: %s", cfg.Index, instance.Error)
			}
			ready = instance.AndroidReady
			if ready {
				if instance.Serial == "" {
					return errors.New("Android is ready but the emulator did not report an ADB endpoint")
				}
				cfg.Serial = instance.Serial
			} else {
				lastErr = fmt.Errorf("instance %d has not finished Android startup", cfg.Index)
			}
		}
		if ready {
			if _, _, splitErr := net.SplitHostPort(cfg.Serial); splitErr == nil && connectedSerial != cfg.Serial {
				event, err := run(ctx, *cfg, cfg.ADBPath, "connect", cfg.Serial)
				if err == nil && adbFailure(event.Stdout+"\n"+event.Stderr) != "" {
					err = fmt.Errorf("ADB connect: %s", strings.TrimSpace(event.Stdout+"\n"+event.Stderr))
				}
				if err != nil {
					lastErr = err
					ready = false
				} else {
					connectedSerial = cfg.Serial
				}
			}
			if ready {
				state, err := runCmd(ctx, *cfg, ADBCommand(ctx, *cfg, "get-state"))
				if err != nil {
					lastErr = err
					connectedSerial = ""
				} else if strings.TrimSpace(state.Stdout) != "device" {
					lastErr = fmt.Errorf("ADB device %s is %q", cfg.Serial, strings.TrimSpace(state.Stdout))
					connectedSerial = ""
				} else {
					boot, err := runCmd(ctx, *cfg, ADBCommand(ctx, *cfg, "shell", "getprop", "sys.boot_completed"))
					if err != nil {
						lastErr = err
					} else if strings.TrimSpace(boot.Stdout) == "1" {
						return nil
					} else {
						lastErr = errors.New("Android boot is not complete")
					}
				}
			}
		}
		timer := time.NewTimer(500 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return waitError(ctx.Err(), lastErr)
		case <-timer.C:
		}
	}
}

func waitError(err, last error) error {
	if last != nil {
		return fmt.Errorf("waiting for Android: %w; last check: %v", err, last)
	}
	return fmt.Errorf("waiting for Android: %w", err)
}

func selectedInstance(instances []Instance, cfg Config) (Instance, error) {
	for _, instance := range instances {
		if instance.Index == cfg.Index {
			return instance, nil
		}
	}
	return Instance{}, fmt.Errorf("selected instance %d was not found; choose an existing instance", cfg.Index)
}

// ADBCommand returns a command with an explicit -s serial and no host shell.
// Callers own Start/Wait and stdout/stderr handling (for example continuous logcat).
// An invalid configuration is carried in cmd.Err, so Start/Run fails safely.
func ADBCommand(ctx context.Context, cfg Config, args ...string) *exec.Cmd {
	var validationErr error
	if strings.TrimSpace(cfg.Serial) == "" || strings.ContainsAny(cfg.Serial, "\x00\r\n") {
		validationErr = errors.New("ADB operation requires an explicit valid selected serial; run WaitReady first")
	}
	adb, err := resolveADB(cfg)
	if err != nil {
		validationErr = err
	}
	argv := append([]string{"-s", cfg.Serial}, args...)
	cmd := exec.CommandContext(ctx, adb, argv...)
	hideConsole(cmd)
	if validationErr != nil {
		cmd.Err = validationErr
	}
	return cmd
}

// Install performs a data-preserving replacement, never uninstall/clear/downgrade.
// APK metadata and post-install version checks belong to the caller.
func Install(ctx context.Context, cfg Config, apkPath string) error {
	if !strings.EqualFold(filepath.Ext(apkPath), ".apk") {
		return errors.New("ADB update requires a single .apk file")
	}
	abs, err := filepath.Abs(apkPath)
	if err != nil {
		return err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return fmt.Errorf("read APK: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("APK path is not a regular file")
	}
	event, err := runCmd(ctx, cfg, ADBCommand(ctx, cfg, "install", "-r", abs))
	if err != nil {
		return err
	}
	combined := event.Stdout + "\n" + event.Stderr
	if failure := adbFailure(combined); failure != "" {
		return fmt.Errorf("APK update failed: %s", failure)
	}
	for _, line := range strings.Split(combined, "\n") {
		if strings.TrimSpace(line) == "Success" {
			return nil
		}
	}
	return fmt.Errorf("APK update returned no Success acknowledgement: %s", strings.TrimSpace(combined))
}

var packagePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)+$`)
var activityPattern = regexp.MustCompile(`^\.?[A-Za-z_$][A-Za-z0-9_.$]*$`)

// Launch reports whether Android accepted the launch; it does not assert that
// the game subsequently passed its own startup checks or reached playable UI.
func Launch(ctx context.Context, cfg Config, pkg, activity string) error {
	if !packagePattern.MatchString(pkg) {
		return fmt.Errorf("invalid Android package name %q", pkg)
	}
	args := []string{"shell", "am", "start", "-W"}
	if activity == "" {
		args = append(args, "-a", "android.intent.action.MAIN", "-c", "android.intent.category.LAUNCHER", "-p", pkg)
	} else {
		if strings.Contains(activity, "/") {
			parts := strings.Split(activity, "/")
			if len(parts) != 2 || parts[0] != pkg {
				return errors.New("activity component does not belong to the selected package")
			}
			activity = parts[1]
		}
		if !activityPattern.MatchString(activity) {
			return fmt.Errorf("invalid Android activity %q", activity)
		}
		component := pkg + "/" + activity
		// adb shell has a second (Android) shell layer. Dollar signs are legal
		// in Java inner-class names and must not expand as remote variables.
		if strings.Contains(component, "$") {
			component = "'" + component + "'"
		}
		args = append(args, "-n", component)
	}
	event, err := runCmd(ctx, cfg, ADBCommand(ctx, cfg, args...))
	if err != nil {
		return err
	}
	combined := event.Stdout + "\n" + event.Stderr
	if failure := adbFailure(combined); failure != "" {
		return fmt.Errorf("Android launch failed: %s", failure)
	}
	for _, line := range strings.Split(combined, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Status:") && strings.TrimSpace(strings.TrimPrefix(line, "Status:")) != "ok" {
			return fmt.Errorf("Android launch failed: %s", line)
		}
	}
	return nil
}

func adbFailure(output string) string {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "failure") || strings.HasPrefix(lower, "error:") || strings.HasPrefix(lower, "error type") || strings.Contains(lower, "exception") || strings.Contains(lower, "failed to connect") || strings.Contains(lower, "cannot connect") || strings.Contains(lower, "unable to connect") {
			return line
		}
	}
	return ""
}
