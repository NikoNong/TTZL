// Package bundledruntime starts the bundled Lunaria executable directly. It
// neither modifies APKs nor discovers, downloads or controls Android emulators.
package bundledruntime

import (
	"bufio"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"
)

const MaxLineBytes = 64 << 10

type Config struct {
	BundleDir string `json:"bundleDir"`
	APKPath   string `json:"apkPath"`
	DataDir   string `json:"dataDir"`
	Profile   string `json:"profile"`
	// Supplied after verification. For APKS this is the whole container hash,
	// never only base.apk; the single-APK compatibility allowlist stays isolated.
	VerifiedAPKHash string `json:"verifiedApkSha256"`
}

// PID is immutable. Completion includes process exit AND drained output. A
// callback is invoked serially and must return promptly; there is no unbounded
// log queue. The caller owns diagnostic persistence and must finish its session
// after Done closes. Merely abandoning Wait never terminates the game.
type Process struct {
	PID      int
	cmd      *exec.Cmd
	done     chan struct{}
	mu       sync.RWMutex
	exitCode int
	err      error
	finished bool
}

// Start uses an argument array, not a shell. BundleDir contains lunaria(.exe)
// and its dependencies; DataDir holds persistent settings, profiles and cache.
// No context cancellation is wired to process termination. APKPath is read by
// Lunaria as supplied and this package never edits it or removes user data.
func Start(config Config, onLine func(string)) (*Process, error) {
	if config.Profile != "ttzl" && config.Profile != "crownless" {
		return nil, errors.New("runtime profile must be ttzl or crownless")
	}
	info, err := Inspect(config.BundleDir)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(config.APKPath) == "" || strings.TrimSpace(config.DataDir) == "" {
		return nil, errors.New("APK path and data directory are required")
	}
	apk, err := filepath.Abs(config.APKPath)
	if err != nil {
		return nil, err
	}
	stat, err := os.Stat(apk)
	if err != nil {
		return nil, fmt.Errorf("read APK: %w", err)
	}
	if !stat.Mode().IsRegular() || stat.Size() == 0 || (!strings.EqualFold(filepath.Ext(apk), ".apk") && !strings.EqualFold(filepath.Ext(apk), ".apks")) {
		return nil, errors.New("game path must identify a nonempty .apk or .apks file")
	}
	if strings.EqualFold(filepath.Ext(apk), ".apks") {
		digest, err := hex.DecodeString(config.VerifiedAPKHash)
		if err != nil || len(digest) != 32 {
			return nil, errors.New("APKS must be verified before launch")
		}
	}
	dataDir, err := filepath.Abs(config.DataDir)
	if err != nil {
		return nil, err
	}
	for _, dir := range []string{dataDir, filepath.Join(dataDir, "cache", "packages"), filepath.Join(dataDir, "screenshots")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, fmt.Errorf("prepare runtime data directory: %w", err)
		}
	}
	configFile, configErr := os.OpenFile(filepath.Join(dataDir, "lunaria.conf"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if configErr == nil {
		_, writeErr := configFile.WriteString("LUNARIA_LOCALE=zh-TW\nLUNARIA_WIDTH=1280\nLUNARIA_HEIGHT=720\n")
		closeErr := configFile.Close()
		if writeErr != nil {
			return nil, fmt.Errorf("write initial runtime settings: %w", writeErr)
		}
		if closeErr != nil {
			return nil, closeErr
		}
	} else if !os.IsExist(configErr) {
		return nil, fmt.Errorf("read runtime settings: %w", configErr)
	}
	cmd := exec.Command(info.Executable, "--data-root", dataDir, "--profile", config.Profile, apk)
	cmd.Dir = info.BundleDir
	cmd.Env = hostEnvironment(packageCacheEnvironment(compatibilityEnvironment(runtimeEnvironment(os.Environ(), dataDir), config.VerifiedAPKHash), apk, config.VerifiedAPKHash))
	configureProcess(cmd)
	// Both child handles point to one pipe. Unlike StdoutPipe, this pipe is
	// owned by us and exec.Cmd.Wait cannot close it before tail logs are read.
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = writer, writer
	if err := cmd.Start(); err != nil {
		reader.Close()
		writer.Close()
		return nil, fmt.Errorf("start bundled Lunaria: %w", err)
	}
	writer.Close()
	p := &Process{PID: cmd.Process.Pid, cmd: cmd, done: make(chan struct{}), exitCode: -1}
	drained := make(chan error, 1)
	go func() { defer reader.Close(); drained <- drainLines(reader, onLine) }()
	go func() {
		waitErr := cmd.Wait()
		captureErr := <-drained
		if captureErr != nil {
			if waitErr == nil {
				waitErr = fmt.Errorf("runtime output capture: %w", captureErr)
			} else {
				waitErr = fmt.Errorf("%w; runtime output capture: %v", waitErr, captureErr)
			}
		}
		p.mu.Lock()
		p.err = waitErr
		if cmd.ProcessState != nil {
			p.exitCode = cmd.ProcessState.ExitCode()
		}
		p.finished = true
		p.mu.Unlock()
		close(p.done)
	}()
	return p, nil
}

func (p *Process) Done() <-chan struct{} { return p.done }
func (p *Process) Wait() error           { <-p.done; return p.Err() }

// ExitCode returns (-1,false) until output has drained, and the OS exit code
// afterward. A signal-terminated Unix process has exit code -1 with ready=true.
func (p *Process) ExitCode() (code int, ready bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.exitCode, p.finished
}
func (p *Process) Err() error { p.mu.RLock(); defer p.mu.RUnlock(); return p.err }

// Terminate force-stops only this runtime process. Call solely for an explicit
// user request. It does not remove data and is never called by Wait or shutdown.
func (p *Process) Terminate() error {
	err := p.cmd.Process.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}

func drainLines(input io.Reader, onLine func(string)) (result error) {
	reader := bufio.NewReaderSize(input, 64*1024)
	line := make([]byte, 0, 4096)
	truncated := false
	emit := func() {
		text := strings.ToValidUTF8(strings.TrimSuffix(string(line), "\r"), "�")
		if truncated || len(text) > MaxLineBytes {
			const marker = " [bundled-runtime: line truncated]"
			limit := MaxLineBytes - len(marker)
			if len(text) > limit {
				for limit > 0 && !utf8.RuneStart(text[limit]) {
					limit--
				}
				text = text[:limit]
			}
			text += marker
		}
		if onLine != nil {
			// A failing logging callback must not close the pipe and thereby
			// break the game. Keep draining and report the capture failure.
			func() {
				defer func() {
					if recover() != nil {
						result = errors.New("log callback panicked; remaining output was drained without callbacks")
						onLine = nil
					}
				}()
				onLine(text)
			}()
		}
		line = line[:0]
		truncated = false
	}
	for {
		part, err := reader.ReadSlice('\n')
		complete := len(part) > 0 && part[len(part)-1] == '\n'
		if complete {
			part = part[:len(part)-1]
		}
		available := MaxLineBytes - len(line)
		keep := len(part)
		if keep > available {
			keep = available
			truncated = true
		}
		line = append(line, part[:keep]...)
		if complete || (err != nil && err != bufio.ErrBufferFull && (len(line) > 0 || truncated)) {
			emit()
		}
		if err != nil && err != bufio.ErrBufferFull {
			if err != io.EOF {
				if result != nil {
					return fmt.Errorf("%w; read output: %v", result, err)
				}
				return err
			}
			return result
		}
	}
}
