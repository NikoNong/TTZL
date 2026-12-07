package bundledruntime

import (
	"debug/elf"
	"debug/pe"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

type Info struct {
	BundleDir  string `json:"bundleDir"`
	Executable string `json:"executable"`
	RuntimeDir string `json:"runtimeDir"`
	Platform   string `json:"platform"`
	Arch       string `json:"arch"`
	// Ready means required bundle files passed static checks. It does not
	// assert graphics support, a successful game launch or game compatibility.
	Ready   bool     `json:"ready"`
	Missing []string `json:"missing,omitempty"`
}

var linuxShims = []string{"libpthread.so", "libdl.so", "libc.so", "libandroid.so", "liblog.so", "libEGL.so", "libOpenSLES.so", "libjvm.so", "libm.so", "libz.so", "libmediandk.so", "libGLESv3.so"}

// Inspect performs local file and binary-format checks only. It never executes
// the runtime, searches PATH/registry, uses ADB, or downloads dependencies.
func Inspect(bundleDir string) (Info, error) {
	info := Info{Platform: runtime.GOOS, Arch: runtime.GOARCH}
	if strings.TrimSpace(bundleDir) == "" {
		return info, errors.New("bundled runtime directory is required")
	}
	if runtime.GOARCH != "amd64" || (runtime.GOOS != "windows" && runtime.GOOS != "linux") {
		return info, fmt.Errorf("bundled runtime supports Windows/Linux amd64; host is %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	abs, err := filepath.Abs(bundleDir)
	if err != nil {
		return info, err
	}
	info.BundleDir = abs
	info.RuntimeDir = filepath.Join(abs, "runtime")
	name := "lunaria"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	info.Executable = filepath.Join(abs, name)
	if err := regularFile(info.Executable); err != nil {
		info.Missing = append(info.Missing, name)
		return info, fmt.Errorf("bundled runtime executable unavailable: %w", err)
	}
	if runtime.GOOS == "windows" {
		info.Missing, err = checkWindowsBundle(abs, name)
		if err != nil {
			return info, err
		}
		for _, name := range []string{"libc-pure.so", "libm.so", "libz.so", "liblunaria_guest.so"} {
			relative := filepath.Join("syslib-arm64", name)
			path := filepath.Join(abs, relative)
			if err := regularFile(path); err != nil {
				info.Missing = append(info.Missing, relative)
				continue
			}
			guest, err := elf.Open(path)
			if err != nil {
				return info, fmt.Errorf("invalid ARM64 runtime library %s: %w", name, err)
			}
			valid := guest.Class == elf.ELFCLASS64 && guest.Machine == elf.EM_AARCH64 && guest.Data == elf.ELFDATA2LSB
			guest.Close()
			if !valid {
				return info, fmt.Errorf("runtime library %s is not ARM64", name)
			}
		}
	} else {
		if err := checkELF(info.Executable); err != nil {
			return info, err
		}
		stat, err := os.Stat(info.Executable)
		if err != nil {
			return info, err
		}
		if stat.Mode().Perm()&0111 == 0 {
			return info, errors.New("bundled Lunaria is not executable")
		}
		for _, shim := range linuxShims {
			path := filepath.Join(info.RuntimeDir, shim)
			if err := regularFile(path); err != nil {
				info.Missing = append(info.Missing, "runtime/"+shim)
				continue
			}
			if err := checkELF(path); err != nil {
				return info, err
			}
		}
	}
	if len(info.Missing) > 0 {
		sort.Strings(info.Missing)
		return info, fmt.Errorf("bundled runtime files missing: %s", strings.Join(info.Missing, ", "))
	}
	info.Ready = true
	return info, nil
}

func regularFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("expected nonempty regular file: %s", path)
	}
	return nil
}

func checkELF(path string) error {
	f, err := elf.Open(path)
	if err != nil {
		return fmt.Errorf("invalid Linux runtime binary %s: %w", filepath.Base(path), err)
	}
	defer f.Close()
	if f.Class != elf.ELFCLASS64 || f.Machine != elf.EM_X86_64 {
		return fmt.Errorf("runtime binary %s is not Linux x86-64 ELF", filepath.Base(path))
	}
	return nil
}

// Windows system-component names follow upstream scripts/bundle-windows.py.
// Every other import must resolve beside lunaria.exe; no registry/PATH lookup.
var windowsSystemDLLs = func() map[string]bool {
	result := make(map[string]bool)
	for _, name := range strings.Fields(`advapi32.dll avrt.dll bcrypt.dll cabinet.dll cfgmgr32.dll comctl32.dll comdlg32.dll crypt32.dll cryptbase.dll d3d9.dll d3d11.dll d3d12.dll dcomp.dll dbghelp.dll dnsapi.dll dsound.dll dwmapi.dll dxgi.dll gdi32.dll hid.dll imm32.dll iphlpapi.dll kernel32.dll kernelbase.dll mf.dll mfplat.dll mfreadwrite.dll mfuuid.dll mmdevapi.dll mpr.dll msimg32.dll msvcrt.dll ncrypt.dll normaliz.dll ntdll.dll ole32.dll oleaut32.dll opengl32.dll powrprof.dll propsys.dll psapi.dll rpcrt4.dll secur32.dll setupapi.dll shcore.dll shell32.dll shlwapi.dll ucrtbase.dll user32.dll userenv.dll usp10.dll uxtheme.dll version.dll winhttp.dll wininet.dll winmm.dll winspool.drv wintrust.dll wldap32.dll ws2_32.dll wtsapi32.dll`) {
		result[name] = true
	}
	return result
}()

func checkWindowsBundle(dir, executable string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	index := make(map[string]string)
	for _, entry := range entries {
		index[strings.ToLower(entry.Name())] = entry.Name()
	}
	seen := make(map[string]bool)
	missing := make(map[string]bool)
	queue := []string{executable}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		if len(seen) > 256 {
			return nil, errors.New("runtime DLL dependency count exceeds 256")
		}
		actual, ok := index[key]
		if !ok {
			missing[name] = true
			continue
		}
		path := filepath.Join(dir, actual)
		if err := regularFile(path); err != nil {
			return nil, err
		}
		binary, err := pe.Open(path)
		if err != nil {
			return nil, fmt.Errorf("invalid Windows runtime binary %s: %w", name, err)
		}
		if binary.Machine != pe.IMAGE_FILE_MACHINE_AMD64 {
			binary.Close()
			return nil, fmt.Errorf("runtime binary %s is not Windows x86-64 PE", name)
		}
		imports, err := binary.ImportedLibraries()
		binary.Close()
		if err != nil {
			return nil, fmt.Errorf("read DLL imports for %s: %w", name, err)
		}
		for _, dependency := range imports {
			key := strings.ToLower(dependency)
			if windowsSystemDLLs[key] || strings.HasPrefix(key, "api-ms-win-") || strings.HasPrefix(key, "ext-ms-win-") {
				continue
			}
			if filepath.Base(dependency) != dependency || strings.ContainsAny(dependency, `/\:`) || strings.Contains(dependency, "..") {
				return nil, errors.New("runtime binary contains an unsafe DLL import path")
			}
			queue = append(queue, dependency)
		}
	}
	var names []string
	for name := range missing {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}
