package cloudhost

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
)

// How long each lifecycle call waits on the program.
const (
	offersTimeout   = 20 * time.Second
	instanceTimeout = 15 * time.Second
	createTimeout   = 45 * time.Second
	deletionTimeout = 15 * time.Second
	deleteTimeout   = 30 * time.Second
)

const (
	offersMost = 50
	notesMost  = 6
	noteMost   = 200
	wordsMost  = 199

	auditCreate = "cloud_create"
	auditDelete = "cloud_delete"
	actCreate   = "create"
	actDelete   = "delete"

	outcomeDone     = "done"
	outcomeAccepted = "accepted"
	outcomeRefused  = "refused"
	outcomeFailed   = "failed"
)

// Lifecycle creates and deletes cloud hosts for the routes and the assistant's tools, which share its functions, so
// the gates, the re-checks and the audit are written once. Core names no vendor and no price: an offer says free, paid
// or unknown, and only an offer that says free is created without the person accepting its cost.
type Lifecycle struct{ host Host }

// New is the lifecycle over the manager.
func New(host Host) *Lifecycle { return &Lifecycle{host: host} }

// requestID is a new id for one request to a program.
func requestID() wire.CloudRequestID {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return wire.CloudRequestID(hex.EncodeToString(b[:]))
}

// lines are a provider's lines, each on one line and clipped, without the empty ones.
func lines(in []string) []string {
	var out []string
	for _, s := range in {
		if s = Line(s, noteMost); s != "" && len(out) < notesMost {
			out = append(out, s)
		}
	}
	return out
}

// checkOffer is o as the hub passes it on: text on one line and clipped, the link only when it is https without
// credentials.
func checkOffer(o wire.CloudOffer) wire.CloudOffer {
	o.Title = Line(o.Title, ShortTextMost)
	o.CostDetail = Line(o.CostDetail, TextMost)
	o.Blocked = Line(o.Blocked, TextMost)
	o.Notes = lines(o.Notes)
	o.Spec = CheckSpec(o.Spec)
	if !Link(o.URL) {
		o.URL = ""
	}
	return o
}

// hasControl reports a control character in any of a request's own words.
func hasControl(words ...string) bool {
	return slices.ContainsFunc(words, func(s string) bool { return strings.IndexFunc(s, unicode.IsControl) >= 0 })
}

// provider is the enabled provider (extension, id), found through the names the manager answers.
func (l *Lifecycle) provider(extension string, id wire.CloudProviderID) (Provider, *Failure) {
	for _, p := range l.host.Providers() {
		if p.extension == extension && p.id == id {
			return p, nil
		}
	}
	return Provider{}, fail(http.StatusNotFound, CodeNotFound, "no_provider")
}

// offerList asks p what it can create now (cloud.offers) and re-checks each offer, dropping a second answer for the
// same account and id and one without a title. supported is false for a program without the method.
func (l *Lifecycle) offerList(ctx context.Context, lang i18n.Lang, p Provider, refresh bool) (offers []wire.CloudOffer, supported bool, f *Failure) {
	var list wire.CloudOfferList
	params := wire.CloudOffersParams{Contribution: string(p.id), Locale: string(lang), Refresh: refresh}
	if f := l.host.Call(ctx, p, offersTimeout, "cloud.offers", params, "CloudOfferList", &list); f != nil {
		if f.missing {
			return nil, false, nil
		}
		return nil, true, f
	}
	if len(list.Offers) > offersMost {
		return nil, true, fail(http.StatusBadGateway, "plugin_failed", "bad_answer", i18n.Args{"name": p.name})
	}
	for _, o := range list.Offers {
		o = checkOffer(o)
		if o.Title == "" || slices.ContainsFunc(offers, func(x wire.CloudOffer) bool { return x.Account == o.Account && x.ID == o.ID }) {
			continue
		}
		offers = append(offers, o)
	}
	return offers, true, nil
}

