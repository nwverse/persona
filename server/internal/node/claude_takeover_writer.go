package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// canStopClaudeWriter reports whether this platform can signal a takeover
// writer (POSIX). The white-box takeover test reads it to skip on Windows.
const canStopClaudeWriter = runtime.GOOS == "linux" || runtime.GOOS == "darwin"

// claudeTakeoverWriter is the node name for the sink's identified writer; the
// scan, identity, stop and wait-loop behaviour lives in node/agentexec/claude.
type claudeTakeoverWriter = claude.TakeoverWriter

// takeoverWriterPort adapts the node/OS process primitives to
// claude.TakeoverWriterPort. Every call reads the current node package helper
// (including the test-overridable sleepCtx function variable).
type takeoverWriterPort struct{}

func (takeoverWriterPort) StopSupported() bool { return canStopClaudeWriter }
func (takeoverWriterPort) Alive(pid int) bool  { return osproc.Alive(pid) }
func (takeoverWriterPort) AliveMine(pid int) bool {
	return osproc.AliveMine(pid)
}

func (takeoverWriterPort) ReadProcess(path string) (claude.TakeoverProcess, error) {
	c, err := readClaudeTakeoverProcess(path)
	if err != nil {
		return claude.TakeoverProcess{}, err
	}
	return claude.NewTakeoverProcess(c.SessionID, c.Entrypoint, c.Spare, c.ParkedJobID,
		c.Kind, c.ProcStart, c.StartedAt), nil
}

func (takeoverWriterPort) StartMark(pid int) string { return procStartMark(pid) }
func (takeoverWriterPort) ProcGone(pid int, start string) bool {
	return procGone(pid, start)
}
func (takeoverWriterPort) FileStart(procStart string) string { return claudeFileStart(procStart) }
func (takeoverWriterPort) ProcessArgv(pid int) ([]string, error) {
	return processArgv(pid)
}
func (takeoverWriterPort) IsClaudeCmd(argv []string) bool { return isClaudeCmd(argv) }
func (takeoverWriterPort) SameProcess(pid int, start string) bool {
	return sameProcess(pid, start)
}
func (takeoverWriterPort) Sleep(ctx context.Context, d time.Duration) bool {
	return sleepCtx(ctx, d)
}

// claudeWriterIn reads the selected profile's registry afresh through the sink
// scan. A duplicate writer is the node's fork_only refusal.
func claudeWriterIn(id, profile string) (claudeTakeoverWriter, error) {
	writer, err := claude.ScanTakeoverWriters(id, profile, takeoverWriterPort{})
	if errors.Is(err, claude.ErrTakeoverForkOnly) {
		return writer, claudeTakeoverRefusal("fork_only")
	}
	return writer, err
}

func readClaudeTakeoverProcess(path string) (claudeProc, error) {
	var c claudeProc
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	err = json.NewDecoder(io.LimitReader(f, claudeFileMaxBytes)).Decode(&c)
	return c, err
}

func claudeWriterStartedAs(c claudeProc, start string) bool {
	return claude.WriterStartMatches(start, claudeFileStart(c.ProcStart), c.StartedAt)
}

func canStopClaudeTakeoverWriter(w claudeTakeoverWriter) bool {
	return w.CanStop(takeoverWriterPort{})
}

func goneClaudeTakeoverWriter(w claudeTakeoverWriter) bool {
	return w.Gone(takeoverWriterPort{})
}

// fillClaudeTakeoverResume carries the approved writer's launch model/mode into
// the resume plan, matching the first-non-empty composition.
func fillClaudeTakeoverResume(w claudeTakeoverWriter, r *resumed) {
	model, mode, ok := w.ResumeOverrides(takeoverWriterPort{})
	if !ok {
		return
	}
	r.execution.Model = firstNonEmpty(r.execution.Model, model)
	r.mode = firstNonEmpty(r.mode, mode)
}

// stopClaudeTakeoverWriter runs the sink stop/wait loop and maps its sentinel
// outcomes back to the node's coded takeover refusals.
func stopClaudeTakeoverWriter(w claudeTakeoverWriter, ctx context.Context, id, profile string) error {
	err := w.Stop(ctx, id, profile, takeoverWriterPort{}, takeoverExitWait)
	switch {
	case errors.Is(err, claude.ErrTakeoverForkOnly):
		return claudeTakeoverRefusal("fork_only")
	case errors.Is(err, claude.ErrTakeoverChanged):
		return claudeTakeoverRefusal("changed")
	default:
		return err
	}
}

// canStopOutsideClaudeProc reports whether an outside interactive Claude CLI
// process has verifiable process identity and can be terminated safely with
// SIGTERM without affecting its host terminal shell.
func canStopOutsideClaudeProc(c claude.BgProc) bool {
	if !canStopClaudeWriter || c.Pid() <= 1 || c.Entrypoint() != "cli" || c.Spare() || c.ParkedJobID() != "" ||
		(c.Kind() != "" && c.Kind() != "interactive") {
		return false
	}
	port := takeoverWriterPort{}
	start := port.StartMark(c.Pid())
	w := claude.NewTakeoverWriter(
		c.Pid(),
		start,
		c.Entrypoint(),
		true,
		claude.WriterStartMatches(start, port.FileStart(c.ProcStart()), c.StartedAt()),
	)
	return w.CanStop(port)
}

// closeOutsideClaudeCLI stops a live external Claude CLI process (source_kind
// claude_cli) by sending SIGTERM only to that verified Claude process, leaving
// its host shell running. It refuses other outside sources (claude_bg,
// claude_desktop) with close_not_in_terminal instead of falling through to
// idempotent closeAfterExit on an unrelated stale state record, and returns
// (false, nil) when id is not an outside Claude session so the caller can
// continue with its ordinary terminal close path.
func (n *Node) closeOutsideClaudeCLI(ctx context.Context, id string) (bool, error) {
	c, ok := n.outsideClaude(id)
	if !ok {
		return false, nil
	}
	if n.outsideSource(c) != proto.SourceClaudeTerminal {
		return true, failure("close_not_in_terminal", i18n.T(i18n.From(ctx), "rpc-errors.close_not_in_terminal"), nil)
	}
	profile := filepath.Dir(c.dir)
	if profile == "" || profile == "." {
		return true, failure("close_not_in_terminal", i18n.T(i18n.From(ctx), "rpc-errors.close_not_in_terminal"), nil)
	}
	writer, err := n.claudeTakeoverWriter(id, profile)
	if err != nil {
		return true, err
	}
	if writer.PID() == 0 {
		return true, nil
	}
	if !canStopClaudeTakeoverWriter(writer) {
		return true, failure("close_not_in_terminal", i18n.T(i18n.From(ctx), "rpc-errors.close_not_in_terminal"), nil)
	}
	if err := stopClaudeTakeoverWriter(writer, ctx, id, profile); err != nil {
		return true, err
	}
	n.readonlyRegistry().RevokeSession(id)
	return true, nil
}
