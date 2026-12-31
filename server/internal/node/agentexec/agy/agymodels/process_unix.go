//go:build !windows

package agymodels

import (
	"os/exec"

	"github.com/nwverse/persona/server/internal/osproc"
)

func armProcessGroup(cmd *exec.Cmd) { osproc.KillGroupOnCancel(cmd) }