// Offers is what every enabled provider can create now. A provider without cloud.offers is left out; one that failed
// is in problems and the others are listed all the same.
func (l *Lifecycle) Offers(ctx context.Context, lang i18n.Lang, refresh bool) wire.CloudOffers {
	out := wire.CloudOffers{Offers: []wire.CloudHostOffer{}, Problems: []wire.CloudProviderProblem{}}
	providers := l.host.Providers()
	type answer struct {
		offers []wire.CloudOffer
		f      *Failure
	}
	answers := make([]answer, len(providers))
	var wg sync.WaitGroup
	for i, p := range providers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i].offers, _, answers[i].f = l.offerList(ctx, lang, p, refresh)
		}()
	}
	wg.Wait()
	for i, p := range providers {
		if f := answers[i].f; f != nil {
			out.Problems = append(out.Problems, wire.CloudProviderProblem{Extension: p.extension, Provider: p.id, ProviderName: p.name,
				Code: f.code, Error: wire.CloudMessage(i18n.Localize(f.err, lang))})
			continue
		}
		for _, o := range answers[i].offers {
			out.Offers = append(out.Offers, wire.CloudHostOffer{Extension: p.extension, Provider: p.id, ProviderName: p.name, Vendor: p.vendor, Offer: o})
		}
	}
	return out
}

// offer is the offer (account, id) of a provider as it is now.
func (l *Lifecycle) offer(ctx context.Context, lang i18n.Lang, extension string, provider wire.CloudProviderID, account wire.CloudAccountID, id wire.CloudOfferID) (Provider, wire.CloudOffer, *Failure) {
	p, f := l.provider(extension, provider)
	if f != nil {
		return p, wire.CloudOffer{}, f
	}
	offers, supported, f := l.offerList(ctx, lang, p, true)
	if f != nil {
		return p, wire.CloudOffer{}, f
	}
	if !supported {
		return p, wire.CloudOffer{}, fail(http.StatusUnprocessableEntity, CodeUnsupported, "no_offer", i18n.Args{"name": p.name})
	}
	i := slices.IndexFunc(offers, func(o wire.CloudOffer) bool { return o.Account == account && o.ID == id })
	if i < 0 {
		return p, wire.CloudOffer{}, fail(http.StatusNotFound, CodeNotFound, "no_offer", i18n.Args{"name": p.name})
	}
	return p, offers[i], nil
}

// outcomeOf is how a failed write is audited: refused when the provider or the hub said no, failed otherwise.
func outcomeOf(f *Failure, refusals ...string) string {
	if f.code == CodeRefused || f.code == CodeUnsupported || slices.Contains(refusals, f.code) {
		return outcomeRefused
	}
	return outcomeFailed
}

// refusedBy is the failure for a provider's own refusal, with its one line as the detail.
func refusedBy(p Provider, message string) *Failure {
	f := fail(http.StatusUnprocessableEntity, CodeRefused, "refused", i18n.Args{"name": p.name})
	f.detail = Line(message, wordsMost)
	return f
}

// Create creates an instance of a provider's offer, after the hub's checks and gate. The offer is read from the
// provider now: one it no longer answers is not_found, one it says cannot be created from here is offer_blocked, and
// one whose cost is not the cost the request named is cost_changed, so what a person agreed to is what is asked. An
// offer that is not free also needs in.AcceptCost. Only then the confirm gate: a request without in.Confirm asked the
// program for that read only. Every create that passed the gate is audited by actor, whatever its outcome, and runs on
// to its answer when the client goes away. The request id is the caller's when it gave one, so a retry of the same
// request is answered by the program's record instead of a second instance.
func (l *Lifecycle) Create(ctx context.Context, lang i18n.Lang, actor string, in wire.CloudCreateRequest) (wire.CloudCreateOutcome, *Failure) {
	return l.create(ctx, lang, actor, in, in.RequestID != "")
}

