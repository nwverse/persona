//go:build windows

package agymodels

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/nwverse/persona/server/internal/osproc"
)

func armProcessGroup(cmd *exec.Cmd) {
	osproc.KillGroupOnCancel(cmd)
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
	cmd.SysProcAttr.HideWindow = true
}
