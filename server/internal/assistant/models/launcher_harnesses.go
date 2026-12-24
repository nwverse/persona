package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// One gateway, several harnesses (docs/integrations/launchers.md "Several harnesses on one gateway"): a managed
// launcher runs one agent program, its harness (Claude Code when it names none). The owner may turn on others for the
// same gateway. The launcher's own record stays exactly as it was; each harness turned on is read as one more managed
// launcher, made here on every read from the launcher's address, sealed key, headers, proxy and device scope, so
// starts, conversations, roles and fallbacks run it as they run any launcher. Nothing is copied into a second record.

// LauncherHarness is one more harness turned on for a managed launcher's gateway, as stored with that launcher.
type LauncherHarness struct {
	// Runtime is the agent program ("codex", "claude", "omp").
	Runtime string `json:"runtime"`
	// Name is the launcher name it runs under; kept, so what names it goes on working.
	Name string `json:"name"`
	// Model is its default model.
	Model string `json:"model,omitempty"`
	// Models are the gateway's models it can use, as last checked.
	Models []proto.ProviderModel `json:"models,omitempty"`
	// Checked is when the gateway last said so.
	Checked time.Time `json:"checked,omitzero"`
}

// harnessProtocols are the harnesses a launcher's gateway can take beside its own, with the protocol each speaks as a
// gateway's capability report names it, and the endpoint that serves it. Antigravity's Gemini protocol has no such report: the gateway's
// native Gemini model list says what it serves.
var harnessProtocols = map[string]struct{ report, path string }{
	"claude": {"messages", "messages"},
	"omp":    {"messages", "messages"},
	"codex":  {"responses", "responses"},
	"agy":    {"gemini", "models"},
}

// harnessOrder is how harnesses are listed; any other runtime follows by name.
var harnessOrder = []string{"claude", "codex", "agy", "cursor", "omp"}

// derived says l is made on read (a channel's alias, or a harness of another launcher): never stored or edited itself.
func (l StoredLauncher) derived() bool { return l.ChannelAlias != "" || l.HarnessOf != "" }

// keyOwner is the launcher whose computers' own keys l uses: the one it is a harness of, else itself.
func (l StoredLauncher) keyOwner() string { return cmp.Or(l.HarnessOf, l.Name) }

// errDerived refuses to edit or delete l on its own.
func errDerived(l StoredLauncher) error {
	if l.HarnessOf != "" {
		return i18n.Err("assistant-models_launchers.err_harness_read_only", i18n.Args{"launcher": l.Name, "gateway": l.HarnessOf})
	}
	return errChannelAlias(l)
}

// harnessBase is a gateway address base as runtime takes it: a Messages harness the root it adds /v1/messages to, a
// Responses one the /v1 it adds /responses to.
func harnessBase(runtime, base string) string {
	if strings.TrimSpace(base) == "" {
		return ""
	}
	root := proto.MessagesBaseURL(proto.APIBaseURL(base, "responses"))
	if harnessProtocols[runtime].path == "responses" {
		return root + "/v1"
	}
	return root
}

// harness is h of l as the managed launcher it runs as. What tunes l's own agent (its environment, tiers, arguments,
// windows) stays l's.
func (l StoredLauncher) harness(h LauncherHarness) StoredLauncher {
	agent := h.Runtime
	if agent == "claude" {
		agent = "" // as a launcher made by hand names Claude Code
	}
	d := StoredLauncher{KeySealed: l.KeySealed, HeadersSealed: l.HeadersSealed, DisplayName: l.DisplayName, Share: l.Share,
		ScopeMachines: slices.Clone(l.ScopeMachines), Created: l.Created, Updated: l.Updated, HarnessOf: l.Name}
	if h.Checked.After(d.Updated) {
		d.Updated = h.Checked
	}
	d.ManagedLauncher = proto.ManagedLauncher{Agent: agent, Name: h.Name, BaseURL: harnessBase(h.Runtime, l.BaseURL),
		Model: h.Model, Models: slices.Clone(h.Models), Auth: l.Auth, Proxy: l.Proxy, NoProxy: l.NoProxy,
		Delivery: l.Delivery, OwnService: l.OwnService}
	d.RemoteBaseURL = harnessBase(h.Runtime, l.RemoteBaseURL)
	if len(l.MachineBaseURLs) > 0 {
		d.MachineBaseURLs = map[string]string{}
		for m, base := range l.MachineBaseURLs {
			d.MachineBaseURLs[m] = harnessBase(h.Runtime, base)
		}
	}
	return d
}

