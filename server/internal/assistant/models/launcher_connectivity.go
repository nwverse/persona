package models

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"syscall"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// IsLauncherQueryReconnecting reports whether an error from querying a node's
// launcher catalog or model list reflects a transient node disconnect,
// reconnection, offline state, upstream 502 / connection-closed failure, or
// timeout — rather than an authoritative answer that a launcher was deleted.
func IsLauncherQueryReconnecting(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, apierr.ErrReconnecting) || errors.Is(err, rpc.ErrSuspended) ||
		errors.Is(err, apierr.ErrOffline) || errors.Is(err, rpc.ErrClosed) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) || errors.Is(err, io.ErrShortWrite) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case devicewire.CodeNodeReconnecting,
			devicewire.CodeNodeClosed,
			devicewire.CodeMachineOffline,
			devicewire.CodeDeadline,
			"node_unreachable",
			"timeout",
			"deadline",
			"node_restarting",
			"assistant_offline",
			"bad_gateway":
			return true
		case "", "internal":
			// Fall through to inspect transport/upstream failure markers in the message.
		default:
			return false
		}
	}
	return launcherQueryReconnectMessage(err.Error())
}

func launcherQueryReconnectMessage(raw string) bool {
	msg := strings.ToLower(strings.TrimSpace(raw))
	if msg == "" {
		return false
	}
	for _, needle := range []string{
		"bad gateway",
		"connection closed",
		"connection reset",
		"broken pipe",
		"use of closed network connection",
		"node offline",
		"machine offline",
		"computer is offline",
		"node_reconnecting",
		"reconnecting",
		"deadline exceeded",
		"i/o timeout",
		"timed out",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	if strings.Contains(msg, "502") {
		if msg == "502" ||
			strings.Contains(msg, "http 502") ||
			strings.Contains(msg, "status 502") ||
			strings.Contains(msg, "upstream 502") ||
			strings.Contains(msg, "502 ") ||
			strings.Contains(msg, ": 502") {
			return true
		}
	}
	return false
}

// ReconnectingLauncherError normalizes a transient launcher-lookup connectivity
// failure into a retryable 503 node_reconnecting RPC error with delivered=none.
func ReconnectingLauncherError(err error) error {
	if err == nil {
		return nil
	}
	return &rpc.Error{
		Code:    devicewire.CodeNodeReconnecting,
		Message: apierr.ErrReconnecting.Error(),
		Data:    json.RawMessage(`{"delivered":"none","retryable":true}`),
	}
}

// ReconnectingLauncherErrorOn attaches machineName (when non-empty) so apierr
// produces the computer-specific localized reconnecting message.
func ReconnectingLauncherErrorOn(machineName string, err error) error {
	base := ReconnectingLauncherError(err)
	if base == nil || strings.TrimSpace(machineName) == "" {
		return base
	}
	return apierr.OnMachine(base, machineName)
}
