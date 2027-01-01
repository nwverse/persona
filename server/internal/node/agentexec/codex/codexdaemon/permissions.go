package codexdaemon

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"

	"github.com/nwverse/persona/server/internal/proto"
)

func (c *Remote) checkPermissionSupport(ctx context.Context, t Thread) {
	if t.parent != "" || !t.permissions.Probe(ctx, c.wire.Call, t.id) {
		return
	}
	c.mu.Lock()
	if cur, ok := c.threads[t.id]; ok && c.ready && cur.joined && !c.settingsUnsupported && cur.permissions.Revision() == t.permissions.Revision() {
		cur.permissions.Enable()
		c.threads[t.id] = cur
		c.unmanaged = true
	}
	c.mu.Unlock()
}

func (c *Remote) refreshPermissionSupport(ctx context.Context) bool {
	ok := codex.UnmanagedPermissions(ctx, c.wire.Call)
	c.mu.Lock()
	ok = ok && !c.settingsUnsupported
	changed := c.unmanaged != ok
	c.unmanaged = ok
	c.mu.Unlock()
	if changed {
		c.pool.Notify()
	}
	return ok
}

func (n *Registry) permissionEligible(id string, t Thread) bool {
	if !t.permissions.Supported() || !t.joined || t.provisional || t.parent != "" || t.archived || t.plan != nil || strings.Contains(id, "@") || t.permissions.Mode() == "" {
		return false
	}
	if n.state != nil {
		st, _ := n.state.Get(id)
		if st.DispatchReadonly() || st.Guest() != nil || st.IsSubagent() || st.IsMain() || st.Origin() == "inbox" || codex.ModeIsReadOnly(st.AppMode()) {
			return false
		}
	}
	return true
}

func (n *Registry) codexPermissionRow(s *proto.Session, t Thread, unmanaged bool) {
	if s.Capabilities == nil || !s.Capabilities.Send || s.IsSubagent || !n.permissionEligible(s.SessionID, t) {
		return
	}
	t.permissions.Project(s, unmanaged)
}

// thread/settings/update is for subsequent turns, never turn/settings/update
// or an answer to a pending request. Its empty result precedes application;
// only a fresh matching thread/settings/updated confirms the policy.
func (n *Registry) changeCodexPermission(ctx context.Context, id string, c *Remote, t Thread, mode string, settings codex.ModelChange) error {
	if !t.permissions.CanChange(mode) || !n.permissionEligible(id, t) {
		return permissionUnavailable(ctx)
	}
	assistant, guest := n.people.Participants(id)
	if assistant || guest || !c.refreshPermissionSupport(ctx) {
		return permissionUnavailable(ctx)
	}
	owner, live, ok := n.EffortThreadCtx(ctx, id)
	if !ok || owner != c || live.id != t.id || !n.permissionEligible(id, live) || live.permissions.Revision() != t.permissions.Revision() {
		return permissionUnavailable(ctx)
	}
	c.mu.Lock()
	cur, exists := c.threads[t.id]
	if !exists || !c.ready || !cur.joined || cur.plan != nil {
		c.mu.Unlock()
		return permissionUnavailable(ctx)
	}
	change, ok := cur.permissions.Begin(t.permissions, mode, settings, cur.model, cur.effort, false)
	if !ok || !change.Needed() {
		c.mu.Unlock()
		if !ok {
			return permissionUnavailable(ctx)
		}
		return nil
	}
	cur.revision++
	c.threads[t.id] = cur
	c.mu.Unlock()
	err := change.Update(ctx, c.wire.Call, t.id, c.done)
	c.mu.Lock()
	cur, exists = c.threads[t.id]
	var rejected refusedError
	refused := errors.As(err, &rejected)
	if refused && rejected.RPCCode() == -32601 {
		c.settingsUnsupported = true
		c.unmanaged = false
	}
	confirmed := cur.permissions.Finish(change, exists && c.ready && cur.joined, err, refused, cur.model, cur.effort)
	if exists {
		cur.revision++
		c.threads[t.id] = cur
	}
	c.mu.Unlock()
	defer n.Notify()
	if refused && !cur.permissions.Uncertain() {
		return codexdesktop.Refusal("codex_refused", rejected.Error())
	}
	if !confirmed {
		return settingsUnknown(ctx)
	}
	if mode == proto.ModeDefault && n.state != nil {
		n.state.ConfirmCodexDefault(id)
	}
	if !settings.Matches(cur.model, cur.effort) {
		return settingsUnknown(ctx)
	}
	return nil
}

func permissionUnavailable(ctx context.Context) error {
	return codexdesktop.Refusal(proto.CodeModesUnsupported, i18n.T(i18n.From(ctx), "rpc-errors.session_modes_unavailable"))
}
func settingsUnknown(ctx context.Context) error {
	return codexdesktop.Refusal(proto.CodeModesCodexUnconfirmed, i18n.T(i18n.From(ctx), "rpc-errors.modes_partial_failed"))
}
