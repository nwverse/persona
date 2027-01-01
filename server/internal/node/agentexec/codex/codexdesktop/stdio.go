package codexdesktop

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

const SeedWait = 30 * time.Second

// AppCall performs one metadata request on an isolated app-server. Callers never resume or run a turn in a
// desktop-owned thread: its live owner handles that through the desktop bus.
type AppCall func(method string, params any, result any) error

type serverError struct {
	Method  string
	Code    int
	Message string
}

func (e *serverError) Error() string { return fmt.Sprintf("%s: %s", e.Method, e.Message) }

// WithServer starts a short-lived metadata client in the desktop's Codex home. Calls are sequential, bounded
// by the context, and use JSON on standard input rather than a shell command line.
func WithServer(ctx context.Context, cli, home, cwd string, use func(AppCall) error) error {
	s, err := openStdio(ctx, cli, home, cwd)
	if err != nil {
		return err
	}
	defer s.Close()
	return use(func(method string, params, result any) error {
		return s.Call(ctx, method, params, result)
	})
}

// Stdio is a short-lived, initialized app-server client used by both native metadata operations and model/list.
// Requests are sequential and bounded; it never resumes a desktop-owned thread or sends its model turns.
type Stdio struct {
	ctx    context.Context
	cancel context.CancelFunc
	cmd    *exec.Cmd
	in     io.WriteCloser
	lines  *bufio.Scanner
	next   int
}

func openStdio(ctx context.Context, cli, home, dir string) (*Stdio, error) {
	return OpenStdioWithEnv(ctx, cli, home, dir, nil)
}

func OpenStdioWithEnv(ctx context.Context, cli, home, dir string, extraEnv []string) (*Stdio, error) {
	ctx, cancel := context.WithTimeout(ctx, SeedWait)
	seedEnv := codexstart.ComposeSeedEnv(seedEnv(os.Environ()), extraEnv, home)
	program, env, err := codexstart.StartProgram(cli, true, seedEnv)
	if err != nil {
		cancel()
		return nil, err
	}
	cmd := exec.CommandContext(ctx, program, "app-server")
	cmd.Dir, cmd.Env = dir, env
	cmd.Env = codexstart.WithAppNodeBin(cmd.Env, cli)
	osproc.KillGroupOnCancel(cmd)
	prepareChild(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		_ = in.Close()
		return nil, err
	}
	stopGroup := cmd.Cancel
	cmd.Cancel = sync.OnceValue(func() error {
		// A CLI launcher can fork a child that keeps both pipes open. Close our ends even if the group is gone.
		_ = in.Close()
		_ = out.Close()
		if err := stopGroup(); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	})
	if err := cmd.Start(); err != nil {
		cancel()
		_ = in.Close()
		_ = out.Close()
		return nil, err
	}
	lines := bufio.NewScanner(out)
	lines.Buffer(make([]byte, 64<<10), 64<<20)
	s := &Stdio{ctx: ctx, cancel: cancel, cmd: cmd, in: in, lines: lines}
	if err := s.Call(ctx, "initialize", struct {
		Client       map[string]string `json:"clientInfo"`
		Capabilities map[string]bool   `json:"capabilities"`
	}{
		Client:       map[string]string{"name": ClientName, "title": "Persona", "version": "1"},
		Capabilities: map[string]bool{"experimentalApi": true}, // project/* requires this capability
	}, nil); err != nil {
		s.Close()
		return nil, err
	}
	if _, err := in.Write([]byte("{\"method\":\"initialized\"}\n")); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Stdio) Close() error {
	s.cancel()
	_ = s.cmd.Cancel()
	return s.cmd.Wait()
}

// call skips notifications and other responses until this request's answer. Canceling a call ends the short exchange.
func (s *Stdio) Call(ctx context.Context, method string, params, into any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, s.cancel)
	defer stop()
	s.next++
	reply, matched, err := codexstart.Request(s.in, s.lines, s.next, method, params, into)
	if err != nil {
		return err
	}
	if matched {
		if reply.IsError() {
			return &serverError{Method: method, Code: reply.Code(), Message: reply.Message()}
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if err := s.lines.Err(); err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	return fmt.Errorf("%s: app-server closed before answering", method)
}
