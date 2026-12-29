package cloudkit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// MarkerPrefix starts the marker of every instance a provider made for Persona. An adapter puts the marker where the
// vendor keeps it with the instance (its name, a label, its metadata), so that what was made can be found again from
// the vendor alone: after a lost answer, after this program restarted, and to count what is already there.
const MarkerPrefix = "persona-"

// Bounds of the lifecycle answers (cloud.schema.json).
const (
	MaxOffers     = 50
	maxOfferID    = 128
	maxOfferTitle = 80
	maxNotes      = 6
	maxNote       = 200
	// DefaultMaxManaged is how many instances made for Persona an account may hold at once.
	DefaultMaxManaged = 1
)

// Marker is the marker of the instance a create with this request id makes: the same for every retry of the request,
// in this run of the program or a later one, and nothing of the id itself.
func Marker(id wire.CloudRequestID) string {
	sum := sha256.Sum256([]byte(id))
	return MarkerPrefix + hex.EncodeToString(sum[:6])
}

// CreateRequest is one cloud.create as an adapter hears it, after the Provider found nothing made for it yet.
type CreateRequest struct {
	Account wire.CloudAccountID
	Offer   wire.CloudOffer // as the adapter's own Offers answered it just now
	Name    string          // what the person calls it; may be empty
	// Marker must be stored with the instance so that Managed answers it again.
	Marker string
	// RequestID is the hub's idempotency key, for a vendor that takes one of its own.
	RequestID wire.CloudRequestID
	Locale    string
}

// Offerer is an adapter that says what it can create now. An offer whose cost the adapter cannot read is unknown,
// never free; one the vendor will not create from here carries Blocked and the vendor's page.
type Offerer interface {
	Offers(ctx context.Context) ([]wire.CloudOffer, error)
}

// Creator is an adapter that creates instances.
type Creator interface {
	Offerer
	// Managed lists the account's instances that carry a marker (MarkerPrefix) with each one's marker, read from the
	// vendor now and to the end: an adapter that stops reading at a page limit answers an error, not what it read so
	// far. An error means it cannot say: the Provider then creates nothing, since "none" was not established.
	Managed(ctx context.Context, account wire.CloudAccountID) ([]ManagedInstance, error)
	// Create makes one instance. made is what the vendor's own answer to this call named, as soon as it named one,
	// also when a later step failed (err then says what). An adapter never fills made from a search: the Provider
	// removes a half-made instance only when this call's answer named it.
	Create(ctx context.Context, r CreateRequest) (made wire.CloudInstance, err error)
}

// Resender is a Creator whose vendor takes the request id as an idempotency key of its own: sending the same create
// again cannot make a second instance. For such a vendor a create whose outcome is unknown is sent again with the same
// id; for any other it is only looked for.
type Resender interface {
	CreateIsIdempotent() bool
}

// ManagedInstance is an instance made for Persona and the marker it carries.
type ManagedInstance struct {
	Marker   string
	Instance wire.CloudInstance
}

// Deleter is an adapter that deletes instances.
type Deleter interface {
	// Deletion says what a delete would lose, read from the vendor now. Unknown when the vendor does not say.
	Deletion(ctx context.Context, ref wire.CloudInstanceRef) (wire.CloudDeletion, error)
	// Delete removes the instance and what is stored on it: done when it is gone, accepted when the vendor is at it,
	// not_found when there is no such instance.
	Delete(ctx context.Context, ref wire.CloudInstanceRef, id wire.CloudRequestID) (wire.CloudActionResult, error)
}

// SetMaxManaged sets how many instances made for Persona an account may hold at once (at least 1).
func (p *Provider) SetMaxManaged(n int) {
	if n < 1 {
		n = 1
	}
	p.mu.Lock()
	p.maxManaged = n
	p.mu.Unlock()
}

// lifecycle is the record of one lifecycle request id: what was asked, and its answer once done is closed.
type lifecycle struct {
	key  string
	done chan struct{}
	res  any
	err  *Error
	// again: the try decided nothing, so the same id is asked anew instead of being answered from this record.
	again bool
}

