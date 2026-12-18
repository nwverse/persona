package runtimerelay

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
)

// Environment and endpoint names the node and the extension program agree on.
const (
	// SocketEnv carries the per-plugin relay endpoint (Unix path or Windows pipe).
	SocketEnv = "PERSONA_RUNTIME_SOCKET"
	// TicketEnv carries the short-lived run ticket presented in runtime.hello.
	TicketEnv = "PERSONA_RUNTIME_TICKET"
	// SocketName is the relay endpoint inside the plugin run directory.
	SocketName = "runtime.sock"
)

// StartForPlugin starts the standard per-plugin relay at <runDir>/runtime.sock,
// dialing the node RuntimeHost endpoint on demand for every connection. An
// empty targetPath means the host is not ready and is a deterministic error.
// The returned environment entries are appended to the program's env.
func StartForPlugin(extID, installID string, revision int64, runDir, targetPath string) (*Relay, []string, error) {
	if targetPath == "" {
		return nil, nil, fmt.Errorf("runtimerelay: runtime host endpoint is not ready for %s", extID)
	}
	sock := filepath.Join(runDir, SocketName)
	cfg := NewConfig(extID, installID, sock, revision, func(ctx context.Context) (net.Conn, error) {
		return DialEndpoint(ctx, targetPath)
	})
	r, ticket, err := Start(cfg)
	if err != nil {
		return nil, nil, err
	}
	return r, []string{SocketEnv + "=" + sock, TicketEnv + "=" + ticket}, nil
}

// CheckTicket verifies a hello-presented ticket against the active run grant.
// An empty token is accepted: direct built-in/daemon connections and
// ticket-less extension runs use the ext-namespace identity fallback instead.
func CheckTicket(token string) error {
	if token == "" {
		return nil
	}
	_, err := DefaultAuthority.Verify(token)
	return err
}
