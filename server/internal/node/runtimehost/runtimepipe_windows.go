//go:build windows

package runtimehost

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/acceptloop"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/tailscale/go-winio"
	"golang.org/x/sys/windows"
)

const (
	runtimePipePrefix       = `\\.\pipe\persona-runtime-`
	runtimePipeCloseTimeout = 5 * time.Second
)

const (
	runtimePipeHandoverRetryWindow   = 3 * time.Second
	runtimePipeHandoverRetryInterval = 50 * time.Millisecond
)

// PipeName returns the Windows named pipe path this Host listens on, or "" when inactive.
func (rh *Host) PipeName() string {
	if rh == nil {
		return ""
	}
	return rh.pipe
}

// WaitClosed blocks until all Host background listener goroutines (including the Windows
// named pipe listener and active pipe handlers) have exited after ctx cancellation, bounded by
// runtimePipeCloseTimeout so a stuck companion pipe client can never hang a Spawn exit (code 75).
func (rh *Host) WaitClosed() {
	if rh == nil {
		return
	}
	wait := cmp.Or(rh.closeWait, runtimePipeCloseTimeout)
	done := make(chan struct{})
	go func() {
		rh.WaitDone()
		close(done)
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		if rh.logger != nil {
			rh.logger.Printf("runtime pipe: timed out after %s waiting for background handlers to exit; continuing shutdown", wait)
		}
	}
}

// SetHandoverPipe configures a one-shot handed-over named pipe path for rh to reclaim when the host
// starts after a Windows Spawn handover. Invalid names are ignored so fresh random naming is used.
func (rh *Host) SetHandoverPipe(name string) {
	if rh == nil || !agy.ValidRuntimePipeName(name) {
		return
	}
	rh.mu.Lock()
	rh.handoverPipe = name
	rh.mu.Unlock()
}

func (rh *Host) takeHandoverPipe() string {
	rh.mu.Lock()
	defer rh.mu.Unlock()
	name := rh.handoverPipe
	rh.handoverPipe = ""
	return name
}

// listenPipe also serves runtimes on a named pipe. Node.js on Windows dials a path as a named pipe and cannot reach
// the Unix socket at rh.path (connect EACCES), so a companion the node starts (agybridge.go, opencodebridge.go,
// paseobridge.go) never connected and its launcher stayed the plain CLI's. Runtimes are told the pipe (dialPath).
//
// The name is random for each fresh run and published to this account only after the node owns the pipe:
// another account cannot create it first and wait for a runtime to dial it. Across a Windows Spawn handover, the new
// node may reclaim the previous node's private pipe name (read from the protected handover directory) once the old
// process closes its handle, using go-winio's FILE_FLAG_FIRST_PIPE_INSTANCE so a squatted pipe is never joined. Only
// this account may open it or add an instance, remote clients are refused (go-winio sets PIPE_REJECT_REMOTE_CLIENTS),
// and the handles are not inheritable, so no process the node starts keeps a connection open (#7765). The other end's
// process is identified by peerPID (GetNamedPipeClientProcessId). Without the pipe, runtimes are told the socket.
func (rh *Host) listenPipe(ctx context.Context) {
	sd, err := currentUserOnlySDDL()
	if err != nil {
		rh.logger.Printf("runtime pipe: %v; runtimes on Node.js cannot connect", err)
		return
	}
	var (
		name string
		ln   net.Listener
	)
	if handed := rh.takeHandoverPipe(); agy.ValidRuntimePipeName(handed) {
		ln, err = listenPipeWithRetry(ctx, handed, sd, runtimePipeHandoverRetryWindow, runtimePipeHandoverRetryInterval)
		if err == nil {
			name = handed
		} else {
			rh.logger.Printf("runtime pipe handover reclaim %s failed (%v); allocating fresh pipe", handed, err)
		}
	}
	if ln == nil {
		name, err = runtimePipeName()
		if err != nil {
			rh.logger.Printf("runtime pipe: %v; runtimes on Node.js cannot connect", err)
			return
		}
		ln, err = winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: sd})
		if err != nil {
			rh.logger.Printf("runtime pipe: %v; runtimes on Node.js cannot connect", err)
			return
		}
	}
	rh.pipe = name
	endpoint := filepath.Join(filepath.Dir(rh.path), "runtime.pipe")
	if err := publishRuntimePipe(endpoint, name); err != nil {
		rh.logger.Printf("runtime pipe discovery %s: %v", endpoint, err)
	} else {
		rh.pipePublished = true
	}
	rh.bgWG.Add(2)
	go func() {
		defer rh.bgWG.Done()
		<-ctx.Done()
		if err := clearRuntimePipe(endpoint, name); err != nil {
			rh.logger.Printf("runtime pipe discovery cleanup %s: %v", endpoint, err)
		}
		_ = ln.Close()
	}()
	go func() {
		defer rh.bgWG.Done()
		acceptloop.Run(ctx, ln, rh.logger.Printf, func(c net.Conn) {
			rh.Accept(ctx, c)
		})
	}()
}

// listenPipeWithRetry waits briefly for an exiting node's Windows kernel pipe handle to release
// before reclaiming name exclusively via winio.ListenPipe (FILE_FLAG_FIRST_PIPE_INSTANCE).
func listenPipeWithRetry(ctx context.Context, name, sd string, window, interval time.Duration) (net.Listener, error) {
	cfg := &winio.PipeConfig{SecurityDescriptor: sd}
	deadline := time.Now().Add(window)
	for {
		ln, err := winio.ListenPipe(name, cfg)
		if err == nil {
			return ln, nil
		}
		retryable := errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_PIPE_BUSY)
		if !retryable || !time.Now().Before(deadline) {
			return nil, err
		}
		t := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}

// runtimePipeName is a fresh pipe name: \\.\pipe\persona-runtime- and 16 random hex digits.
func runtimePipeName() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("pipe name: %w", err)
	}
	return runtimePipePrefix + hex.EncodeToString(b), nil
}

// currentUserOnlySDDL is a protected DACL that gives this process's account, and nobody else, full access.
func currentUserOnlySDDL() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("current user: %w", err)
	}
	return "D:P(A;;GA;;;" + u.User.Sid.String() + ")", nil
}
