package cloudhost

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The assistant's two cloud tools, and how much of an answer the model gets.
const (
	toolHosts  = "cloud_hosts"
	toolAction = "cloud_host_action"
	toolMost   = 60000
	actorTool  = "assistant"
)

// toolArgs are what the assistant's tools take besides the bound-computer actions: offers on cloud_hosts, and create
// and delete on cloud_host_action.
type toolArgs struct {
	Offers    bool                 `json:"offers"`
	Refresh   bool                 `json:"refresh"`
	Action    string               `json:"action"`
	Machine   string               `json:"machine"`
	Extension string               `json:"extension"`
	Provider  wire.CloudProviderID `json:"provider"`
	Account   wire.CloudAccountID  `json:"account"`
	Offer     wire.CloudOfferID    `json:"offer"`
	Instance  wire.CloudInstanceID `json:"instance"`
	Name      string               `json:"name"`
}

// toolProvider is the enabled provider a tool call names: by its id, and by its extension when two extensions offer
// the same id.
func (l *Lifecycle) toolProvider(a toolArgs) (Provider, string) {
	var found []Provider
	for _, p := range l.host.Providers() {
		if p.id == a.Provider && (a.Extension == "" || a.Extension == p.extension) {
			found = append(found, p)
		}
	}
	switch len(found) {
	case 1:
		return found[0], ""
	case 0:
		return Provider{}, "no such provider: give provider (and extension) as cloud_hosts with offers lists them"
	}
	return Provider{}, "several extensions offer that provider id: give extension too"
}

func toolJSON(v any) proto.ToolResult {
	b, err := json.Marshal(v)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	return proto.TextResult(textfmt.Clip(string(b), toolMost), false)
}

// CreateClass is the owner's decision class of a create card. A free offer is a money decision, which a mode that
// lets the assistant act without a card may let through. An offer that is not free is the owner's in person: no mode
// answers that card for them.
func CreateClass(cost wire.CloudCost) proto.DecisionClass {
	if cost == wire.CloudCostFree {
		return proto.DecisionMoney
	}
	return proto.DecisionInPerson
}

// DeleteClass is the owner's decision class of a delete card: in person, whatever the provider read of unsaved work.
// A delete cannot be taken back, and a provider's "no unsaved work" covers only what it can see (a codespace's clean
// git status says nothing of files outside the repository). No mode answers that card for the owner.
func DeleteClass(wire.CloudUnsaved) proto.DecisionClass { return proto.DecisionInPerson }

// Tool answers the lifecycle part of the assistant's cloud tools: cloud_hosts with offers, and cloud_host_action with
// action create or delete. handled is false for every other call. The assistant creates only what an offer says is
// free: it names that cost and never accepts another, so an offer that is paid or of unknown cost is refused before a
// card goes up. Both writes first run without confirm, so every check and the fresh reads happen before the owner is
// asked; allowed, they run again with what the card named.
func (l *Lifecycle) Tool(ctx context.Context, session, name string, args json.RawMessage, lang i18n.Lang) (res proto.ToolResult, handled bool) {
	var a toolArgs
	if json.Unmarshal(args, &a) != nil {
		return proto.ToolResult{}, false
	}
	switch {
	case name == toolHosts && a.Offers:
		return toolJSON(l.Offers(ctx, lang, a.Refresh)), true
	case name != toolAction || (a.Action != actCreate && a.Action != actDelete):
		return proto.ToolResult{}, false
	case a.Action == actCreate:
		return l.toolCreate(ctx, session, a, lang), true
	}
	return l.toolDelete(ctx, session, a, lang), true
}

