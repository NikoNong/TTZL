//go:build !windows

package runtimeadapter

import (
	"context"
	"errors"
	"os/exec"
)

func hideConsole(cmd *exec.Cmd)                                  {}
func registryInstallRoots(ctx context.Context) ([]string, error) { return nil, nil }

func decodeSystemCodePage(data []byte) (string, error) {
	return "", errors.New("CLI output is not UTF-8; Windows OEM decoding is unavailable on this host (raw bytes are in command trace)")
}
