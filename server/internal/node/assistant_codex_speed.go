package node

import (
	"context"
	"fmt"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func (c *codexConn) loadSpeedModels(ctx context.Context) {
	call, cancel := context.WithTimeout(ctx, nodeassistant.CodexSpeedModelListTimeout)
	defer cancel()
	models, err := readCodexModels(call, c.call)
	if err != nil {
		c.p.ownerOr(c.n).logf("assistant codex: model/list: %v", err)
		return
	}
	c.mu.Lock()
	c.models = models
	c.mu.Unlock()
}

func (c *codexConn) speedRow(s *proto.Session) {
	var procModel string
	if c.p != nil {
		c.p.mu.Lock()
		procModel = c.p.model.Model
		c.p.mu.Unlock()
	}
	c.mu.Lock()
	permissions := c.permissions
	control := permissions.Supported() && permissions.Mode() != "" && !c.closed
	serviceTier := c.serviceTier
	meta, known := c.models[nodeassistant.CodexSpeedModel(procModel, c.speedModel, s.Model)]
	c.mu.Unlock()
	if control && s.SessionID != "" && c.p != nil {
		n := c.p.ownerOr(c.n)
		st, _ := n.state.get(s.SessionID)
		if nodeassistant.CodexPermissionControlEligible(
			control, s.SessionID, c.p.guest, c.p.origin == originInbox,
			st.DispatchReadonly, st.IsSubagent, st.Guest != nil, st.Origin == originInbox,
			st.AppMode, st.IsMain, n.policy.Snapshot().Config().WriteBoundary.IsZero(),
		) {
			if s.Capabilities == nil {
				s.Capabilities = &proto.SessionCapabilities{Read: true, Send: true, Interrupt: true, Approve: true}
			}
			permissions.Project(s, true)
		}
	}
	nodeassistant.ProjectCodexSpeedRow(s, serviceTier, meta.tiers, meta.levels, known)
}

func (c *codexConn) setSpeed(ctx context.Context, tier string) error {
	var procModel, sessionID string
	if c.p != nil {
		c.p.mu.Lock()
		procModel = c.p.model.Model
		sessionID = c.p.id
		c.p.mu.Unlock()
	}
	c.mu.Lock()
	thread, revision := c.threadID, c.serviceTierRevision
	model := nodeassistant.CodexSpeedModel(procModel, c.speedModel, "")
	tiers := c.models[model].tiers
	c.mu.Unlock()
	if model == "" && sessionID != "" {
		if owner := c.p.ownerOr(c.n); owner != nil {
			if metaModel := owner.metaOf(sessionID).model; metaModel != "" {
				c.mu.Lock()
				thread, revision = c.threadID, c.serviceTierRevision
				tiers = c.models[metaModel].tiers
				c.mu.Unlock()
			}
		}
	}
	native, err := nodeassistant.ResolveCodexSpeedUpdate(thread, tiers, tier)
	if err != nil {
		return err
	}
	call, cancel := context.WithTimeout(ctx, codexEffortTimeout)
	defer cancel()
	if err := c.call(call, "thread/settings/update", nodeassistant.CodexSpeedUpdateParams(thread, native), nil); err != nil {
		return fmt.Errorf("couldn't change Codex speed: %w", err)
	}
	c.mu.Lock()
	if nodeassistant.ShouldCommitCodexServiceTier(c.serviceTierRevision, revision) {
		c.serviceTier = tier
		c.serviceTierRevision++
	}
	c.mu.Unlock()
	c.p.ownerOr(c.n).notifyCodex()
	return nil
}