// create is Create; mayRetry says the request id is the caller's own, so the request may be a retry of an earlier one.
func (l *Lifecycle) create(ctx context.Context, lang i18n.Lang, actor string, in wire.CloudCreateRequest, mayRetry bool) (wire.CloudCreateOutcome, *Failure) {
	none := wire.CloudCreateOutcome{}
	if raw, err := json.Marshal(in); err != nil || wire.ValidateJSON("CloudCreateRequest", raw) != nil ||
		hasControl(in.Name, string(in.Account), string(in.Offer), string(in.RequestID)) {
		return none, fail(http.StatusBadRequest, CodeBadRequest, "bad_request")
	}
	// A confirmed request that names its own id may be a retry of one whose answer was lost: what that made is looked
	// for first, since by now its offer may read as used up. The program creates nothing on this call.
	if in.Confirm && mayRetry {
		if found, ok := l.found(ctx, lang, in); ok {
			return found, nil
		}
	}
	p, offer, f := l.offer(ctx, lang, in.Extension, in.Provider, in.Account, in.Offer)
	if f != nil {
		return none, f
	}
	switch {
	case offer.Blocked != "":
		f := fail(http.StatusUnprocessableEntity, CodeOfferBlocked, "offer_blocked", i18n.Args{"name": p.name})
		f.detail = offer.Blocked
		return none, f
	case in.Cost != offer.Cost:
		return none, fail(http.StatusConflict, CodeCostChanged, "cost_changed")
	case offer.Cost != wire.CloudCostFree && !in.AcceptCost:
		return none, fail(http.StatusBadRequest, CodeCostNotAccepted, "cost_not_accepted")
	case !in.Confirm:
		gate := fail(http.StatusBadRequest, CodeConfirmFirst, "confirmation_required")
		gate.safety = wire.CloudSafetyConfirm
		return none, gate
	}
	wctx := context.WithoutCancel(ctx)
	var made wire.CloudInstanceID
	done := func(outcome string) {
		l.host.Audit(wctx, auditCreate, actor, p, "", made, actCreate, wire.CloudSafetyConfirm, outcome)
	}
	rid := in.RequestID
	if rid == "" {
		rid = requestID()
	}
	// The cost the person agreed to goes with the request: the program reads the offer once more, and creates nothing
	// when it reads another cost.
	params := wire.CloudCreateParams{Contribution: string(p.id), Locale: string(lang), Account: in.Account, Offer: in.Offer,
		Cost: offer.Cost, Name: in.Name, RequestID: rid}
	var res wire.CloudCreateResult
	f = l.host.Call(wctx, p, createTimeout, "cloud.create", params, "CloudCreateResult", &res)
	switch {
	case f != nil && f.missing:
		f = fail(http.StatusUnprocessableEntity, CodeUnsupported, "no_offer", i18n.Args{"name": p.name})
	case f == nil && res.Status == wire.CloudActionStatusRefused:
		f = refusedBy(p, res.Message)
	}
	if f != nil {
		done(outcomeOf(f, string(wire.CloudErrorCodeCapacity)))
		return none, f
	}
	out := wire.CloudCreateOutcome{Status: res.Status, Message: Line(res.Message, TextMost)}
	if res.Instance != nil && res.Instance.Account == in.Account {
		host := l.host.View(wctx, p, *res.Instance)
		out.Host, made = &host, host.Instance.ID
	}
	done(string(res.Status))
	return out, nil
}

// found is what an earlier try of in's request id made, asked of the program with find_only: it creates nothing.
func (l *Lifecycle) found(ctx context.Context, lang i18n.Lang, in wire.CloudCreateRequest) (wire.CloudCreateOutcome, bool) {
	p, f := l.provider(in.Extension, in.Provider)
	if f != nil {
		return wire.CloudCreateOutcome{}, false
	}
	params := wire.CloudCreateParams{Contribution: string(p.id), Locale: string(lang), Account: in.Account, Offer: in.Offer,
		Cost: in.Cost, Name: in.Name, RequestID: in.RequestID, FindOnly: true}
	var res wire.CloudCreateResult
	if f := l.host.Call(ctx, p, createTimeout, "cloud.create", params, "CloudCreateResult", &res); f != nil ||
		res.Status == wire.CloudActionStatusRefused || res.Instance == nil || res.Instance.Account != in.Account {
		return wire.CloudCreateOutcome{}, false
	}
	host := l.host.View(ctx, p, *res.Instance)
	return wire.CloudCreateOutcome{Status: res.Status, Host: &host, Message: Line(res.Message, TextMost)}, true
}

