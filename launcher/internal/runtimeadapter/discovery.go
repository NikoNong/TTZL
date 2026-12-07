package runtimeadapter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func controlCandidates(kind, root string) []string {
	if kind == KindLDPlayer {
		return []string{filepath.Join(root, "ldconsole.exe"), filepath.Join(root, "dnconsole.exe")}
	}
	return []string{filepath.Join(root, "mumu-cli.exe"), filepath.Join(root, "MuMuManager.exe"), filepath.Join(root, "nx_main", "mumu-cli.exe"), filepath.Join(root, "nx_main", "MuMuManager.exe"), filepath.Join(root, "shell", "MuMuManager.exe")}
}

func executableFile(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("executable path is empty")
	}
	if !strings.ContainsAny(path, `/\`) {
		found, err := exec.LookPath(path)
		if err != nil {
			return "", err
		}
		path = found
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not an executable file", path)
	}
	return filepath.Abs(path)
}

func resolveControl(kind, path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("select an installed %s control executable; official setup: %s", kind, DownloadURL(kind))
	}
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		for _, candidate := range controlCandidates(kind, path) {
			if found, err := executableFile(candidate); err == nil {
				return found, nil
			}
		}
		return "", fmt.Errorf("no supported %s console found under %s", kind, path)
	}
	found, err := executableFile(path)
	if err != nil {
		return "", fmt.Errorf("control executable: %w", err)
	}
	return found, nil
}

func resolveADB(cfg Config) (string, error) {
	if strings.TrimSpace(cfg.ADBPath) != "" {
		found, err := executableFile(cfg.ADBPath)
		if err != nil {
			return "", fmt.Errorf("ADB executable: %w", err)
		}
		return found, nil
	}
	if cfg.ControlPath != "" {
		dir := filepath.Dir(cfg.ControlPath)
		for _, name := range []string{"adb.exe", "adb_server.exe", "adb"} {
			if found, err := executableFile(filepath.Join(dir, name)); err == nil {
				return found, nil
			}
		}
		// Newer layouts may keep ADB with an installed Android device engine.
		candidates, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), "nx_device", "*", "shell", "adb.exe"))
		for i := len(candidates) - 1; i >= 0; i-- {
			if found, err := executableFile(candidates[i]); err == nil {
				return found, nil
			}
		}
	}
	if cfg.Kind == KindADB {
		if found, err := executableFile("adb"); err == nil {
			return found, nil
		}
	}
	return "", errors.New("bundled ADB executable not found; choose adb.exe from the selected emulator installation")
}

// Discover returns only executables that actually exist. Non-Windows hosts do
// not claim to have a Windows emulator. A custom path can still be supplied.
func Discover(ctx context.Context) ([]Config, error) {
	if runtime.GOOS != "windows" {
		return []Config{}, nil
	}
	roots := []string{}
	for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LOCALAPPDATA"} {
		base := os.Getenv(env)
		if base == "" {
			continue
		}
		for _, rel := range []string{"Netease/MuMuPlayer", "Netease/MuMuPlayer-12.0", "Netease/MuMu Player 12", "Netease/MuMu", "Netease/MuMuPlayerGlobal-12.0", "leidian/LDPlayer9", "leidian/LDPlayer14", "LDPlayer/LDPlayer9", "LDPlayer/LDPlayer14", "Changzhi/LDPlayer"} {
			roots = append(roots, filepath.Join(base, filepath.FromSlash(rel)))
		}
	}
	for drive := 'C'; drive <= 'Z'; drive++ {
		base := fmt.Sprintf("%c:\\", drive)
		if _, err := os.Stat(base); err != nil {
			continue
		}
		for _, rel := range []string{"leidian/LDPlayer9", "leidian/LDPlayer14", "LDPlayer/LDPlayer9", "LDPlayer/LDPlayer14", "LDPlayer9", "LDPlayer14", "MuMuPlayer", "MuMuPlayer-12.0", "Program Files/Netease/MuMuPlayer", "Program Files/Netease/MuMuPlayer-12.0", "Program Files/Netease/MuMu Player 12", "Changzhi/LDPlayer", "Changzhi/dnplayer2"} {
			roots = append(roots, filepath.Join(base, filepath.FromSlash(rel)))
		}
	}
	registryRoots, registryErr := registryInstallRoots(ctx)
	roots = append(roots, registryRoots...)
	return discoverRoots(roots), registryErr
}

func discoverRoots(roots []string) []Config {
	result := []Config{}
	seen := map[string]bool{}
	for _, root := range roots {
		for _, kind := range []string{KindLDPlayer, KindMuMu} {
			for _, candidate := range controlCandidates(kind, root) {
				path, err := executableFile(candidate)
				if err != nil {
					continue
				}
				identity := strings.ToLower(filepath.Dir(path)) + "|" + kind
				if seen[identity] {
					break
				}
				seen[identity] = true
				cfg := Config{Kind: kind, ControlPath: path, Index: 0}
				cfg.ADBPath, _ = resolveADB(cfg)
				result = append(result, cfg)
				break
			}
		}
	}
	return result
}