func (l *Lifecycle) toolCreate(ctx context.Context, session string, a toolArgs, lang i18n.Lang) proto.ToolResult {
	p, why := l.toolProvider(a)
	if why != "" {
		return proto.TextResult(why, true)
	}
	in := wire.CloudCreateRequest{Extension: p.extension, Provider: p.id, Account: a.Account, Offer: a.Offer, Name: a.Name,
		Cost: wire.CloudCostFree, RequestID: requestID()}
	_, f := l.create(ctx, lang, actorTool, in, false) // the id is new: there is no earlier try to look for
	switch {
	case f == nil:
		return proto.TextResult("the create was not gated: nothing was done", true)
	case f.code == CodeCostChanged:
		return proto.TextResult("cost_not_free: this offer is not free (its cost is paid or unknown). The assistant creates only free ones and does not upgrade: tell the user what it costs, and that they can create it themselves in the app or at the provider. Nothing was created.", true)
	case f.code != CodeConfirmFirst:
		return proto.TextResult(f.Text(lang), true)
	}
	_, offer, f := l.offer(ctx, lang, in.Extension, in.Provider, in.Account, in.Offer)
	if f != nil {
		return proto.TextResult(f.Text(lang), true)
	}
	input, _ := json.Marshal(map[string]any{"action": actCreate, "extension": in.Extension, "provider": in.Provider, "account": in.Account,
		"offer": in.Offer, "name": in.Name, "cost": offer.Cost, "safety": wire.CloudSafetyConfirm})
	if ok, refused := l.host.Approve(ctx, session, "", l.createCard(l.host.UserLang(), p, offer, in.Name), input, CreateClass(offer.Cost)); !ok {
		return refused
	}
	in.Confirm = true
	out, f := l.create(ctx, lang, actorTool, in, false)
	switch {
	case f != nil && f.code == CodeDeadline:
		return proto.TextResult("deadline: the provider took too long, so whether the server was created is unknown. Do not create again until the outcome is known: read cloud_hosts with refresh, and if the new server is not listed yet, wait and read again rather than creating.", true)
	case f != nil:
		return proto.TextResult(f.Text(lang), true)
	}
	return toolJSON(out)
}

func (l *Lifecycle) toolDelete(ctx context.Context, session string, a toolArgs, lang i18n.Lang) proto.ToolResult {
	ref := wire.CloudHostRef{Account: a.Account, Instance: a.Instance}
	if a.Machine = strings.TrimSpace(a.Machine); a.Machine != "" {
		bound, f := l.host.Bound(ctx, a.Machine)
		if f != nil {
			return proto.TextResult(f.Text(lang), true)
		}
		ref = bound
	} else {
		p, why := l.toolProvider(a)
		if why != "" {
			return proto.TextResult(why, true)
		}
		ref.Extension, ref.Provider = p.extension, p.id
	}
	// The delete is held to what its card showed. Losing unsaved work is accepted only when the card said that it
	// is, or may be, there. When the server reads otherwise by the time the owner agreed (work appeared on it, another
	// machine took its name), nothing is deleted and the owner is asked again for what is there now.
	for range deleteCards {
		view, p, f := l.Deletion(ctx, lang, ref)
		if f != nil {
			return proto.TextResult(f.Text(lang), true)
		}
		input, _ := json.Marshal(map[string]any{"action": actDelete, "extension": ref.Extension, "provider": ref.Provider, "account": ref.Account,
			"instance": ref.Instance, "machine": view.MachineID, "unsaved": view.Deletion.Unsaved, "safety": wire.CloudSafetyDestructive})
		if ok, refused := l.host.Approve(ctx, session, view.MachineID, l.deleteCard(l.host.UserLang(), p, view), input, DeleteClass(view.Deletion.Unsaved)); !ok {
			return refused
		}
		out, f := l.Delete(ctx, lang, actorTool, wire.CloudDeleteRequest{Extension: ref.Extension, Provider: ref.Provider, Account: ref.Account,
			Instance: ref.Instance, Confirm: true, Acknowledge: string(ref.Instance), AcceptUnsaved: view.Deletion.Unsaved != wire.CloudUnsavedNo,
			RequestID: requestID()}, &view)
		switch {
		case f == nil:
			return toolJSON(out)
		case f.code != CodeChanged && f.code != CodeUnsavedNotAccepted:
			return proto.TextResult(f.Text(lang), true)
		}
	}
	return proto.TextResult("changed: the server kept changing while the user was asked, so nothing was deleted. Read cloud_hosts again before asking once more.", true)
}

// deleteCards is how often one delete asks the owner again because the server changed meanwhile.
const deleteCards = 3

// ActionClass is the owner's decision class of the card of an action on a bound instance. A custom action a manifest
// declares destructive is the owner's in person: what it destroys is the extension's own word, so no mode answers
// that card for the owner. Every other action keeps the class the cloud actions have had.
func ActionClass(custom bool, safety wire.CloudSafety) proto.DecisionClass {
	if custom && safety == wire.CloudSafetyDestructive {
		return proto.DecisionInPerson
	}
	return proto.DecisionIrreversible
}