// Deletion is what deleting ref would lose: the instance read from its provider now, the provider's own reading
// (cloud.deletion) and the computer bound to it. A provider without cloud.deletion cannot delete: unsupported.
func (l *Lifecycle) Deletion(ctx context.Context, lang i18n.Lang, ref wire.CloudHostRef) (wire.CloudDeletionView, Provider, *Failure) {
	none := wire.CloudDeletionView{}
	if raw, err := json.Marshal(ref); err != nil || wire.ValidateJSON("CloudHostRef", raw) != nil || hasControl(string(ref.Account), string(ref.Instance)) {
		return none, Provider{}, fail(http.StatusBadRequest, CodeBadRequest, "bad_request")
	}
	p, f := l.provider(ref.Extension, ref.Provider)
	if f != nil {
		return none, p, f
	}
	iref := wire.CloudInstanceRef{Account: ref.Account, ID: ref.Instance}
	var inst wire.CloudInstance
	read := wire.CloudInstanceParams{Contribution: string(p.id), Locale: string(lang), Instance: iref, Refresh: true}
	if f := l.host.Call(ctx, p, instanceTimeout, "cloud.instance", read, "CloudInstance", &inst); f != nil {
		return none, p, f
	}
	if inst.Account != iref.Account || inst.ID != iref.ID {
		return none, p, fail(http.StatusBadGateway, "plugin_failed", "bad_answer", i18n.Args{"name": p.name})
	}
	var del wire.CloudDeletion
	params := wire.CloudDeletionParams{Contribution: string(p.id), Locale: string(lang), Instance: iref}
	if f := l.host.Call(ctx, p, deletionTimeout, "cloud.deletion", params, "CloudDeletion", &del); f != nil {
		if f.missing {
			f = fail(http.StatusUnprocessableEntity, CodeUnsupported, "unsupported")
		}
		return none, p, f
	}
	del.Detail, del.Warnings = Line(del.Detail, TextMost), lines(del.Warnings)
	host := l.host.View(ctx, p, inst)
	return wire.CloudDeletionView{Host: host, Deletion: del, MachineID: host.MachineID}, p, nil
}

// Delete deletes an instance behind the destructive gate: in.Confirm and in.Acknowledge equal to the instance's id,
// and in.AcceptUnsaved unless the provider reads no unsaved work on it (yes and unknown are held alike: unknown is
// never taken for no). Before the gate's verdict the instance and what a delete would lose are read from the provider
// now, so an instance that is gone, or a provider that cannot delete, is refused without a card. The program hears of
// the delete only after the gate passed; it is audited by actor whatever its outcome and runs on when the client goes
// away. The binding of a computer to the deleted instance stays, as the user's own statement, and says the server is
// gone. shown, when a person agreed to a card, is what that card showed: an instance that reads otherwise now (another
// size, state or name under the same id, other unsaved work, another computer) is not deleted, so the card is asked
// again for what is there.
func (l *Lifecycle) Delete(ctx context.Context, lang i18n.Lang, actor string, in wire.CloudDeleteRequest, shown *wire.CloudDeletionView) (wire.CloudActionOutcome, *Failure) {
	none := wire.CloudActionOutcome{}
	if raw, err := json.Marshal(in); err != nil || wire.ValidateJSON("CloudDeleteRequest", raw) != nil || hasControl(string(in.RequestID)) {
		return none, fail(http.StatusBadRequest, CodeBadRequest, "bad_request")
	}
	view, p, f := l.Deletion(ctx, lang, wire.CloudHostRef{Extension: in.Extension, Provider: in.Provider, Account: in.Account, Instance: in.Instance})
	if f != nil {
		return none, f
	}
	if shown != nil && !sameShown(*shown, view) {
		return none, fail(http.StatusConflict, CodeChanged, "changed")
	}
	var gate *Failure
	switch {
	case !in.Confirm:
		gate = fail(http.StatusBadRequest, CodeConfirmFirst, "confirmation_required")
	case in.Acknowledge != string(in.Instance):
		gate = fail(http.StatusBadRequest, CodeAcknowledge, "acknowledgement_required")
	case view.Deletion.Unsaved != wire.CloudUnsavedNo && !in.AcceptUnsaved:
		gate = fail(http.StatusBadRequest, CodeUnsavedNotAccepted, "unsaved_not_accepted")
	}
	if gate != nil {
		gate.safety = wire.CloudSafetyDestructive
		return none, gate
	}
	wctx := context.WithoutCancel(ctx)
	done := func(outcome string) {
		l.host.Audit(wctx, auditDelete, actor, p, view.MachineID, in.Instance, actDelete, wire.CloudSafetyDestructive, outcome)
	}
	rid := in.RequestID
	if rid == "" {
		rid = requestID()
	}
	params := wire.CloudDeleteParams{Contribution: string(p.id), Locale: string(lang),
		Instance: wire.CloudInstanceRef{Account: in.Account, ID: in.Instance}, RequestID: rid}
	var res wire.CloudActionResult
	f = l.host.Call(wctx, p, deleteTimeout, "cloud.delete", params, "CloudActionResult", &res)
	switch {
	case f != nil && f.missing:
		f = fail(http.StatusUnprocessableEntity, CodeUnsupported, "unsupported")
	case f == nil && res.Status == wire.CloudActionStatusRefused:
		f = refusedBy(p, res.Message)
	}
	if f != nil {
		done(outcomeOf(f, string(wire.CloudErrorCodeInvalidState)))
		return none, f
	}
	if view.MachineID != "" {
		l.host.Forget(view.MachineID)
	}
	done(string(res.Status))
	return wire.CloudActionOutcome{Status: res.Status, Message: Line(res.Message, TextMost)}, nil
}

