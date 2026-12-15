package inboxrun

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"syscall"
	"time"
)

// ErrTimeout marks a command/script that exceeded its deadline.
var ErrTimeout = errors.New("execution timed out")

// Result is a bounded execution outcome. Outputs are already capped; Truncated
// says the capture hit MaxOutputBytes.
type Result struct {
	Stdout    string
	Stderr    string
	ExitCode  int
	TimedOut  bool
	Truncated bool
	Duration  time.Duration
}

// cappedBuffer keeps at most limit bytes but records whether more arrived. It
// returns nil from Write once full so the producer keeps draining (the process
// cannot block on a full pipe) without retaining unbounded output.
type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.buf.Len() >= b.limit {
		b.truncated = true
		return n, nil // drain the pipe without retaining the bytes
	}
	room := b.limit - b.buf.Len()
	if len(p) > room {
		b.truncated = true
		p = p[:room]
	}
	_, _ = b.buf.Write(p)
	return n, nil // report all bytes consumed, or io.Copy stops early and the child gets SIGPIPE
}

// RunExecutable executes an absolute path with fixed argv (no shell), a hard
// timeout and capped output. The item payload is passed on stdin when non-nil.
// It runs on the manager/host machine for the first slice; node-side execution
// is a later step documented in the issue.
func RunExecutable(ctx context.Context, path string, args []string, stdin []byte, timeout time.Duration) Result {
	if timeout <= 0 || timeout > MaxTimeoutSeconds*time.Second {
		timeout = DefaultTimeoutSecs * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, path, args...)
	// Kill the whole process group on timeout so child processes cannot linger.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var out, errOut cappedBuffer
	out.limit, errOut.limit = MaxOutputBytes, MaxOutputBytes
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	start := time.Now()
	runErr := cmd.Start()
	if runErr != nil {
		return Result{ExitCode: -1, Stderr: safeErr(runErr), Duration: time.Since(start)}
	}
	waitErr := cmd.Wait()
	duration := time.Since(start)

	res := Result{
		Stdout:    out.buf.String(),
		Stderr:    errOut.buf.String(),
		Truncated: out.truncated || errOut.truncated,
		Duration:  duration,
	}
	if runCtx.Err() == context.DeadlineExceeded {
		res.TimedOut = true
		res.ExitCode = -1
		// Best effort group kill; Wait already returned after the context kill.
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return res
	}
	if waitErr == nil {
		res.ExitCode = 0
		return res
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		res.ExitCode = exitErr.ExitCode()
		return res
	}
	res.ExitCode = -1
	res.Stderr = safeErr(waitErr)
	return res
}

func safeErr(err error) string {
	if err == nil {
		return ""
	}
	// exec errors may include the path; that is not secret. Keep it short.
	msg := err.Error()
	if len(msg) > 2048 {
		msg = msg[:2048]
	}
	return msg
}

// drainAll is a small helper retained for tests that feed an io.Reader through
// the same cap without exec.
func drainAll(r io.Reader, limit int) (string, bool) {
	var b cappedBuffer
	b.limit = limit
	_, _ = io.Copy(&b, r)
	return b.buf.String(), b.truncated
}
