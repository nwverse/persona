package push

import (
	"context"
	"maps"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/push/rules"
)

// Extension push grading layer helpers and read-only preview (docs/server/server.md "Push grading", issue #14380).
//
// The persisted singleton extension layer lives under hub_settings key hub.push_grading_layer
// (push_grading_store.go, push_grading_layer_lifecycle.go) and is resolved independently per
// manager through pushGradingEffectiveCache (push_grading_effective_cache.go):
//   - When no extension layer belongs to a push's manager, grading uses only the owner's settings.
//   - System alerts (pairing, computer joining) are never modified or held by base grading config or extension layers.
//   - Active owner attention modes (fragment, immersive, quiet) are never weakened by extension layers.
//   - Extension layer writes never read or write the owner's switch, cannot set enabled, and cannot
//     hold or silence P0.
//   - Removing the layer or disabling / uninstalling / dropping push.grading prunes hub.push_grading_layer,
//     invalidates the effective-config cache, and restores the owner's settings immediately.
//   - POST /api/v1/push/grading/preview evaluates the exact same pure decision function (evaluatePushGradingDecision)
//     as live applyPushGrading without sending, recording, or mutating any notification, dedup, intercept,
//     delivered-push, or layer state.

// previewPushGrading evaluates a notification against the owner's settings and
// the manager-scoped singleton extension layer without writing or mutating any
// push, intercept, delivered-push, dedup, or layer state. When draft is non-nil,
// it substitutes for any persisted layer for this evaluation only and is never
// stored; when dropLayer is true, any persisted layer is excluded for this
// evaluation only.
func (p *Pusher) previewPushGrading(
	ctx context.Context,
	policy Policy,
	draft *pushGradingLayer,
	dropLayer bool,
) (pushGradingPreviewResponse, error) {
	now := time.Now()
	if p != nil && p.now != nil {
		now = p.now()
	}
	attn := assistantwire.Attention{Mode: assistantwire.AttentionNormal}
	if p != nil {
		attn = p.attentionNow()
	}
	attnMode := attn.Mode
	if attnMode == "" {
		attnMode = assistantwire.AttentionNormal
	}

	var snap pushGradingSnapshot
	var supported bool
	if p != nil {
		var err error
		snap, supported, err = p.loadPushGradingSnapshotCached(ctx)
		if err != nil {
			return pushGradingPreviewResponse{}, err
		}
	}
	cfg, baseCfg, layerSource, ownerEnabled := p.resolveEffectiveFromSnapshot(snap, supported, policy.Manager, draft, dropLayer)

	var eval pushGradingEvaluation
	if p != nil {
		mgr := NormalizeManager(policy.Manager)
		p.gradingMu.Lock()
		eval = evaluatePushGradingDecision(now, cfg, baseCfg, attn, p.gradingLastAlert[mgr], policy)
		p.gradingMu.Unlock()
	} else {
		eval = evaluatePushGradingDecision(now, cfg, baseCfg, attn, nil, policy)
	}

	return pushGradingPreviewResponse{
		Allow:              eval.Allow,
		Held:               !eval.Allow,
		Action:             eval.Action,
		Reason:             eval.Reason,
		LiveReason:         eval.LiveReason,
		Hush:               eval.Hush,
		InputLevel:         eval.InputLevel,
		EffectiveLevel:     eval.EffectiveLevel,
		Source:             eval.Source,
		OwnerEnabled:       ownerEnabled,
		EffectiveGrading:   attn.Active() || cfg.Enabled,
		AttentionMode:      attnMode,
		DedupWindowSeconds: int(cfg.DedupWindow.Seconds()),
		DedupHit:           eval.DedupHit,
		LayerSource:        layerSource,
		By:                 maps.Clone(cfg.By),
	}, nil
}

type (
	pushDayStats               = DayStats
	heldPushRecord             = HeldPush
	pushGradingPreviewResponse = PreviewResponse
)

// NormalizeManager is the manager id a push's grading goes by: "" is the assistant the hub starts.
func NormalizeManager(manager string) string { return rules.NormalizeManager(manager) }

// GradingHost is what the grading routes need of the hub: who asks, whose the conversations are, and telling the apps
// and managers of a change.
type GradingHost = gradingHost

type gradingHost struct {
	Principal              func(*http.Request) Principal
	NamedManager           func(*http.Request) string
	InterceptReaderAllowed func(*http.Request) bool
	RejectOtherManager     func(http.ResponseWriter)
	OwnsRef                func(manager, machine, session string) bool
	MainConversation       func(manager, machine, session string) bool
	// SetGrading is Pusher.SetGrading with the apps and managers told.
	SetGrading       func(context.Context, bool) error
	AssistantUpdated func()
}

// GradingRoutes binds the grading routes to p's grading state and h.
func (p *Pusher) GradingRoutes(h GradingHost) GradingDeps {
	return GradingDeps{
		Principal:              h.Principal,
		NamedManager:           h.NamedManager,
		InterceptReaderAllowed: h.InterceptReaderAllowed,

		GradingEnabled: p.GradingOn,
		SetGrading:     h.SetGrading,
		HeldPushes:     func(manager string) []HeldPush { return p.heldPushesView(manager, 0) },
		DailyStats:     p.pushDailyStats,
		StatsNow:       func() time.Time { return p.now() },
		LayerNow:       p.gradingNow,
		MaxStatsAge:    heldPushMaxAge,

		OwnerStatus:        p.gradingOwnerStatus,
		ReadLayer:          p.readLayer,
		WriteLayer:         p.writeLayer,
		DeleteLayer:        p.deleteLayer,
		ClearLayer:         p.clearLayer,
		InvalidateCache:    p.invalidatePushGradingCache,
		AssistantUpdated:   h.AssistantUpdated,
		RejectOtherManager: h.RejectOtherManager,
		OwnsRef:            h.OwnsRef,
		Preview: func(ctx context.Context, in PreviewInput) (PreviewResponse, error) {
			return p.previewRequest(ctx, in, h.MainConversation)
		},
	}
}

// previewRequest translates the validated HTTP notification into the same Policy live delivery uses. The evaluator
// itself is read-only.
func (p *Pusher) previewRequest(ctx context.Context, in PreviewInput, mainConversation func(manager, machine, session string) bool) (PreviewResponse, error) {
	n := in.Notification
	kind := n.Kind
	if kind == "" {
		kind = assistantwire.NotifyPush
	}
	derived := levelFor(kind, n.Level)
	if kind == KindAlert && n.Level == "" {
		derived = assistantwire.LevelP1
	}
	done := n.Done || kind == assistantwire.NotifyDone
	asked := true
	if n.Asked != nil {
		asked = *n.Asked
	}
	mainConv := kind == assistantwire.NotifyPush && mainConversation(in.Manager, n.MachineID, n.SessionID)
	policy := Policy{
		Kind:         kind,
		Level:        derived,
		RelatedKey:   n.RelatedKey,
		TodoID:       n.TodoID,
		MachineID:    n.MachineID,
		SessionID:    n.SessionID,
		Title:        n.Title,
		Body:         n.Body,
		Manager:      in.Manager,
		Extension:    n.Extension,
		Depth:        n.Depth,
		Track:        n.Track,
		Done:         done,
		System:       n.System,
		UnverifiedP0: n.UnverifiedP0,
		DerivedLevel: n.Level == "",
		Asked:        asked,
		MainConv:     mainConv,
		GateClass:    n.GateClass,
	}
	return p.previewPushGrading(ctx, policy, in.Draft, in.DropLayer)
}
