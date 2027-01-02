//go:build windows

package readonlyreport

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unsafe"

	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"golang.org/x/sys/windows"
)

// A seam for testing unknown restricted tokens without modifying OS accounts.
var RestrictedSIDs = PeerRestrictedSIDs

func RefreshSocket[B any](ctx context.Context, owner SocketOwner[B], path string, source DefaultHome, pool *codexdaemon.Registry, logger *log.Logger) {
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		var last *B
		granted := map[string]string{}
		for ctx.Err() == nil {
			binding := owner.Binding(path)
			if binding != last {
				clear(granted)
				last = binding
			}
			if binding != nil {
				refreshGrants(ctx, owner, binding, granted, socketHomes(source, pool), logger)
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
}

func refreshGrants[B any](ctx context.Context, owner SocketOwner[B], binding *B, granted map[string]string, homes []string, logger *log.Logger) {
	for _, home := range homes {
		sid, err := CodexSID(home)
		if err != nil || granted[home] == sid.String() {
			continue
		}
		err = owner.WithBinding(ctx, binding, func(path string) error { return AllowReadonlyCodexSocket(path, home) })
		switch {
		case err == nil:
			granted[home] = sid.String()
		case errors.Is(err, net.ErrClosed), ctx.Err() != nil:
			return
		case !errors.Is(err, link.ErrLocked) && logger != nil:
			logger.Printf("read-only Codex socket capability: %v", err)
		}
	}
}

// Inspect local homes associated with current panes, excluding historical and
// network inventories. This work never runs on the node startup path.
func socketHomes(source DefaultHome, pool *codexdaemon.Registry) []string {
	homes := []string{source.DefaultHome()}
	if r := pool; r != nil {
		for _, home := range r.BoundHomes() {
			if len(homes) == 16 {
				break
			}
			if !slices.Contains(homes, home) {
				homes = append(homes, home)
			}
		}
	}
	return slices.DeleteFunc(homes, func(home string) bool { return !filepath.IsAbs(home) || strings.HasPrefix(home, `\\`) })
}

// Inspect the OS token before interpreting HTTP, hooks, tunnels or node commands.
func RestrictSocket(ctx context.Context, c net.Conn, serve func(context.Context, net.Conn)) bool {
	restricted, err := SocketRestricted(c)
	if err != nil {
		return true
	}
	if restricted {
		serve(ctx, c)
		return true
	}
	return false
}

func SocketRestricted(c net.Conn) (bool, error) {
	pid, err := peer.SocketPeerPID(c)
	if err != nil {
		return false, err
	}
	sids, err := RestrictedSIDs(pid)
	if err != nil {
		return false, err
	}
	// An old socket ACL can outlive the capability inventory across exec or a
	// home change. Unknown restricted tokens must never reach the full protocol.
	return len(sids) > 0, nil
}

func SubmitPlatform(ctx context.Context, c net.Conn, req nodeclient.Request, processes func() Processes, workers Workers) (proto.ToolResult, bool) {
	pid, err := peer.SocketPeerPID(c)
	if err != nil {
		return nodeclient.ReportRefused(), true
	}
	session, pane, thread := processes().Binding(pid, req)
	if session == "" {
		return nodeclient.ReportRefused(), true
	}
	return workers.AcceptWorkerReport(ctx, session, pane, thread, req.OpID, req.Args), true
}

// PeerRestrictedSIDs reads the peer's primary token, never request metadata or
// process environment. A failed query cannot grant the general node protocol.
func PeerRestrictedSIDs(pid int) ([]string, error) {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(p)
	var token windows.Token
	if err := windows.OpenProcessToken(p, windows.TOKEN_QUERY, &token); err != nil {
		return nil, err
	}
	defer token.Close()
	var size uint32
	err = windows.GetTokenInformation(token, windows.TokenRestrictedSids, nil, 0, &size)
	if err != windows.ERROR_INSUFFICIENT_BUFFER || size == 0 || size > 64<<10 {
		return nil, fmt.Errorf("restricted token size: %v", err)
	}
	buf := make([]byte, size)
	if err := windows.GetTokenInformation(token, windows.TokenRestrictedSids, &buf[0], size, &size); err != nil {
		return nil, err
	}
	groups := (*windows.Tokengroups)(unsafe.Pointer(&buf[0]))
	var sids []string
	for _, group := range groups.AllGroups() {
		sids = append(sids, group.Sid.String())
	}
	runtime.KeepAlive(buf)
	return sids, nil
}