// once runs a lifecycle write at most once per request id: a second call with the same id and the same request waits
// for the first and answers what it answered. One that decided nothing is asked again: a transient failure, an
// unknown outcome, and a create that was refused, since a refusal changed nothing and its reason may pass (the account
// is held for some minutes, it holds its share until something is deleted).
func (p *Provider) once(ctx context.Context, id wire.CloudRequestID, key string, run func() (any, *Error)) (any, *Error) {
	for {
		p.mu.Lock()
		if p.lifecycles == nil {
			p.lifecycles = map[wire.CloudRequestID]*lifecycle{}
		}
		if len(p.lifecycles) >= maxRecords {
			for old, r := range p.lifecycles {
				select {
				case <-r.done:
					delete(p.lifecycles, old)
				default:
				}
			}
		}
		r, ok := p.lifecycles[id]
		if !ok {
			r = &lifecycle{key: key, done: make(chan struct{})}
			p.lifecycles[id] = r
			p.mu.Unlock()
			r.res, r.err = run()
			p.forget()
			refused, _ := r.res.(wire.CloudCreateResult)
			r.again = r.err != nil && (r.err.Transient || r.err.Unsettled) || r.err == nil && refused.Status == wire.CloudActionStatusRefused
			if r.again {
				p.mu.Lock()
				delete(p.lifecycles, id)
				p.mu.Unlock()
			}
			close(r.done)
			return r.res, r.err
		}
		p.mu.Unlock()
		if r.key != key {
			return nil, Failed("%s", T(Locale(ctx), "This request id was already used for another request.", "这个请求编号已用于另一个请求。"))
		}
		select {
		case <-r.done:
		case <-ctx.Done():
			return nil, AsError(ctx.Err())
		}
		if r.again {
			continue // the first try decided nothing and its record is gone: this call asks itself
		}
		return r.res, r.err
	}
}

func (p *Provider) lines(in []string) []string {
	var out []string
	for _, s := range in {
		if s = OneLine(p.redact.Redact(s), maxNote); s != "" && len(out) < maxNotes {
			out = append(out, s)
		}
	}
	return out
}

// cleanOffer is o within the schema's limits and without credentials; ok is false for one that cannot be named.
func (p *Provider) cleanOffer(o wire.CloudOffer) (wire.CloudOffer, bool) {
	if !validID(string(o.Account), maxAccountID) || !validID(string(o.ID), maxOfferID) ||
		p.redact.carriesSecret(string(o.Account)) || p.redact.carriesSecret(string(o.ID)) {
		return o, false
	}
	o.Title = OneLine(p.redact.Redact(o.Title), maxOfferTitle)
	if o.Title == "" {
		return o, false
	}
	if !o.Cost.Valid() {
		o.Cost = wire.CloudCostUnknown
	}
	o.CostDetail = OneLine(p.redact.Redact(o.CostDetail), maxStateDetail)
	o.Blocked = OneLine(p.redact.Redact(o.Blocked), maxStateDetail)
	o.Notes = p.lines(o.Notes)
	o.URL = HTTPSURL(o.URL, maxConsoleURL)
	if o.URL != p.redact.Redact(o.URL) {
		o.URL = ""
	}
	o.IdleStopMinutes, o.ExpiresAfterMinutes = max(o.IdleStopMinutes, 0), max(o.ExpiresAfterMinutes, 0)
	if o.Spec != nil {
		s := *o.Spec
		s.Size, s.Arch, s.OS = OneLine(s.Size, maxSize), OneLine(s.Arch, maxArch), OneLine(s.OS, maxOS)
		s.Cpu, s.MemoryMb, s.DiskGb = finite(s.Cpu, maxCPU), max(s.MemoryMb, 0), max(s.DiskGb, 0)
		o.Spec = &s
	}
	return o, true
}