// sameShown reports whether now is the instance a card showed: the same name, state and size, and the same computer.
// Unsaved work that appeared since is the unsaved gate's to stop: the card's agreement covers only what it said.
func sameShown(shown, now wire.CloudDeletionView) bool {
	a, b := shown.Host.Instance, now.Host.Instance
	size := func(s *wire.CloudSpec) wire.CloudSpec {
		if s == nil {
			return wire.CloudSpec{}
		}
		return *s
	}
	return a.DisplayName == b.DisplayName && a.State == b.State && size(a.Spec) == size(b.Spec) && shown.MachineID == now.MachineID
}

// answer writes a lifecycle route's outcome: the failure, or 200 (202 when the vendor only took the request).
func answer(w http.ResponseWriter, lang i18n.Lang, out any, status wire.CloudActionStatus, f *Failure) {
	if f != nil {
		f.write(w, lang)
		return
	}
	if status == wire.CloudActionStatusAccepted {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusAccepted)
	}
	apierr.WriteJSON(w, out)
}

// read reads a route's body held to def into in; it answers 400 itself when the body does not hold.
func (l *Lifecycle) read(w http.ResponseWriter, r *http.Request, def string, in any) (lang i18n.Lang, actor string, ok bool) {
	lang, actor = l.host.Request(r)
	if !Body(w, r, def, in) {
		fail(http.StatusBadRequest, CodeBadRequest, "bad_request").write(w, lang)
		return lang, actor, false
	}
	return lang, actor, true
}

// GetOffers: GET /api/v1/extensions/-/cloud/offers?refresh=1 → wire.CloudOffers.
func (l *Lifecycle) GetOffers(w http.ResponseWriter, r *http.Request) {
	lang, _ := l.host.Request(r)
	apierr.WriteJSON(w, l.Offers(r.Context(), lang, Refresh(r)))
}

// PostCreate: POST /api/v1/extensions/-/cloud/hosts wire.CloudCreateRequest → wire.CloudCreateOutcome.
func (l *Lifecycle) PostCreate(w http.ResponseWriter, r *http.Request) {
	var in wire.CloudCreateRequest
	if lang, actor, ok := l.read(w, r, "CloudCreateRequest", &in); ok {
		out, f := l.Create(r.Context(), lang, actor, in)
		answer(w, lang, out, out.Status, f)
	}
}

// PostDeletion: POST /api/v1/extensions/-/cloud/hosts/deletion wire.CloudHostRef → wire.CloudDeletionView.
func (l *Lifecycle) PostDeletion(w http.ResponseWriter, r *http.Request) {
	var in wire.CloudHostRef
	if lang, _, ok := l.read(w, r, "CloudHostRef", &in); ok {
		out, _, f := l.Deletion(r.Context(), lang, in)
		answer(w, lang, out, "", f)
	}
}

// PostDelete: POST /api/v1/extensions/-/cloud/hosts/delete wire.CloudDeleteRequest → wire.CloudActionOutcome.
func (l *Lifecycle) PostDelete(w http.ResponseWriter, r *http.Request) {
	var in wire.CloudDeleteRequest
	if lang, actor, ok := l.read(w, r, "CloudDeleteRequest", &in); ok {
		out, f := l.Delete(r.Context(), lang, actor, in, nil)
		answer(w, lang, out, out.Status, f)
	}
}
