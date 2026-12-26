package models

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The harness × model matrix of a gateway (docs/integrations/launchers.md "The matrix"): a row a harness, a column a
// model, and in each cell whether that harness runs that model there. The hub judges every cell; one it can't judge is
// unknown, never ready.

// modelUseDays is how far back GatewayModel.Uses counts.
const modelUseDays = 30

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

// modelUses are the requests of the last modelUseDays days by column and when they were counted; nil when they can't be
// read.
func (c *Component) modelUses(ctx context.Context) (map[string]int64, time.Time) {
	st, ok := c.host.Store().(interface {
		UsageSpans(context.Context, []time.Time, db.UsageBy) ([]db.UsageSpan, error)
	})
	if !ok {
		return nil, time.Time{}
	}
	b := &c.modelUse
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	if b.uses != nil && now.Sub(b.at) < modelUsesFresh {
		return b.uses, b.at
	}
	spans, err := st.UsageSpans(ctx, []time.Time{now.AddDate(0, 0, -modelUseDays), now}, db.UsageByModel)
	if err != nil {
		c.host.Logf("models: count uses by model: %v", err)
		return nil, time.Time{}
	}
	uses := map[string]int64{}
	for _, s := range spans {
		if s.Model != "" {
			uses[matrixKey(s.Model)] += int64(s.Requests)
		}
	}
	b.uses, b.at = uses, now
	return uses, now
}

// fillMatrix gives g its columns, and each harness that can run its cells.
func (c *Component) fillMatrix(ctx context.Context, d ExecDecl, machine string, lang i18n.Lang, g *assistantwire.LauncherGateway) {
	column := map[string]bool{}
	add := func(id, name string) {
		key := matrixKey(id)
		if key == "" || strings.EqualFold(id, "default") || claudeCodeAlias(id) {
			return
		}
		if !column[key] {
			column[key] = true
			g.Models = append(g.Models, assistantwire.GatewayModel{ID: assistantwire.GatewayModelID(key), Name: name})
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
	if uses, at := c.modelUses(ctx); uses != nil {
		g.UsesAt = at
		for i := range g.Models {
			n := uses[string(g.Models[i].ID)]
			g.Models[i].Uses = &n
		}
	}
	for i := range g.Harnesses {
		h := &g.Harnesses[i]
		if h.State != assistantwire.HarnessReady && h.State != assistantwire.HarnessUnknown {
			continue // the whole row can't run, for the row's reason
		}
		h.Cells = map[assistantwire.GatewayModelID]assistantwire.HarnessCell{}
		for _, m := range g.Models {
			h.Cells[m.ID] = c.harnessCell(ctx, d, machine, lang, g.Name, *h, offers[i], string(m.ID))
		}
	}
}

// harnessCell judges harness h with the model of column key.
func (c *Component) harnessCell(ctx context.Context, d ExecDecl, machine string, lang i18n.Lang, gateway string, h assistantwire.GatewayHarness, offers []proto.ChannelModel, key string) assistantwire.HarnessCell {
	id, declared := key, false
	if i := slices.IndexFunc(offers, func(m proto.ChannelModel) bool { return matrixKey(m.Canonical) == key }); i >= 0 {
		id, declared = offers[i].Canonical, len(offers[i].Edges) > 0
	}
	cell := assistantwire.HarnessCell{Model: id, State: h.State, Reason: h.Reason}
	spec, _ := d.specOfLauncher(h.Launcher, id, "")
	v := d.Judge(spec, machine)
	args := i18n.Args{"harness": h.Name, "gateway": gateway, "model": id}
	switch {
	case v.Blocked():
		cell.State, cell.Reason = assistantwire.HarnessUnavailable, verdictWhy(v, lang, true)
		if slices.ContainsFunc(v.Reasons, func(r ExecReason) bool { return r.Code == proto.ReasonModelNotOffered }) {
			cell.Reason = i18n.T(lang, "assistant-models_launchers.cell_not_offered", args)
		}
		return cell
	case h.State == assistantwire.HarnessUnknown:
		return cell
	}
	limits, _ := c.LauncherModelQuotaView(ctx, machine, h.Launcher, proto.LauncherModels{Agent: h.Runtime, Models: []proto.AgentModel{{ID: id}}})
	if _, out := limits[id]; out {
		cell.State, cell.Reason = assistantwire.HarnessUnavailable, i18n.T(lang, "assistant-models_launchers.cell_quota", args)
		return cell
	}
	// a model the gateway did not list for this harness, or one of another family it said nothing about
	unlisted := slices.ContainsFunc(v.Reasons, func(r ExecReason) bool { return r.Code == proto.ReasonModelUnlisted })
	if unlisted || v.Tier == proto.EdgeBridgedExperimental && !declared {
		cell.State, cell.Reason = assistantwire.HarnessUnknown, i18n.T(lang, "assistant-models_launchers.cell_unknown", args)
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
