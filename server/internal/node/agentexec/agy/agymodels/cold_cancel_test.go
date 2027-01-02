package agymodels

import (
	"context"
	"os/exec"
	"testing"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestModelRunAgyFirstCancellationDeterminesOutcome(t *testing.T) {
	sh, err := exec.LookPath(testLoginShellProgram())
	if err != nil {
		t.Skip("no supported launcher shell")
	}
	for _, tc := range []struct {
		name        string
		parentFirst bool
		success     bool
		wantCode    string
	}{
		{"auth before deadline preserves answer", false, true, ""},
		{"auth before deadline reports logged out", false, false, proto.CodeModelRunLoggedOut},
		{"deadline before auth rejects answer", true, true, proto.CodeModelRunTimeout},
		{"deadline before auth reports timeout", true, false, proto.CodeModelRunTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, cancelParent := context.WithCancelCause(t.Context())
			defer cancelParent(nil)
			ctx, cancel := context.WithCancelCause(parent)
			defer cancel(nil)
			script := "echo 'Authentication required'"
			if tc.success {
				script = `echo '{"event":"result","result":{"status":"SUCCESS","response":"ok"}}'` + "\n" + script
			}
			cmd := exec.CommandContext(ctx, sh, "-c", script)
			osproc.KillGroupOnCancel(cmd)
			msysCmdLine(cmd)
			// Deliver both causes at the auth prompt, before Wait and the process-group sweep.
			onAuth := func(cause error) {
				if tc.parentFirst {
					cancelParent(context.DeadlineExceeded)
				}
				cancel(cause)
				cancelParent(context.DeadlineExceeded)
			}
			timeout := &rpc.Error{Code: proto.CodeModelRunTimeout}
			answer, _, err := newTestNode("").agyRuns().runAgyModelCommandInDetailed(ctx, onAuth, cmd, proto.ModelRunParams{Launcher: "agy"}, "", timeout)
			if context.Cause(parent) != context.DeadlineExceeded || refusalCode(err) != tc.wantCode ||
				(tc.wantCode == "" && (err != nil || answer.Text != "ok")) {
				t.Fatalf("parent=%v answer=%q code=%q (want %q) err=%v", context.Cause(parent), answer.Text, refusalCode(err), tc.wantCode, err)
			}
		})
	}
}