// BillingLine is what a start's card says of the cost, in lang: the provider's own line, marked as the provider's,
// or that the cost is unknown when it gave none.
func BillingLine(lang i18n.Lang, provider string, inst wire.CloudInstance) string {
	if inst.Billing == "" {
		return i18n.T(lang, messages+"card_cost_unknown")
	}
	return i18n.T(lang, messages+"card_billing", i18n.Args{"name": provider, "text": inst.Billing})
}

// says are a provider's own lines for a card, each marked as the provider's, so that none reads as a line of the hub.
func says(lang i18n.Lang, p Provider, in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		out = append(out, i18n.T(lang, messages+"card_provider_says", i18n.Args{"name": p.name, "text": s}))
	}
	return out
}

// createCard is the create card in lang: the provider and account, the offer and its size, whether it is charged and
// what it draws on, when it stops and is deleted by itself, and the provider's notes.
func (l *Lifecycle) createCard(lang i18n.Lang, p Provider, o wire.CloudOffer, name string) string {
	tr := func(key string, args i18n.Args) string { return i18n.T(lang, messages+key, args) }
	card := []string{tr("card_create", i18n.Args{"provider": p.name, "account": string(o.Account), "title": o.Title})}
	if name != "" {
		card = append(card, tr("card_create_name", i18n.Args{"name": name}))
	}
	if s := o.Spec; s != nil && (s.Cpu > 0 || s.MemoryMb > 0 || s.DiskGb > 0) {
		card = append(card, tr("card_create_spec", i18n.Args{"cpu": strconv.FormatFloat(s.Cpu, 'f', -1, 64),
			"memory": strconv.FormatFloat(float64(s.MemoryMb)/1024, 'f', -1, 64), "disk": strconv.FormatInt(s.DiskGb, 10)}))
	}
	cost := tr("card_cost_"+string(o.Cost), nil)
	if o.CostDetail != "" {
		cost += " " + o.CostDetail
	}
	card = append(card, cost)
	if o.IdleStopMinutes > 0 {
		card = append(card, tr("card_idle_stop", i18n.Args{"minutes": strconv.Itoa(o.IdleStopMinutes)}))
	}
	switch m := o.ExpiresAfterMinutes; {
	case m >= 1440:
		card = append(card, tr("card_expires_days", i18n.Args{"days": strconv.Itoa(m / 1440)}))
	case m > 0:
		card = append(card, tr("card_expires_minutes", i18n.Args{"minutes": strconv.Itoa(m)}))
	default:
		card = append(card, tr("card_keeps", nil))
	}
	return strings.Join(append(card, says(lang, p, o.Notes)...), "\n")
}

// deleteCard is the delete card in lang, worded as destructive: the instance and its provider, the computer that runs
// on it, whether it holds unsaved work as far as the provider can tell, and the provider's warnings.
func (l *Lifecycle) deleteCard(lang i18n.Lang, p Provider, v wire.CloudDeletionView) string {
	inst := v.Host.Instance
	instance := string(inst.ID)
	if inst.DisplayName != "" && inst.DisplayName != instance {
		instance = inst.DisplayName + " (" + instance + ")"
	}
	card := []string{i18n.T(lang, messages+"card_delete", i18n.Args{"instance": instance, "provider": p.name, "account": string(inst.Account)})}
	if s := inst.Spec; s != nil && (s.Cpu > 0 || s.MemoryMb > 0 || s.DiskGb > 0) {
		card = append(card, i18n.T(lang, messages+"card_create_spec", i18n.Args{"cpu": strconv.FormatFloat(s.Cpu, 'f', -1, 64),
			"memory": strconv.FormatFloat(float64(s.MemoryMb)/1024, 'f', -1, 64), "disk": strconv.FormatInt(s.DiskGb, 10)}))
	}
	if v.MachineID != "" {
		card = append(card, i18n.T(lang, messages+"card_delete_machine", i18n.Args{"machine": l.host.MachineName(v.MachineID)}))
	}
	unsaved := i18n.T(lang, messages+"card_unsaved_"+string(v.Deletion.Unsaved))
	if v.Deletion.Detail != "" {
		unsaved += " " + v.Deletion.Detail
	}
	return strings.Join(append(append(card, unsaved), says(lang, p, v.Deletion.Warnings)...), "\n")
}
