package node

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"runtime"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// handleLarkCLIReadonlyCheck has no session authority and never asks for approval.
func (n *Node) handleLarkCLIReadonlyCheck(ctx context.Context, c net.Conn, req sockRequest) nodeproto.CLIApproval {
	refuse := func(key string) nodeproto.CLIApproval {
		return nodeproto.CLIApproval{Reason: i18n.T(i18n.Resolve(req.Locale).Or(i18n.Default), key)}
	}
	var in nodeproto.CLIInvocation
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		if pid, err := hookPeerPID(c); err != nil || pid <= 0 {
			return refuse("node-larkgate.runtime_denied")
		}
	}
	if req.Guest || !n.localOwner(ctx, c) ||
		len(req.Input) > 1<<20 || json.Unmarshal(req.Input, &in) != nil || !filepath.IsAbs(in.Cwd) {
		return refuse("node-larkgate.runtime_denied")
	}
	if guest, _, _, _, _ := n.guests(nil).Resolve(req.SessionID, in.Cwd); guest {
		return refuse("node-larkgate.runtime_denied")
	}
	reply := n.commandLink().ProveReadonlyCLI(ctx, in, n.commands.Lookup(larkShellOutput))
	if reply.Reason != "" {
		return refuse(reply.Reason)
	}
	return reply
}

// ApproveLarkCLI uses the lease's session and latched space/remote context.
// Cwd can make restrictions stricter, never clear them. Execution stays in the shim.
func (n *Node) ApproveLarkCLI(w http.ResponseWriter, r *http.Request, session string, space, remote bool) {
	var in nodeproto.CLIInvocation
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if decoder.Decode(&in) != nil || decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid CLI arguments", http.StatusBadRequest)
		return
	}
	reply := n.commandGate().ApproveCLI(r.Context(), session, space, remote, in, r.Header.Get("X-Persona-Outbound-Action-ID"))
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(reply)
}
