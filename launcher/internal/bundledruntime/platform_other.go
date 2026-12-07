//go:build !windows

package bundledruntime

import "os/exec"

func hostEnvironment(environment []string) []string { return environment }

func configureProcess(cmd *exec.Cmd) {}