// withLauncherHarnesses is list with the harnesses of its launchers as they are now, after the launchers themselves;
// ones made from an earlier state of list are replaced. A real launcher keeps its name.
func withLauncherHarnesses(list []StoredLauncher) []StoredLauncher {
	if !slices.ContainsFunc(list, func(l StoredLauncher) bool { return len(l.Harnesses) > 0 || l.HarnessOf != "" }) {
		return list
	}
	out := slices.DeleteFunc(slices.Clone(list), func(l StoredLauncher) bool { return l.HarnessOf != "" })
	taken := map[string]bool{}
	for _, l := range out {
		taken[l.Name] = true
	}
	for _, l := range slices.Clone(out) {
		for _, h := range l.Harnesses {
			if !taken[h.Name] {
				taken[h.Name] = true
				out = append(out, l.harness(h))
			}
		}
	}
	return out
}

// onlyHarnessModels leaves in res, the list of launcher l, what l's gateway said this harness can use; a computer's own
// program lists others too. The "default" row and an id the owner typed stay. Other launchers' lists are as they were.
func onlyHarnessModels(l StoredLauncher, res proto.LauncherModels) proto.LauncherModels {
	if l.HarnessOf == "" {
		return res
	}
	res.Models = slices.DeleteFunc(slices.Clone(res.Models), func(m proto.AgentModel) bool {
		return !m.Custom && !strings.EqualFold(m.ID, "default") && !slices.ContainsFunc(l.Models, func(o proto.ProviderModel) bool {
			key := matrixKey(o.ID) // a program may list a model once per level
			return key == matrixKey(m.ID) || key == matrixKey(m.Resolved)
		})
	})
	return res
}

// harnessModels are the gateway's models that candidate, a harness about to be turned on, can use. It asks only what
// costs nothing: the capability report where the gateway has one, else an empty request its endpoint must refuse,
// then the model list. An error says in plain words why the harness can't run there.
func (c *Component) harnessModels(ctx context.Context, list []StoredLauncher, candidate StoredLauncher) ([]proto.ProviderModel, error) {
	runtime := candidate.AgentType()
	args := i18n.Args{"harness": channelRuntimeTitle(runtime), "gateway": cmp.Or(candidate.DisplayName, candidate.HarnessOf)}
	t, err := c.ProbeTarget(WithManagedSnapshot(ctx, append(slices.Clone(list), candidate)), ProbeInput{Name: candidate.Name})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
	defer cancel()
	if runtime == "agy" {
		return t.geminiModels(ctx, args)
	}
	served, reported, err := t.reportedModels(ctx, harnessProtocols[runtime].report)
	if err != nil {
		return nil, i18n.Err("assistant-models_launchers.err_harness_unreachable", args)
	}
	if !reported {
		if err := t.servesEndpoint(ctx, harnessProtocols[runtime].path, args); err != nil {
			return nil, err
		}
	}
	found := discoverProviderModels(ctx, t, true)
	if msg, bad := found["error"].(string); bad {
		return nil, i18n.Err("assistant-models_launchers.err_harness_models", i18n.Args{"harness": args["harness"], "gateway": args["gateway"], "error": msg})
	}
	models, _ := found["models"].([]proto.ProviderModel)
	families := c.RuntimeCaps(ctx)[runtime].Families
	models = slices.DeleteFunc(slices.Clone(models), func(m proto.ProviderModel) bool {
		if reported && !served[m.ID] {
			return true
		}
		// a model of another family runs only through the gateway's translation: not offered as one it can use
		family := proto.ModelFamily(proto.ChannelModel{}, m.ID)
		return family != "" && len(families) > 0 && !slices.Contains(families, family)
	})
	if len(models) == 0 {
		return nil, i18n.Err("assistant-models_launchers.err_harness_no_models", args)
	}
	return models, nil
}

