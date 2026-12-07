//go:build windows

package bundledruntime

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// Lunaria's Windows CDP transport is implemented, but its automatic browser
// discovery only contains Unix paths. Windows 10/11 normally includes Edge.
// Reuse that browser for Android WebViews; do not install another application.
func hostEnvironment(environment []string) []string {
	for _, entry := range environment {
		key, value, _ := strings.Cut(entry, "=")
		if strings.EqualFold(key, "LUNARIA_WEB_BROWSER") && value != "" {
			return environment
		}
	}
	for _, variable := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
		root := os.Getenv(variable)
		if root == "" {
			continue
		}
		path := filepath.Join(root, "Microsoft", "Edge", "Application", "msedge.exe")
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return append(environment, "LUNARIA_WEB_BROWSER="+path)
		}
	}
	return environment
}

func configureProcess(cmd *exec.Cmd) {
	// CREATE_NO_WINDOW affects the console only; SW_HIDE/HideWindow would also
	// risk hiding the runtime's actual GLFW GUI, so those flags are not used.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
}
