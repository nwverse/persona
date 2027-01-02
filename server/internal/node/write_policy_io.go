package node

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// writes binds the current connection's policy pull to the existing owners.
func (n *Node) writes() nodeassistant.Writes {
	if n == nil {
		return nodeassistant.Writes{}
	}
	return nodeassistant.NewWrites(n.bin, n.dir, n.home, n.memoryOwner().Dir, n.commands.Policy(), n.commandLink().Snapshot)
}

func (n *Node) writeBoundaryMain(id string) (record.View, bool) {
	if n.state == nil || id == "" {
		return record.View{}, false
	}
	st, _ := n.state.Get(n.canonicalAssistantSession(id))
	return st, nodeassistant.MainWriteSession(st, id, n.RemoteSession)
}

// writeBoundaryConfinementKey is what the process or runtime that runs session is confined to.
func (n *Node) writeBoundaryConfinementKey(ctx context.Context, session, convCwd string) string {
	var p *nodeassistant.Process
	if c, _ := ctx.Value(codexApprovalOwner{}).(*nodeassistant.CodexConn); c != nil {
		p = c.Process()
	}
	if p == nil {
		p = n.localSessionProc(session)
	}
	if p != nil {
		return n.writes().ProcessKey(p, convCwd)
	}
	if h := n.runtimes.OwnerOf(session); h != nil {
		return h.Confinement(session)
	}
	return ""
}

// fileBoundaryDecision holds the main conversation to the boundary, and one that only a protected hook vouches for.
func (n *Node) FileBoundaryDecision(ctx context.Context, session, cwd, tool string, raw json.RawMessage, explicitPaths []string) writeboundary.Decision {
	st, main := n.writeBoundaryMain(session)
	return n.writes().Check(ctx, main, st.Cwd(), cwd, tool, raw, explicitPaths, func() string {
		return n.writeBoundaryConfinementKey(ctx, session, st.Cwd())
	})
}

// hookWriteBoundary is zero when the write boundary has no say. A card that could not be asked is a refusal with the error.
func (n *Node) hookWriteBoundary(ctx context.Context, in hookwire.Input, ix proto.Interaction, raw json.RawMessage) (hooks.Decision, error) {
	d := n.FileBoundaryDecision(ctx, string(in.SessionID), in.Cwd, in.ToolName, raw, nil)
	res, handled, err := n.ResolveWriteBoundary(ctx, ix, d)
	return nodeassistant.HookWriteDecision(in.PermissionMode, d, res, handled, err)
}

func (n *Node) ResolveWriteBoundary(ctx context.Context, ix proto.Interaction, d writeboundary.Decision) (proto.Resolution, bool, error) {
	action := nodeassistant.WriteAction(d)
	if action == "" {
		return proto.Resolution{}, false, nil
	}
	n.logf("assistant_write_boundary action=%s kind=%q session=%s", action, d.Kind(), short(ix.SessionID))
	mode, _ := n.modesOf(ix.SessionID)
	return nodeassistant.ResolveWrite(ctx, ix, d, mode, n.ask)
}

func (n *Node) applyRuntimeWriteProfile(ctx context.Context, h *runtimeowner.Conn, id, cwd string, st record.View, params map[string]any) error {
	p, err := n.writes().Runtime(ctx, h.WriteSupport(), n.runtimeAssistantCwd(id, cwd, st), true, n.knownAgyDirs)
	if err != nil {
		return err
	}
	h.ApplyWriteProfile(params, id, p)
	return nil
}

func (n *Node) refreshRuntimeWriteProfiles(cfg proto.AssistantWriteBoundary, generation int64) {
	if n.state == nil || !n.runtimes.WriteProfilesConnected() {
		return
	}
	for id, stored := range n.state.MainRuntimeCwds() {
		h := n.runtimes.OwnerOf(id)
		if !h.WriteSupport().CanRefresh() {
			continue
		}
		cwd := n.runtimeAssistantCwd(id, stored, record.View{})
		params, sandboxErr := h.RefreshWriteProfile(n.writes(), cfg, generation, id, cwd, n.knownAgyDirs)
		if sandboxErr != nil {
			n.logf("main conversation %s: could not refresh Antigravity write sandbox: %v", short(id), sandboxErr)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := h.Peer().Call(ctx, "session.modes", params, nil); err != nil {
			n.logf("main conversation %s: Antigravity write policy refresh: %v", short(id), err)
		}
		cancel()
	}
}

func (n *Node) claudeWriteBoundarySettings(cwd, base string) (string, error) {
	settings := map[string]any{}
	if base != "" {
		var err error
		if settings, err = launchers.ReadSettings(base, cwd, n.home); err != nil {
			return "", fmt.Errorf("read main conversation settings for the write boundary: %w", err)
		}
	}
	out, err := n.writes().ClaudeHook(settings, launchers.MergeClaudeSettings)
	if err != nil {
		return "", err
	}
	return launchers.WriteModelSettings(n.dir, "assistant-write-boundary", out)
}