// reportedModels are the models the gateway's capability report says it serves over protocol; reported is false for a
// gateway with no such report.
func (t *probeTarget) reportedModels(ctx context.Context, protocol string) (served map[string]bool, reported bool, err error) {
	res, err := t.send(ctx, http.MethodGet, t.endpoint("model-capabilities")+"?"+url.Values{"protocol": {protocol}}.Encode(), nil)
	if err != nil {
		return nil, false, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, false, nil
	}
	var report struct {
		Data []struct {
			ID        string   `json:"model_id"`
			Protocols []string `json:"protocols"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&report) != nil || report.Data == nil {
		return nil, false, nil
	}
	served = map[string]bool{}
	for _, m := range report.Data {
		if slices.Contains(m.Protocols, protocol) {
			served[m.ID] = true
		}
	}
	return served, true, nil
}

// geminiModels are the Gemini models the gateway lists on its native Gemini API, which Antigravity speaks.
func (t *probeTarget) geminiModels(ctx context.Context, args i18n.Args) ([]proto.ProviderModel, error) {
	res, err := t.send(ctx, http.MethodGet, proto.MessagesBaseURL(t.base)+"/v1beta/models", nil)
	if err != nil {
		return nil, i18n.Err("assistant-models_launchers.err_harness_unreachable", args)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, i18n.Err("assistant-models_launchers.err_harness_key", args)
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return nil, i18n.Err("assistant-models_launchers.err_harness_protocol", args)
	default:
		return nil, i18n.Err("assistant-models_launchers.err_harness_unconfirmed", args)
	}
	var list struct {
		Models []struct {
			Name    string   `json:"name"`
			Title   string   `json:"displayName"`
			Input   int      `json:"inputTokenLimit"`
			Methods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&list) != nil || list.Models == nil {
		return nil, i18n.Err("assistant-models_launchers.err_harness_protocol", args)
	}
	var out []proto.ProviderModel
	for _, m := range list.Models {
		id := strings.TrimPrefix(m.Name, "models/")
		if proto.ValidModelID(id) && proto.ModelFamily(proto.ChannelModel{}, id) == "gemini" && slices.Contains(m.Methods, "generateContent") {
			out = append(out, proto.ProviderModel{ID: id, Name: m.Title, ContextWindow: max(m.Input, 0)})
		}
	}
	if len(out) == 0 {
		return nil, i18n.Err("assistant-models_launchers.err_harness_no_models", args)
	}
	return out, nil
}

// servesEndpoint asks path with an empty object, which names no model and so runs none: an endpoint that is there
// refuses it as a bad request, a missing one is not found.
func (t *probeTarget) servesEndpoint(ctx context.Context, path string, args i18n.Args) error {
	res, err := t.send(ctx, http.MethodPost, t.endpoint(path), []byte("{}"))
	if err != nil {
		return i18n.Err("assistant-models_launchers.err_harness_unreachable", args)
	}
	res.Body.Close()
	switch {
	case res.StatusCode == http.StatusBadRequest || res.StatusCode == http.StatusUnprocessableEntity:
		return nil
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return i18n.Err("assistant-models_launchers.err_harness_key", args)
	case res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusMethodNotAllowed || res.StatusCode == http.StatusNotImplemented:
		return i18n.Err("assistant-models_launchers.err_harness_protocol", args)
	}
	return i18n.Err("assistant-models_launchers.err_harness_unconfirmed", args)
}

var (
	errHarnessChanged = i18n.Err("assistant-models_launchers.err_harness_changed")
	errHarnessInUse   = errors.New("harness in use")
)

// HarnessChoice is one harness a save turns on.
type HarnessChoice struct {
	Runtime string `json:"runtime"`
	// Model is its default model; empty keeps the one it has, else takes the gateway's first for it.
	Model string `json:"model,omitempty"`
}

// SaveLauncherHarnesses makes want the harnesses launcher name's gateway runs beside its own. One turned on now, or
// every one with recheck, is first asked of the gateway; nothing is saved when one can't run there.
func (c *Component) SaveLauncherHarnesses(ctx context.Context, name string, want []HarnessChoice, recheck bool) error {
	list, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(l StoredLauncher) bool { return l.Name == name })
	if i < 0 {
		return i18n.Err("assistant-models_launchers.err_not_managed")
	}
	l := list[i]
	if l.derived() {
		return errDerived(l)
	}
	if l.Kind != "" && l.Kind != "launcher" || checkGateway(l.BaseURL) != nil || proto.AnthropicAPI(l.BaseURL) || harnessProtocols[l.AgentType()].path == "" {
		return i18n.Err("assistant-models_launchers.err_harness_kind", i18n.Args{"gateway": cmp.Or(l.DisplayName, l.Name)})
	}
	next := make([]LauncherHarness, 0, len(want))
	for _, w := range want {
		runtime, model := strings.TrimSpace(w.Runtime), strings.TrimSpace(w.Model)
		if harnessProtocols[runtime].path == "" || runtime == l.AgentType() ||
			slices.ContainsFunc(next, func(h LauncherHarness) bool { return h.Runtime == runtime }) {
			return i18n.Err("assistant-models_launchers.err_harness_unsupported", i18n.Args{"harness": channelRuntimeTitle(runtime)})
		}
		h := LauncherHarness{Runtime: runtime, Name: l.Name + "-" + runtime}
		j := slices.IndexFunc(l.Harnesses, func(o LauncherHarness) bool { return o.Runtime == runtime })
		if j >= 0 {
			h = l.Harnesses[j]
		} else if slices.ContainsFunc(list, func(o StoredLauncher) bool { return o.Name == h.Name }) {
			return i18n.Err("assistant-models_launchers.err_name_taken", i18n.Args{"name": h.Name})
		}
		if j < 0 || recheck {
			others := slices.DeleteFunc(slices.Clone(list), func(o StoredLauncher) bool { return o.Name == h.Name })
			if h.Models, err = c.harnessModels(ctx, others, l.harness(h)); err != nil {
				return err
			}
			h.Checked = time.Now().UTC()
		}
		offers := func(id string) bool {
			return slices.ContainsFunc(h.Models, func(m proto.ProviderModel) bool { return m.ID == id })
		}
		if model != "" && model != h.Model {
			if !offers(model) {
				return i18n.Err("assistant-models_launchers.err_harness_model", i18n.Args{"model": model, "harness": channelRuntimeTitle(runtime)})
			}
			h.Model, h.Checked = model, time.Now().UTC() // a new revision, so the computers read it again
		}
		if h.Model == "" {
			h.Model = h.Models[0].ID
		} else if !offers(h.Model) {
			// the gateway stopped serving the default: say so rather than pick another model
			return i18n.Err("assistant-models_launchers.err_harness_model", i18n.Args{"model": h.Model, "harness": channelRuntimeTitle(runtime)})
		}
		next = append(next, h)
	}
	if len(next) == 0 {
		next = nil
	}

	c.models.Mu.Lock()
	defer c.models.Mu.Unlock()
	now, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return err
	}
	k := slices.IndexFunc(now, func(o StoredLauncher) bool { return o.Name == name })
	if k < 0 || !now[k].Updated.Equal(l.Updated) || !slices.EqualFunc(now[k].Harnesses, l.Harnesses, sameHarness) {
		return errHarnessChanged // the gateway was asked with settings that are no longer the launcher's
	}
	for _, h := range next {
		if slices.ContainsFunc(now, func(o StoredLauncher) bool { return o.Name == h.Name && o.HarnessOf != name }) {
			return i18n.Err("assistant-models_launchers.err_name_taken", i18n.Args{"name": h.Name})
		}
	}
	for _, h := range l.Harnesses {
		if slices.ContainsFunc(next, func(o LauncherHarness) bool { return o.Runtime == h.Runtime }) {
			continue
		}
		if err := c.harnessUnused(WithManagedSnapshot(ctx, now), h.Name); err != nil {
			return err
		}
	}
	now[k].Harnesses = next // Updated stays: the launcher itself did not change, so nothing it runs restarts
	return c.storeManagedLaunchers(ctx, now)
}

func sameHarness(a, b LauncherHarness) bool {
	return a.Runtime == b.Runtime && a.Name == b.Name && a.Model == b.Model && a.Checked.Equal(b.Checked)
}

// harnessUnused refuses with what still names launcher name.
func (c *Component) harnessUnused(ctx context.Context, name string) error {
	uses, err := c.ProviderModelUses(ctx, LauncherProvider(name))
	if err != nil {
		return err
	}
	if len(uses) == 0 {
		return nil
	}
	return errors.Join(errHarnessInUse, i18n.Err("assistant-models_launchers.err_in_use",
		i18n.Args{"uses": strings.Join(uses, i18n.T(c.RequestCtxLang(ctx), "assistant-models_launchers.list_sep"))}))
}

// HarnessState is whether a harness can be used on a gateway.
type HarnessState string

const (
	// HarnessReady runs.
	HarnessReady HarnessState = "ready"
	// HarnessOff could run, but the owner has not turned it on for this gateway.
	HarnessOff HarnessState = "off"
	// HarnessUnavailable can't run; Reason says why.
	HarnessUnavailable HarnessState = "unavailable"
	// HarnessUnknown: the hub can't tell now; Reason says why. Never offered as ready.
	HarnessUnknown HarnessState = "unknown"
)

// GatewayHarness is one harness of a gateway, as a picker offers it.
type GatewayHarness struct {
	Runtime string `json:"runtime"`
	// Name is what people call it.
	Name string `json:"name"`
	// Launcher is the launcher that runs it on this gateway; empty when none does.
	Launcher string       `json:"launcher,omitempty"`
	State    HarnessState `json:"state"`
	// Reason is, unless ready, why it can't be picked, in the request's language.
	Reason string `json:"reason,omitempty"`
	// Model is its default model, and Models the ids it can use (Settings only).
	Model  string   `json:"model,omitempty"`
	Models []string `json:"models,omitempty"`
	// Cells are, by GatewayModel.ID, whether it runs each model; absent when the whole row can't run.
	Cells map[string]HarnessCell `json:"cells,omitempty"`
}

// LauncherGateway is one gateway that several harnesses run on, so a picker shows it once with its harnesses. It only
// groups launchers the same answer lists; a client that does not know it goes on listing each launcher.
type LauncherGateway struct {
	ID        string           `json:"id"`
	Name      string           `json:"name"`
	Harnesses []GatewayHarness `json:"harnesses"`
	// Models are the matrix's columns, and UseDays how many days their Uses count.
	Models  []GatewayModel `json:"models,omitempty"`
	UseDays int            `json:"use_days,omitempty"`
}

// gatewayMembers are the launchers of each gateway by the runtime they run, for gateways with more than one.
func gatewayMembers(stored []StoredLauncher) (ids []string, names map[string]string, members map[string]map[string]string) {
	names, members = map[string]string{}, map[string]map[string]string{}
	for _, l := range stored {
		id := cmp.Or(l.ChannelAlias, l.HarnessOf)
		if id == "" && len(l.Harnesses) > 0 {
			id = l.Name
		}
		if id == "" || l.Kind == "api" {
			continue
		}
		if members[id] == nil {
			ids = append(ids, id)
			members[id], names[id] = map[string]string{}, cmp.Or(strings.TrimSpace(l.DisplayName), id)
		}
		members[id][l.AgentType()] = l.Name
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { return len(members[id]) < 2 })
	return ids, names, members
}

// launcherGateways are the gateways of a picker's answer on machine: shown are the launchers it offers and left the
// ones it lists as unavailable. A harness that can't be picked says why; none is replaced by another.
func (c *Component) launcherGateways(ctx context.Context, machine, purpose string, lang i18n.Lang, shown []string, left []UnavailableLauncher) []LauncherGateway {
	stored := c.StoredLaunchers(ctx)
	ids, names, members := gatewayMembers(stored)
	ids = slices.DeleteFunc(ids, func(id string) bool {
		return !slices.ContainsFunc(slices.Collect(maps.Values(members[id])), func(n string) bool { return slices.Contains(shown, n) })
	})
	if len(ids) == 0 {
		return nil
	}
	d := c.buildExecDecl(ctx, true, true, purpose, nil)
	runtimes := slices.Clone(harnessOrder)
	for _, r := range slices.Sorted(maps.Keys(d.Runtimes)) {
		if d.Runtimes[r].Managed && !slices.Contains(runtimes, r) {
			runtimes = append(runtimes, r)
		}
	}
	out := make([]LauncherGateway, 0, len(ids))
	for _, id := range ids {
		g := LauncherGateway{ID: id, Name: names[id]}
		_, channel := d.Channels[id]
		shared := slices.ContainsFunc(stored, func(l StoredLauncher) bool { return l.Name == id && len(l.Harnesses) > 0 })
		for _, r := range runtimes {
			h := GatewayHarness{Runtime: r, Name: channelRuntimeTitle(r), Launcher: members[id][r], State: HarnessUnavailable}
			args := i18n.Args{"harness": h.Name, "gateway": g.Name}
			switch {
			case h.Launcher != "":
				spec, _ := d.specOfLauncher(h.Launcher, "", "")
				v := d.Judge(spec, machine)
				i := slices.IndexFunc(left, func(u UnavailableLauncher) bool { return u.Name == h.Launcher })
				switch {
				case i >= 0:
					h.Reason = left[i].Reason
				case v.Blocked():
					h.Reason = verdictWhy(v, lang, true)
				case unreadyWhy(v, lang) != "":
					h.State, h.Reason = HarnessUnknown, unreadyWhy(v, lang)
				case slices.Contains(shown, h.Launcher):
					h.State = HarnessReady
				default:
					h.Reason = i18n.T(lang, "assistant-models_launchers.harness_not_listed", args)
				}
			case !d.Runtimes[r].Managed:
				h.Reason = i18n.T(lang, "assistant-models_launchers.harness_own_account", args)
			case shared && harnessProtocols[r].path != "":
				h.State, h.Reason = HarnessOff, i18n.T(lang, "assistant-models_launchers.harness_off", args)
			case shared:
				h.Reason = i18n.T(lang, "assistant-models_launchers.harness_unsupported", args)
			case channel:
				h.Reason = verdictWhy(d.Judge(proto.ExecutionSpec{Runtime: r, Channel: id}, machine), lang, true)
			}
			if h.State != HarnessReady && h.Reason == "" {
				h.Reason = i18n.T(lang, "assistant-models_launchers.harness_not_listed", args)
			}
			g.Harnesses = append(g.Harnesses, h)
		}
		g.UseDays = ModelUseDays
		c.fillMatrix(ctx, d, machine, lang, &g)
		out = append(out, g)
	}
	return out
}

// harnessSettings is what Settings shows of launcher l: its own harness first, then the ones its gateway could run.
func harnessSettings(l StoredLauncher, lang i18n.Lang) []GatewayHarness {
	own := l.AgentType()
	out := []GatewayHarness{{Runtime: own, Name: channelRuntimeTitle(own), Launcher: l.Name, State: HarnessReady, Model: l.Model}}
	for _, r := range harnessOrder {
		if r == own || harnessProtocols[r].path == "" {
			continue
		}
		h := GatewayHarness{Runtime: r, Name: channelRuntimeTitle(r), State: HarnessOff,
			Reason: i18n.T(lang, "assistant-models_launchers.harness_off", i18n.Args{"harness": channelRuntimeTitle(r), "gateway": cmp.Or(l.DisplayName, l.Name)})}
		if i := slices.IndexFunc(l.Harnesses, func(x LauncherHarness) bool { return x.Runtime == r }); i >= 0 {
			on := l.Harnesses[i]
			h.State, h.Reason, h.Launcher, h.Model = HarnessReady, "", on.Name, on.Model
			for _, m := range on.Models {
				h.Models = append(h.Models, m.ID)
			}
		}
		out = append(out, h)
	}
	return out
}

// launcherHarnessRoutes serve GET and PUT /api/v1/launchers/{name}/harnesses.
func (c *Component) launcherHarnessRoutes() {
	write := func(w http.ResponseWriter, r *http.Request) {
		l, ok := c.ManagedNamed(r.Context(), r.PathValue("name"))
		if !ok || l.derived() {
			apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-models_launchers.err_not_managed"))
			return
		}
		apierr.WriteJSON(w, map[string]any{"harnesses": harnessSettings(l, c.host.RequestLang(r))})
	}
	c.host.Handle("GET /api/v1/launchers/{name}/harnesses", write)
	c.host.Handle("PUT /api/v1/launchers/{name}/harnesses", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Harnesses *[]HarnessChoice `json:"harnesses"`
			Recheck   bool             `json:"recheck,omitempty"`
		}
		if err := decodeBody(w, r, &in, 1<<14); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		if in.Harnesses == nil {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-models_launchers.err_harness_list"))
			return
		}
		if err := c.SaveLauncherHarnesses(r.Context(), r.PathValue("name"), *in.Harnesses, in.Recheck); err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, errHarnessChanged) {
				status = http.StatusConflict
			}
			if errors.Is(err, errManagedLaunchersRead) {
				status = http.StatusInternalServerError
			}
			if errors.Is(err, errHarnessInUse) {
				status = http.StatusConflict
				if joined, ok := err.(interface{ Unwrap() []error }); ok {
					err = joined.Unwrap()[1] // the words for a person
				}
			}
			apierr.Write(w, status, err)
			return
		}
		write(w, r)
	})
}
