package models

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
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
			devicewire.CodeNoDevice,
			devicewire.CodeDeadline,
			"node_unreachable",
			"timeout",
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

// IsLauncherQueryTimeout reports whether err is a timeout or deadline error
// (Go deadline/net timeout, or coded RPC timeout/deadline).
func IsLauncherQueryTimeout(err error) bool {
	if err == nil {
		return false
	}
	if apierr.NodeCode(err) == "timeout" {
		return true
	}
	var re *rpc.Error
	return errors.As(err, &re) && (re.Code == "timeout" || re.Code == devicewire.CodeDeadline)
}

// IsReconnectingRPCError reports whether err is a coded node_reconnecting RPC error.
func IsReconnectingRPCError(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == devicewire.CodeNodeReconnecting
}

// PassThroughPickError reports whether err should be passed through directly via
// apierr.Call (either a coded stored-pick refusal or a transient 503 node_reconnecting).
func PassThroughPickError(err error) bool {
	return StoredPickRefused(err) || IsReconnectingRPCError(err)
}

// HandleCarriedPickRefusal resolves a ModelPickRefusal error on a carried main-chat
// pick: transient node_reconnecting retains the carried pick for retry and passes
// through as 503, while permanent refusals invoke drop and wrap uncoded errors as 400.
func HandleCarriedPickRefusal(err error, drop func()) error {
	if IsReconnectingRPCError(err) {
		return err
	}
	if drop != nil {
		drop()
	}
	if !StoredPickRefused(err) {
		return RefusePick(http.StatusBadRequest, err)
	}
	return err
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
			strings.HasPrefix(msg, "502:") ||
			strings.Contains(msg, "http 502") ||
			strings.Contains(msg, "http/1.1 502") ||
			strings.Contains(msg, "http/2 502") ||
			strings.Contains(msg, "status 502") ||
			strings.Contains(msg, "status=502") ||
			strings.Contains(msg, "upstream 502") ||
			strings.Contains(msg, "gateway 502") ||
			strings.Contains(msg, ": 502") {
			return true
		}
	}
	return false
}

// ReconnectingLauncherError normalizes a transient launcher-lookup connectivity
// failure into a retryable 503 node_reconnecting RPC error with delivered=none.
func ReconnectingLauncherError(err error) error {
	return ReconnectingLauncherErrorOn("", err)
}

// ReconnectingLauncherErrorOn attaches machineName (when non-empty) directly
// into rpc.Error.Data so apierr emits the computer-specific localized
// reconnecting user_message without adding node_reconnecting to hubWords.
func ReconnectingLauncherErrorOn(machineName string, err error) error {
	if err == nil {
		return nil
	}
	payload := map[string]any{"delivered": "none", "retryable": true}
	if name := strings.TrimSpace(machineName); name != "" {
		payload["machine_name"] = name
	}
	data, _ := json.Marshal(payload)
	return &rpc.Error{
		Code:    devicewire.CodeNodeReconnecting,
		Message: apierr.ErrReconnecting.Error(),
		Data:    data,
	}
}

func isReconnectingLauncherSync(s LauncherSync) bool {
	return s.State == "offline" || (s.Error != "" && IsLauncherQueryReconnecting(errors.New(s.Error)))
}

// reconnectingLauncherMachine reports whether any machine is currently offline
// or has an offline/reconnecting launcher sync state. When exactly one machine
// matches, its display name is returned; otherwise an empty name is returned so
// apierr uses the generic computer-reconnecting copy.
func (c *Component) reconnectingLauncherMachine(ctx context.Context) (string, bool) {
	seen := map[string]string{}
	for _, d := range c.host.DeviceList(ctx) {
		if !d.Online {
			seen[d.ID] = textfmt.FirstNonEmpty(d.Name, d.ID)
		}
	}
	c.models.ZshrcMu.Lock()
	for id, st := range c.models.ZshrcSync {
		if isReconnectingLauncherSync(st) {
			if _, ok := seen[id]; !ok {
				seen[id] = textfmt.FirstNonEmpty(st.Name, id)
			}
		}
	}
	c.models.ZshrcMu.Unlock()
	if len(seen) == 0 {
		return "", false
	}
	if len(seen) == 1 {
		for _, label := range seen {
			return label, true
		}
	}
	return "", true
}
