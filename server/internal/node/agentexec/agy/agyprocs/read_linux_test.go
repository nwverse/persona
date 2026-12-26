//go:build linux

package agyprocs

import (
	"slices"
	"strings"
	"testing"
)

// A command that Antigravity left running is found by its environment, once, with what it started itself; another user's
// or one that says nothing of itself is listed as such.
func TestWriteFindsACommand(t *testing.T) {
	command := start(t, conversationEnv+strings.ToUpper(one), "sh", "-c", "sleep 60; true")
	bare := start(t, "", "env", "-i", "sleep", "60")
	eventually(t, "they are not found", func() bool {
		own, runs, err := readProcess(command.Process.Pid) // its command line is there once it runs its program
		other, otherRuns, otherErr := readProcess(bare.Process.Pid)
		l := written(t, "agy")
		return err == nil && runs && otherErr == nil && otherRuns && slices.Equal(l.Commands[one], []int64{own.at}) && slices.Contains(l.Commands[""], other.at)
	})
}
