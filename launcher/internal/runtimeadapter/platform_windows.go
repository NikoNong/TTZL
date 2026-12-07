//go:build windows

package runtimeadapter

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func hideConsole(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true} }

var multiByteToWideChar = syscall.NewLazyDLL("kernel32.dll").NewProc("MultiByteToWideChar")

func decodeSystemCodePage(data []byte) (string, error) {
	if len(data) == 0 {
		return "", nil
	}
	// CP_OEMCP=1 matches the command-line tools' native Windows console encoding.
	n, _, callErr := multiByteToWideChar.Call(1, 0, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), 0, 0)
	if n == 0 {
		return "", fmt.Errorf("decode Windows console output: %w", callErr)
	}
	units := make([]uint16, int(n))
	written, _, callErr := multiByteToWideChar.Call(1, 0, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), uintptr(unsafe.Pointer(&units[0])), n)
	if written == 0 {
		return "", fmt.Errorf("decode Windows console output: %w", callErr)
	}
	return syscall.UTF16ToString(units[:int(written)]), nil
}

var registryValue = regexp.MustCompile(`^\s*(DisplayName|InstallLocation|DisplayIcon|UninstallString)\s+REG_(?:EXPAND_)?SZ\s+(.*)$`)

func registryInstallRoots(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	reg := filepath.Join(os.Getenv("SystemRoot"), "System32", "reg.exe")
	if _, err := os.Stat(reg); err != nil {
		return nil, fmt.Errorf("read installed programs: %w", err)
	}
	roots := []string{}
	for _, key := range []string{`HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`, `HKLM\SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall`, `HKCU\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`} {
		cmd := exec.CommandContext(ctx, reg, "query", key, "/s")
		hideConsole(cmd)
		var out, errout bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &errout
		if err := cmd.Run(); err != nil {
			if ctx.Err() != nil {
				return roots, fmt.Errorf("registry discovery: %w", ctx.Err())
			}
			// Optional registry branches can be absent. Existing branches are also
			// covered by conventional paths and an explicitly supplied path.
			text := strings.ToLower(errout.String())
			if strings.Contains(text, "unable to find") || strings.Contains(text, "cannot find") {
				continue
			}
			return roots, fmt.Errorf("registry discovery %s: %w: %s", key, err, strings.TrimSpace(errout.String()))
		}
		fields := map[string]string{}
		flush := func() {
			name := strings.ToLower(fields["DisplayName"])
			if !strings.Contains(name, "mumu") && !strings.Contains(name, "ldplayer") && !strings.Contains(name, "雷电") {
				fields = map[string]string{}
				return
			}
			if path := fields["InstallLocation"]; path != "" {
				roots = append(roots, strings.Trim(path, `"`))
			}
			for _, k := range []string{"DisplayIcon", "UninstallString"} {
				value := strings.TrimSpace(fields[k])
				if value == "" {
					continue
				}
				if strings.HasPrefix(value, `"`) {
					if end := strings.Index(value[1:], `"`); end >= 0 {
						value = value[1 : end+1]
					}
				} else if end := strings.Index(strings.ToLower(value), ".exe"); end >= 0 {
					value = value[:end+4]
				}
				roots = append(roots, filepath.Dir(value))
			}
			fields = map[string]string{}
		}
		decoded, decodeErr := decodeCLIOutput(out.Bytes())
		if decodeErr != nil {
			return roots, decodeErr
		}
		for _, line := range strings.Split(decoded, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "HKEY_") {
				flush()
				continue
			}
			if match := registryValue.FindStringSubmatch(line); len(match) == 3 {
				fields[match[1]] = strings.TrimSpace(match[2])
			}
		}
		flush()
	}
	return roots, nil
}
