package memoryhost

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type standingEvidenceKey struct{}

func WithStandingEvidence(ctx context.Context, grants map[string][]string) context.Context {
	return context.WithValue(ctx, standingEvidenceKey{}, grants)
}

func (h *Service) StandingProjects() ([]string, bool) {
	g, ok := h.retainGrant()
	if !ok || !g.binding.ShareQuery {
		return nil, false
	}
	p, epoch := h.sources.registry.SnapshotExactWithSettingsEpoch(g.binding.Extension)
	if p == nil || epoch != g.epoch || p.Manifest == nil || !slices.ContainsFunc(p.Manifest.MemorySources(), func(s extension.MemorySourceItem) bool {
		return s.ID == g.binding.Contribution && slices.Contains(s.Methods, "experimental_standing")
	}) {
		return nil, false
	}
	var opt struct {
		Enabled  bool   `json:"standing_pages"`
		Projects string `json:"standing_projects"`
	}
	if json.Unmarshal(p.Record.Config, &opt) != nil || !opt.Enabled {
		return nil, false
	}
	return strings.Split(opt.Projects, ","), true
}

func (h *Service) MaintainStanding(ctx context.Context, consumer kbwire.EventConsumer, evidence map[string][]string) error {
	g, ok := h.retainGrant()
	if !ok || g.consumer != consumer || !g.binding.ShareQuery {
		return ErrReadNotGranted
	}
	if _, ok := h.StandingProjects(); !ok {
		return ErrReadNotGranted
	}
	return h.dispatchWrite(ctx, g, kbwire.DurableEvent{}, kbwire.RetainMaterial{}, nil, evidence)
}
