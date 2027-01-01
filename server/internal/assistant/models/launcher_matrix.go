package models

import (
	"cmp"
	"context"
	"maps"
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
// model, and in each cell whether that harness runs that model there. It only reads what there is: a managed channel's
// harnesses are the launcher aliases the channel makes (WithChannelAliases), and a provider saved for one harness is a
// gateway of that one. The hub judges every cell; one it can't judge is unknown, never ready.

// harnessOrder is how harnesses are listed; any other runtime follows by name.
var harnessOrder = []string{"claude", "codex", "agy", "cursor", "omp"}

// pickerGateway is a gateway with the launcher of each runtime it runs.
type pickerGateway struct {
	id, name string
	members  map[string]string
	// own is the one runtime of a provider that is not a channel; "" for a channel.
	own string
}

// pickerGateways are the gateways of stored in its order. A direct API connection runs no harness, a fallback provider
// and a computer's own CLI have no gateway.
func pickerGateways(stored []StoredLauncher) []*pickerGateway {
	var out []*pickerGateway
	channels := map[string]*pickerGateway{}
	for _, l := range stored {
		if l.Kind == "api" || l.Kind == proto.KindFallback || l.Local || l.ChannelAlias == "" && strings.TrimSpace(l.BaseURL) == "" {
			continue
		}
		g := channels[l.ChannelAlias]
		if g == nil || l.ChannelAlias == "" {
			id := cmp.Or(l.ChannelAlias, l.Name)
			g = &pickerGateway{id: id, name: cmp.Or(strings.TrimSpace(l.DisplayName), id), members: map[string]string{}}
			if l.ChannelAlias == "" {
				g.own = l.AgentType()
			} else {
				channels[l.ChannelAlias] = g
			}
			out = append(out, g)
		}
		g.members[l.AgentType()] = l.Name
	}
	return out
}

// launcherGateways are the gateways of a picker's answer on machine: shown are the launchers it offers and left the
// ones it lists as unavailable. A harness that can't be picked says why; none is replaced by another.
func (c *Component) launcherGateways(ctx context.Context, machine, purpose string, lang i18n.Lang, shown []string, left []UnavailableLauncher) []assistantwire.LauncherGateway {
	gateways := slices.DeleteFunc(pickerGateways(c.StoredLaunchers(ctx)), func(g *pickerGateway) bool {
		return !slices.ContainsFunc(slices.Collect(maps.Values(g.members)), func(n string) bool { return slices.Contains(shown, n) })
	})
	if len(gateways) == 0 {
		return nil
	}
	d := c.buildExecDecl(ctx, true, true, purpose, nil)
	runtimes := slices.Clone(harnessOrder)
	for _, r := range slices.Sorted(maps.Keys(d.Runtimes)) {
		if d.Runtimes[r].Managed && !slices.Contains(runtimes, r) {
			runtimes = append(runtimes, r)
		}
	}
	out := make([]assistantwire.LauncherGateway, 0, len(gateways))
	for _, pg := range gateways {
		g := assistantwire.LauncherGateway{ID: assistantwire.LauncherGatewayID(pg.id), Name: pg.name, UseDays: modelUseDays}
		for _, r := range runtimes {
			g.Harnesses = append(g.Harnesses, pg.harness(d, machine, r, lang, shown, left))
		}
		c.fillMatrix(ctx, d, machine, lang, &g)
		out = append(out, g)
	}
	return out
}

// harness is runtime r of the gateway as a row: ready, or why not.
func (pg *pickerGateway) harness(d ExecDecl, machine, r string, lang i18n.Lang, shown []string, left []UnavailableLauncher) assistantwire.GatewayHarness {
	h := assistantwire.GatewayHarness{Runtime: r, Name: channelRuntimeTitle(r), Launcher: pg.members[r], State: assistantwire.HarnessUnavailable}
	args := i18n.Args{"harness": h.Name, "gateway": pg.name, "own": channelRuntimeTitle(pg.own)}
	switch {
	case h.Launcher != "":
		spec, _ := d.specOfLauncher(h.Launcher, "", "")
		v := d.Judge(spec, machine)
		i := slices.IndexFunc(left, func(u UnavailableLauncher) bool { return u.Name == h.Launcher })
		switch {
		case v.Blocked(): // what is missing (not installed, out of scope) before what the picker makes of it
			h.Reason = verdictWhy(v, lang, true)
			if slices.ContainsFunc(v.Reasons, func(r ExecReason) bool { return r.Code == proto.ReasonRuntimeNotReady }) {
				args["machine"] = cmp.Or(d.Machines[machine].Name, machine)
				h.Reason = i18n.T(lang, "assistant-models_launchers.harness_not_installed", args)
			}
		case i >= 0:
			h.Reason = left[i].Reason
		case unreadyWhy(v, lang) != "":
			h.State, h.Reason = assistantwire.HarnessUnknown, unreadyWhy(v, lang)
		case slices.Contains(shown, h.Launcher):
			h.State = assistantwire.HarnessReady
		}
	case !d.Runtimes[r].Managed:
		h.Reason = i18n.T(lang, "assistant-models_launchers.harness_own_account", args)
	case pg.own != "":
		h.Reason = i18n.T(lang, "assistant-models_launchers.harness_single_engine", args)
	default:
		h.Reason = verdictWhy(d.Judge(proto.ExecutionSpec{Runtime: r, Channel: pg.id}, machine), lang, true)
	}
	if h.State != assistantwire.HarnessReady && h.Reason == "" {
		h.Reason = i18n.T(lang, "assistant-models_launchers.harness_not_listed", args)
	}
	return h
}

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
		ids := make([]string, len(g.Models))
		asked := proto.LauncherModels{Agent: h.Runtime}
		for j, m := range g.Models {
			ids[j] = string(m.ID)
			if k := slices.IndexFunc(offers[i], func(o proto.ChannelModel) bool { return matrixKey(o.Canonical) == ids[j] }); k >= 0 {
				ids[j] = offers[i][k].Canonical
			}
			asked.Models = append(asked.Models, proto.AgentModel{ID: ids[j]})
		}
		spent, _ := c.LauncherModelQuotaView(ctx, machine, h.Launcher, asked)
		h.Cells = make(map[assistantwire.GatewayModelID]assistantwire.HarnessCell, len(g.Models))
		for j, m := range g.Models {
			_, out := spent[ids[j]]
			h.Cells[m.ID] = harnessCell(d, machine, lang, g.Name, *h, offers[i], ids[j], out)
		}
	}
}

// harnessCell judges harness h with model id; spent: its quota there is used up.
func harnessCell(d ExecDecl, machine string, lang i18n.Lang, gateway string, h assistantwire.GatewayHarness, offers []proto.ChannelModel, id string, spent bool) assistantwire.HarnessCell {
	declared := slices.ContainsFunc(offers, func(m proto.ChannelModel) bool { return m.Canonical == id && len(m.Edges) > 0 })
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
	if spent {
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
