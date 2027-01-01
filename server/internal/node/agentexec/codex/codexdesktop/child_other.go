//go:build !windows

package codexdesktop

import "os/exec"

func prepareChild(cmd *exec.Cmd) {}