// offers are the adapter's offers, cleaned, each account and id once.
func (p *Provider) offers(ctx context.Context) ([]wire.CloudOffer, *Error) {
	o, ok := p.adapter.(Offerer)
	if !ok {
		return nil, nil
	}
	list, err := o.Offers(ctx)
	if err != nil {
		return nil, AsError(err)
	}
	var out []wire.CloudOffer
	seen := map[[2]string]bool{}
	for _, in := range list {
		c, ok := p.cleanOffer(in)
		k := [2]string{string(c.Account), string(c.ID)}
		if !ok || seen[k] || len(out) >= MaxOffers {
			continue
		}
		seen[k] = true
		out = append(out, c)
	}
	return out, nil
}

// Offers is cloud.offers: unknown_method for an adapter that creates nothing, so the hub offers nothing for it.
func (p *Provider) Offers(ctx context.Context, params wire.CloudOffersParams) (wire.CloudOfferList, error) {
	if _, ok := p.adapter.(Offerer); !ok {
		return wire.CloudOfferList{}, ext.UnknownMethod("offers")
	}
	list, err := p.offers(WithLocale(ctx, params.Locale))
	if err != nil {
		return wire.CloudOfferList{}, p.fail(err)
	}
	return wire.CloudOfferList{Offers: list}, nil
}

// Create is cloud.create. params.Cost is the cost the person agreed to: when the adapter's own reading of the offer
// is another cost now, nothing is created. With params.FindOnly nothing is created at all: the answer is what an
// earlier try of the request id made, or refused. One create runs per account at a time, from reading what exists to the end of the create,
// so two requests cannot both find nothing and both create; waiting for the turn ends with the request. In order: the
// offer must be one the adapter answers now and not blocked; the account's instances made for Persona are read from
// the vendor, and when that read fails nothing is created; an instance that carries this request's marker is the
// answer (the first answer was lost, or the program restarted since); a request whose earlier try ended without a
// known outcome only looks, and answers that it is still unknown when the vendor does not list it yet, since a list
// may lag behind a create (a vendor that takes the request id as its own idempotency key is sent the same create
// again instead); an account with such a try of another request waits until the list can be trusted; an account that
// already holds its share is refused, naming what is there; only then the adapter creates. When the adapter's create
// names what the vendor made and then fails, that one instance is removed again; an instance this call's answer did
// not name is never removed, whatever a search finds.
func (p *Provider) Create(ctx context.Context, params wire.CloudCreateParams) (wire.CloudCreateResult, error) {
	loc := params.Locale
	ctx = WithLocale(ctx, loc)
	c, ok := p.adapter.(Creator)
	if !ok {
		return wire.CloudCreateResult{}, ext.UnknownMethod("create")
	}
	if !validID(string(params.RequestID), maxRequestID) {
		return wire.CloudCreateResult{}, p.fail(Failed("%s", T(loc, "The request has no usable id.", "请求缺少可用的编号。")))
	}
	if !validID(string(params.Account), maxAccountID) || !validID(string(params.Offer), maxOfferID) {
		return wire.CloudCreateResult{}, p.fail(NotFound("%s", T(loc, "No such offer.", "没有这个方案。")))
	}
	name := OneLine(params.Name, maxRequestName)
	if !params.Cost.Valid() {
		return wire.CloudCreateResult{}, p.fail(Failed("%s", T(loc, "The request does not say which cost was agreed to.", "请求没有说明同意的是哪种费用。")))
	}
	key := strings.Join([]string{"create", string(params.Account), string(params.Offer), name}, "\x00")
	if params.FindOnly { // a look: never answered from, or kept in, the record of writes
		unlock, lerr := p.accounts.lock(ctx, params.Account)
		if lerr != nil {
			return wire.CloudCreateResult{}, p.fail(lerr)
		}
		defer unlock()
		res, err := p.create(ctx, c, params, name)
		if err != nil {
			return wire.CloudCreateResult{}, p.fail(err)
		}
		return res, nil
	}
	res, err := p.once(ctx, params.RequestID, key, func() (any, *Error) {
		unlock, lerr := p.accounts.lock(ctx, params.Account)
		if lerr != nil {
			e := *AsError(lerr)
			e.Transient = true // it never had its turn: nothing was asked of the vendor
			return nil, &e
		}
		defer unlock()
		r, e := p.create(ctx, c, params, name)
		return r, e
	})
	if err != nil {
		return wire.CloudCreateResult{}, p.fail(err)
	}
	return res.(wire.CloudCreateResult), nil
}

