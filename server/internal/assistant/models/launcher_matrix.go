package models

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The harness × model matrix of a gateway (docs/integrations/launchers.md "The matrix"): a row a harness, a column a
// model, and in each cell whether that harness runs that model there. The hub judges every cell; one it can't judge is
// unknown, never ready.

// GatewayModel is one column.
type GatewayModel struct {
	// ID tells columns apart; what a cell picks is its own Model.
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// Uses are the requests Agents made with the model on every computer in the last ModelUseDays days, whatever they
	// reached it through; nil: not known.
	Uses *int64 `json:"uses,omitempty"`
	// AAIndex is the model's Artificial Analysis Intelligence Index; nil: no figure. The hub has no source for it yet,
	// so it is always nil: a missing figure is said, never estimated.
	AAIndex *float64 `json:"aa_index,omitempty"`
}

// HarnessCell is one harness with one model.
type HarnessCell struct {
	State HarnessState `json:"state"` // ready, unavailable or unknown
	// Model is the id a pick sends to this harness.
	Model string `json:"model"`
	// Reason is, unless ready, why, in the request's language.
	Reason string `json:"reason,omitempty"`
}

// ModelUseDays is how far back GatewayModel.Uses counts.
const ModelUseDays = 30

const modelUsesFresh = 10 * time.Minute

// modelUsesBook keeps the last count: a picker opens often and the order of its columns need not be to the minute.
type modelUsesBook struct {
	mu   sync.Mutex
	uses map[string]int64
	at   time.Time
}

// matrixKey is the column a model id belongs to: without a vendor prefix, a "[1m]" marker, a date or a level suffix.
func matrixKey(id string) string {
	key := catalogGenerationKey(id)
	if base, _, ok := SplitEffortSuffix(key); ok {
		return base
	}
	return key
}

// modelUses are the requests of the last ModelUseDays days by column; nil when they can't be read.
func (c *Component) modelUses(ctx context.Context) map[string]int64 {
	st, ok := c.host.Store().(interface {
		UsageSpans(context.Context, []time.Time, db.UsageBy) ([]db.UsageSpan, error)
	})
	if !ok {
		return nil
	}
	b := &c.modelUse
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	if b.uses != nil && now.Sub(b.at) < modelUsesFresh {
		return b.uses
	}
	spans, err := st.UsageSpans(ctx, []time.Time{now.AddDate(0, 0, -ModelUseDays), now}, db.UsageByModel)
	if err != nil {
		c.host.Logf("models: count uses by model: %v", err)
		return nil
	}
	uses := map[string]int64{}
	for _, s := range spans {
		if s.Model != "" {
			uses[matrixKey(s.Model)] += int64(s.Requests)
		}
	}
	b.uses, b.at = uses, now
	return uses
}

// fillMatrix gives g its columns, and each harness that can run its cells.
func (c *Component) fillMatrix(ctx context.Context, d ExecDecl, machine string, lang i18n.Lang, g *LauncherGateway) {
	column := map[string]bool{}
	add := func(id, name string) {
		key := matrixKey(id)
		if key == "" || strings.EqualFold(id, "default") || claudeCodeAlias(id) {
			return
		}
		if !column[key] {
			column[key] = true
			g.Models = append(g.Models, GatewayModel{ID: key, Name: name})
		}
	}
	offers := make([][]proto.ChannelModel, len(g.Harnesses))
	for i, h := range g.Harnesses {
		if spec, ok := d.specOfLauncher(h.Launcher, "", ""); ok {
			offers[i] = d.channelOn(spec.Channel, machine).Models
			for _, m := range offers[i] {
				add(m.Canonical, m.Name)
			}
			if a, ok := d.Alias(h.Launcher); ok {
				add(a.Spec.Model, "")
			}
		}
	}
	if uses := c.modelUses(ctx); uses != nil {
		for i := range g.Models {
			n := uses[g.Models[i].ID]
			g.Models[i].Uses = &n
		}
	}
	for i := range g.Harnesses {
		h := &g.Harnesses[i]
		if h.State != HarnessReady && h.State != HarnessUnknown {
			continue // the whole row can't run, for the row's reason
		}
		h.Cells = map[string]HarnessCell{}
		for _, m := range g.Models {
			h.Cells[m.ID] = c.harnessCell(ctx, d, machine, lang, g.Name, *h, offers[i], m.ID)
		}
	}
}

// harnessCell judges harness h with the model of column key.
func (c *Component) harnessCell(ctx context.Context, d ExecDecl, machine string, lang i18n.Lang, gateway string, h GatewayHarness, offers []proto.ChannelModel, key string) HarnessCell {
	id, declared := key, false
	if i := slices.IndexFunc(offers, func(m proto.ChannelModel) bool { return matrixKey(m.Canonical) == key }); i >= 0 {
		id, declared = offers[i].Canonical, len(offers[i].Edges) > 0
	}
	cell := HarnessCell{Model: id, State: h.State, Reason: h.Reason}
	spec, _ := d.specOfLauncher(h.Launcher, id, "")
	v := d.Judge(spec, machine)
	args := i18n.Args{"harness": h.Name, "gateway": gateway, "model": id}
	switch {
	case v.Blocked():
		cell.State, cell.Reason = HarnessUnavailable, verdictWhy(v, lang, true)
		if slices.ContainsFunc(v.Reasons, func(r ExecReason) bool { return r.Code == proto.ReasonModelNotOffered }) {
			cell.Reason = i18n.T(lang, "assistant-models_launchers.cell_not_offered", args)
		}
		return cell
	case h.State == HarnessUnknown:
		return cell
	}
	limits, _ := c.LauncherModelQuotaView(ctx, machine, h.Launcher, proto.LauncherModels{Agent: h.Runtime, Models: []proto.AgentModel{{ID: id}}})
	if _, out := limits[id]; out {
		cell.State, cell.Reason = HarnessUnavailable, i18n.T(lang, "assistant-models_launchers.cell_quota", args)
		return cell
	}
	// a model the gateway did not list for this harness, or one of another family it said nothing about
	unlisted := slices.ContainsFunc(v.Reasons, func(r ExecReason) bool { return r.Code == proto.ReasonModelUnlisted })
	if unlisted || v.Tier == proto.EdgeBridgedExperimental && !declared {
		cell.State, cell.Reason = HarnessUnknown, i18n.T(lang, "assistant-models_launchers.cell_unknown", args)
	}
	return cell
}

// verdictWhy is a verdict's reasons in words: the blocking ones, or the others.
func verdictWhy(v ExecVerdict, lang i18n.Lang, blocking bool) string {
	var out []string
	for _, r := range v.ProtoVerdict(lang).Reasons {
		if r.Code.Blocks() == blocking {
			out = append(out, r.Text)
		}
	}
	return strings.Join(out, " ")
}

// unreadyWhy says why the hub can't tell whether v runs on its computer now; "" when it can.
func unreadyWhy(v ExecVerdict, lang i18n.Lang) string {
	for _, r := range v.ProtoVerdict(lang).Reasons {
		if r.Code == proto.ReasonReadinessUnknown || r.Code == proto.ReasonMachineOffline {
			return cmp.Or(r.Text, string(r.Code))
		}
	}
	return ""
}