func createdResult(in wire.CloudInstance) wire.CloudCreateResult {
	status := wire.CloudActionStatusAccepted
	if in.State == wire.CloudInstanceStateRunning || in.State == wire.CloudInstanceStateStopped {
		status = wire.CloudActionStatusDone
	}
	return wire.CloudCreateResult{Status: status, Instance: &in}
}

// settled reports a create's failure after which the vendor certainly made nothing: the request never left, or the
// vendor answered it with a refusal. Any other failure (no answer, an answer that cannot be read, a server error)
// leaves the outcome unknown.
func settled(e *Error) bool {
	return e.Transient || e.Code != wire.CloudErrorCodeFailed
}

// stillUnknown is the answer to a request whose earlier try has no known outcome and is not listed by the vendor.
func stillUnknown(loc string) *Error {
	return &Error{Code: wire.CloudErrorCodeFailed, Unsettled: true, Message: T(loc,
		"Whether the earlier try of this request created a server is still unknown, and the vendor does not list one yet. Nothing more was created: check again in a few minutes.",
		"这个请求之前的一次尝试是否已创建服务器仍不确定，服务商目前也没有列出。没有再次创建：请几分钟后再查。")}
}

// create is one create with the account's turn held.
func (p *Provider) create(ctx context.Context, c Creator, params wire.CloudCreateParams, name string) (wire.CloudCreateResult, *Error) {
	loc, none := params.Locale, wire.CloudCreateResult{}
	refuse := func(en, zh string) (wire.CloudCreateResult, *Error) {
		return wire.CloudCreateResult{Status: wire.CloudActionStatusRefused, Message: OneLine(p.redact.Redact(T(loc, en, zh)), maxMessage)}, nil
	}
	unreadable := func(err error) (wire.CloudCreateResult, *Error) {
		return none, &Error{Code: wire.CloudErrorCodeFailed, Transient: true, Message: T(loc, "Nothing was created: ", "没有创建：") + err.Error() +
			T(loc, ". Without it an earlier create could be made twice.", "。没有它，之前的创建可能被重复执行。")}
	}
	marker := Marker(params.RequestID)
	earlier, tried, jerr := p.journal.get(marker, p.now())
	if jerr != nil {
		return unreadable(jerr)
	}
	if tried && earlier.State == attemptRejected {
		return none, Failed("%s", T(loc, "An earlier try of this request left the server "+string(earlier.Instance)+", which is not what was asked for and could not be removed. Delete it yourself.",
			"这个请求之前的一次尝试留下了服务器 "+string(earlier.Instance)+"，它不是所要求的规格，也没能删除。请手动删除。"))
	}
	// What this request already made is looked for before anything else: by now its offer may read as used up.
	managed, merr := c.Managed(ctx, params.Account)
	if merr != nil {
		e := *AsError(merr)
		e.Message = T(loc, "Could not check what already exists, so nothing was created: ", "无法确认已有的机器，所以没有创建：") + e.Message
		e.Transient = true // nothing was decided: the same request may be tried again
		return none, &e
	}
	for _, m := range managed {
		if m.Marker == marker && m.Instance.Account == params.Account {
			p.journal.drop(marker, p.now())
			return createdResult(p.cleanInstance(m.Instance)), nil
		}
	}
	if params.FindOnly {
		return refuse("No server made by this request was found.", "没有找到这个请求创建的服务器。")
	}
	offers, err := p.offers(ctx)
	if err != nil {
		return none, err
	}
	var offer *wire.CloudOffer
	for i := range offers {
		if offers[i].Account == params.Account && offers[i].ID == params.Offer {
			offer = &offers[i]
		}
	}
	r, resends := p.adapter.(Resender)
	resends = resends && r.CreateIsIdempotent()
	switch {
	case offer == nil:
		return none, NotFound("%s", T(loc, "No such offer.", "没有这个方案。"))
	case offer.Blocked != "" && tried && resends:
		// An earlier try of this request may be what used the offer up. The vendor answers the same key with what
		// that try made, or refuses in its own words: sending it again cannot make a second one.
	case offer.Blocked != "" && tried:
		// An earlier try of this request may be what used the offer up, without being listed yet.
		return none, stillUnknown(loc)
	case offer.Blocked != "":
		return wire.CloudCreateResult{Status: wire.CloudActionStatusRefused, Message: offer.Blocked}, nil
	case offer.Cost != params.Cost:
		// The person agreed to one cost and the offer reads as another now: that is not what they agreed to.
		return refuse("The cost of this offer is "+string(offer.Cost)+" now, not the "+string(params.Cost)+" that was agreed to. Nothing was created.",
			"这个方案现在的费用是 "+string(offer.Cost)+"，不是之前同意的 "+string(params.Cost)+"。没有创建。")
	}
	if tried && !resends {
		// The vendor may have made it without listing it yet: looking again later is safe, creating again is not.
		return none, stillUnknown(loc)
	}
	if !tried {
		left, held, jerr := p.journal.holds(params.Account, marker, p.now())
		if jerr != nil {
			return unreadable(jerr)
		}
		if held {
			minutes := strconv.Itoa(int(left.Minutes()) + 1)
			return refuse("An earlier create in this account has no known outcome yet. Try again in "+minutes+" minutes.",
				"这个账号下之前的一次创建结果还不确定。请在 "+minutes+" 分钟后再试。")
		}
		p.mu.Lock()
		most := max(p.maxManaged, DefaultMaxManaged)
		p.mu.Unlock()
		if len(managed) >= most {
			there := string(managed[0].Instance.ID)
			if n := managed[0].Instance.DisplayName; n != "" {
				there = n
			}
			return refuse("This account already holds a server Persona created ("+there+"). Delete it first, or use it.",
				"这个账号下已经有一台 Persona 创建的服务器（"+there+"）。请先删除它，或者直接使用它。")
		}
		// Written before the vendor is asked: a program that dies in between finds the attempt unsettled.
		if jerr := p.journal.put(marker, attempt{Account: params.Account, State: attemptUnsettled, At: p.now()}); jerr != nil {
			return none, &Error{Code: wire.CloudErrorCodeFailed, Transient: true, Message: T(loc,
				"The attempt could not be recorded, so nothing was created.", "无法记录这次尝试，所以没有创建。")}
		}
	}
	made, cerr := c.Create(ctx, CreateRequest{Account: params.Account, Offer: *offer, Name: name, Marker: marker,
		RequestID: params.RequestID, Locale: loc})
	if cerr == nil {
		if made.Account != params.Account || !validID(string(made.ID), maxInstanceID) {
			return none, &Error{Code: wire.CloudErrorCodeFailed, Unsettled: true,
				Message: T(loc, "The vendor did not say what it created.", "服务商没有说明它创建了什么。")}
		}
		p.journal.drop(marker, p.now())
		return createdResult(p.cleanInstance(made)), nil
	}
	e := *AsError(cerr)
	switch {
	case made.ID != "" && made.Account == params.Account:
		// Only what this call's own answer named is removed again.
		e.Transient = false
		d, deletes := p.adapter.(Deleter)
		var gone wire.CloudActionResult
		var derr error = Unsupported("no delete")
		if deletes {
			gone, derr = d.Delete(ctx, wire.CloudInstanceRef{Account: made.Account, ID: made.ID}, params.RequestID)
		}
		switch {
		case derr != nil && AsError(derr).Code != wire.CloudErrorCodeNotFound:
			_ = p.journal.put(marker, attempt{Account: params.Account, State: attemptRejected, Instance: made.ID, At: p.now()})
			e.Message += T(loc, " The half-made server "+string(made.ID)+" could not be removed: delete it yourself.",
				" 没建完的那台（"+string(made.ID)+"）没能删除，请手动删除。")
		case derr == nil && gone.Status == wire.CloudActionStatusAccepted:
			// The vendor only took the delete: it is on its way out, not gone.
			p.journal.drop(marker, p.now())
			e.Message += T(loc, " The half-made server "+string(made.ID)+" is being removed again.", " 没建完的那台（"+string(made.ID)+"）正在删除。")
		default:
			p.journal.drop(marker, p.now())
			e.Message += T(loc, " The half-made server was removed again.", " 没建完的那台已经删除。")
		}
	case settled(&e):
		p.journal.drop(marker, p.now())
	default:
		// No answer, or one that says nothing: the vendor may have made it. The attempt stays unsettled.
		e.Unsettled = true
	}
	return none, &e
}

// Deletion is cloud.deletion.
func (p *Provider) Deletion(ctx context.Context, params wire.CloudDeletionParams) (wire.CloudDeletion, error) {
	d, ok := p.adapter.(Deleter)
	if !ok {
		return wire.CloudDeletion{}, ext.UnknownMethod("deletion")
	}
	if !validRef(params.Instance) || p.secretRef(params.Instance) {
		return wire.CloudDeletion{}, p.fail(NotFound("%s", T(params.Locale, "No such server.", "没有这台服务器。")))
	}
	out, err := d.Deletion(WithLocale(ctx, params.Locale), params.Instance)
	if err != nil {
		return wire.CloudDeletion{}, p.fail(err)
	}
	if !out.Unsaved.Valid() {
		out.Unsaved = wire.CloudUnsavedUnknown
	}
	out.Detail, out.Warnings = OneLine(p.redact.Redact(out.Detail), maxStateDetail), p.lines(out.Warnings)
	return out, nil
}

// Delete is cloud.delete. An instance that is already gone is done: a delete whose answer was lost, asked again after
// this program restarted, finds nothing left to delete.
func (p *Provider) Delete(ctx context.Context, params wire.CloudDeleteParams) (wire.CloudActionResult, error) {
	loc := params.Locale
	ctx = WithLocale(ctx, loc)
	d, ok := p.adapter.(Deleter)
	if !ok {
		return wire.CloudActionResult{}, ext.UnknownMethod("delete")
	}
	if !validRef(params.Instance) || p.secretRef(params.Instance) {
		return wire.CloudActionResult{}, p.fail(NotFound("%s", T(loc, "No such server.", "没有这台服务器。")))
	}
	if !validID(string(params.RequestID), maxRequestID) {
		return wire.CloudActionResult{}, p.fail(Failed("%s", T(loc, "The request has no usable id.", "请求缺少可用的编号。")))
	}
	key := strings.Join([]string{"delete", string(params.Instance.Account), string(params.Instance.ID)}, "\x00")
	res, err := p.once(ctx, params.RequestID, key, func() (any, *Error) {
		r, derr := d.Delete(ctx, params.Instance, params.RequestID)
		if derr != nil {
			if e := AsError(derr); e.Code != wire.CloudErrorCodeNotFound {
				return nil, e
			}
			return wire.CloudActionResult{Status: wire.CloudActionStatusDone, Message: T(loc, "It was already deleted.", "它已经被删除了。")}, nil
		}
		r = p.cleanResult(r)
		r.Instance, r.Snapshot, r.URL = nil, nil, ""
		return r, nil
	})
	if err != nil {
		return wire.CloudActionResult{}, p.fail(err)
	}
	return res.(wire.CloudActionResult), nil
}
