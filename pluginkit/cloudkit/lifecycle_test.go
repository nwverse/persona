package cloudkit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// vendor is a scriptable adapter that creates and deletes. Its instances are the vendor's: they outlive a Provider,
// as a real vendor's outlive a restart of the program.
type vendor struct {
	fake
	vmu     sync.Mutex
	offers  []wire.CloudOffer
	made    []ManagedInstance
	deleted []wire.CloudInstanceID

	managedErr error
	// create answers Create after the instance was made at the vendor; nil answers the instance.
	create    func(in wire.CloudInstance) (wire.CloudInstance, error)
	deleteErr error
	deleteRes wire.CloudActionStatus // what a delete answers ("": done)
	deletion  wire.CloudDeletion

	nManaged, nCreate int
	// lag hides what was made from Managed, as a vendor's list that is behind its creates does.
	lag bool
	// idempotent: the vendor takes the request id as its own idempotency key (Resender).
	idempotent bool
	// meet, when set, holds every Managed until two callers are in it or wait has passed: two creates that are not
	// serialized then both read the account before either creates.
	meet chan struct{}
	wait time.Duration
	// hold, when set, keeps Create from returning until it is closed.
	hold chan struct{}
}

func (v *vendor) CreateIsIdempotent() bool { return v.idempotent }

const secret = "tok_SECRETSECRET"

func newVendor() *vendor {
	return &vendor{offers: []wire.CloudOffer{{Account: "acct", ID: "small", Title: "Small", Cost: wire.CloudCostFree}}}
}

func (v *vendor) Offers(context.Context) ([]wire.CloudOffer, error) { return v.offers, nil }

func (v *vendor) Managed(context.Context, wire.CloudAccountID) ([]ManagedInstance, error) {
	v.vmu.Lock()
	meet, wait := v.meet, v.wait
	v.vmu.Unlock()
	if meet != nil {
		select {
		case meet <- struct{}{}: // the other caller is in Managed too
		case <-meet:
		case <-time.After(wait):
		}
	}
	v.vmu.Lock()
	defer v.vmu.Unlock()
	v.nManaged++
	if v.lag {
		return nil, v.managedErr
	}
	return append([]ManagedInstance(nil), v.made...), v.managedErr
}

func (v *vendor) Create(_ context.Context, r CreateRequest) (wire.CloudInstance, error) {
	v.vmu.Lock()
	v.nCreate++
	in := wire.CloudInstance{Account: r.Account, ID: wire.CloudInstanceID("i-" + r.Marker), DisplayName: r.Marker, State: wire.CloudInstanceStateStarting}
	again := false
	for _, m := range v.made {
		again = again || (v.idempotent && m.Marker == r.Marker)
	}
	if !again {
		v.made = append(v.made, ManagedInstance{Marker: r.Marker, Instance: in})
	}
	fn, hold := v.create, v.hold
	v.vmu.Unlock()
	if hold != nil {
		<-hold
	}
	if fn != nil {
		return fn(in)
	}
	return in, nil
}

func (v *vendor) Deletion(context.Context, wire.CloudInstanceRef) (wire.CloudDeletion, error) {
	return v.deletion, nil
}

func (v *vendor) Delete(_ context.Context, ref wire.CloudInstanceRef, _ wire.CloudRequestID) (wire.CloudActionResult, error) {
	v.vmu.Lock()
	defer v.vmu.Unlock()
	for i, m := range v.made {
		if m.Instance.ID == ref.ID {
			v.deleted = append(v.deleted, ref.ID)
			v.made = append(v.made[:i], v.made[i+1:]...)
			if v.deleteErr != nil {
				return wire.CloudActionResult{}, v.deleteErr
			}
			if v.deleteRes != "" {
				return wire.CloudActionResult{Status: v.deleteRes}, nil
			}
			return wire.CloudActionResult{Status: wire.CloudActionStatusDone}, nil
		}
	}
	return wire.CloudActionResult{}, NotFound("no such instance")
}

func (v *vendor) counts() (creates, live, deletes int) {
	v.vmu.Lock()
	defer v.vmu.Unlock()
	return v.nCreate, len(v.made), len(v.deleted)
}

// program is a Provider over v: a new one is the program after a restart, with nothing remembered.
func program(v Adapter) *Provider { return programIn(v, "", nil) }

// programIn is program with the extension's data directory and a clock.
func programIn(v Adapter, dir string, now func() time.Time) *Provider {
	r := &Redactor{}
	r.Add(secret)
	return NewProvider(v, Options{ID: "test", Redactor: r, StateDir: dir, Now: now})
}

func (v *vendor) set(f func()) {
	v.vmu.Lock()
	defer v.vmu.Unlock()
	f()
}

func createParams(id string) wire.CloudCreateParams {
	return wire.CloudCreateParams{Contribution: "test", Locale: "en", Account: "acct", Offer: "small", Cost: wire.CloudCostFree, RequestID: wire.CloudRequestID(id)}
}

func code(err error) string {
	var e *ext.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// An adapter that only lists answers unknown_method to all four lifecycle calls, so the hub offers nothing for it.
func TestLifecycleIsOptional(t *testing.T) {
	p, ctx := program(&fake{}), context.Background()
	_, e1 := p.Offers(ctx, wire.CloudOffersParams{})
	_, e2 := p.Create(ctx, createParams("r1"))
	_, e3 := p.Deletion(ctx, wire.CloudDeletionParams{})
	_, e4 := p.Delete(ctx, wire.CloudDeleteParams{})
	for i, err := range []error{e1, e2, e3, e4} {
		if code(err) != string(wire.ErrorCodeUnknownMethod) {
			t.Errorf("call %d: %v", i, err)
		}
	}
}

// The same request twice creates once, in the same run and after a restart; another request is refused while the
// account holds its share, again after a restart, since both read the vendor and not the program's memory.
func TestCreateOnceAcrossRestarts(t *testing.T) {
	v, ctx := newVendor(), context.Background()
	p := program(v)
	first, err := p.Create(ctx, createParams("r1"))
	if err != nil || first.Instance == nil || first.Status != wire.CloudActionStatusAccepted {
		t.Fatalf("create %+v %v", first, err)
	}
	for _, again := range []*Provider{p, program(v)} {
		got, err := again.Create(ctx, createParams("r1"))
		if err != nil || got.Instance == nil || got.Instance.ID != first.Instance.ID {
			t.Fatalf("the same request again %+v %v", got, err)
		}
	}
	for _, other := range []*Provider{p, program(v)} {
		got, err := other.Create(ctx, createParams("r2"))
		if err != nil || got.Status != wire.CloudActionStatusRefused || !strings.Contains(got.Message, string(first.Instance.DisplayName)) {
			t.Fatalf("a second server %+v %v", got, err)
		}
	}
	if creates, live, _ := v.counts(); creates != 1 || live != 1 {
		t.Fatalf("%d creates, %d servers", creates, live)
	}
	p.SetMaxManaged(2)
	if got, err := p.Create(ctx, createParams("r3")); err != nil || got.Status != wire.CloudActionStatusAccepted {
		t.Fatalf("a second server within a share of two %+v %v", got, err)
	}
}

// The vendor made the server but its answer was lost: the request again finds what was made by its marker, in the
// same run and after a restart, and nothing is deleted on the way (a server found by a search is never removed).
func TestCreateLostAnswer(t *testing.T) {
	v, ctx := newVendor(), context.Background()
	v.create = func(wire.CloudInstance) (wire.CloudInstance, error) {
		return wire.CloudInstance{}, Failed("api.example.com did not answer in time")
	}
	p := program(v)
	if _, err := p.Create(ctx, createParams("r1")); code(err) != string(wire.CloudErrorCodeFailed) {
		t.Fatalf("the lost answer %v", err)
	}
	if _, _, deletes := v.counts(); deletes != 0 {
		t.Fatal("a server this call's answer did not name was removed")
	}
	for _, again := range []*Provider{p, program(v)} {
		got, err := again.Create(ctx, createParams("r1"))
		if err != nil || got.Instance == nil || got.Instance.ID != wire.CloudInstanceID("i-"+Marker("r1")) {
			t.Fatalf("the same request again %+v %v", got, err)
		}
	}
	if creates, live, deletes := v.counts(); creates != 1 || live != 1 || deletes != 0 {
		t.Fatalf("%d creates, %d servers, %d deletes", creates, live, deletes)
	}
}

// The answer was lost and the vendor's list does not show the server yet. The same request only looks and says the
// outcome is still unknown; it never creates again, in the same run or after a restart of a program that has a data
// directory, also when the program died before it heard any answer. Another request waits out the hold, after which
// the vendor's list is the truth. Once the list shows the server, the first request is answered with it.
func TestCreateUnsettledOnlyLooks(t *testing.T) {
	v, ctx, dir := newVendor(), context.Background(), t.TempDir()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	v.lag = true
	v.create = func(wire.CloudInstance) (wire.CloudInstance, error) {
		return wire.CloudInstance{}, Failed("api.example.com did not answer in time")
	}
	p := programIn(v, dir, clock)
	if _, err := p.Create(ctx, createParams("r1")); code(err) != string(wire.CloudErrorCodeFailed) {
		t.Fatalf("the lost answer %v", err)
	}
	for _, again := range []*Provider{p, programIn(v, dir, clock)} {
		_, err := again.Create(ctx, createParams("r1"))
		if code(err) != string(wire.CloudErrorCodeFailed) || !strings.Contains(err.Error(), "still unknown") {
			t.Fatalf("the same request while the list lags %v", err)
		}
		other, err := again.Create(ctx, createParams("r2"))
		if err != nil || other.Status != wire.CloudActionStatusRefused || !strings.Contains(other.Message, "no known outcome yet") {
			t.Fatalf("another request while the first is unsettled %+v %v", other, err)
		}
	}
	if creates, _, _ := v.counts(); creates != 1 {
		t.Fatalf("%d creates while the outcome was unknown", creates)
	}
	// A program that died after it wrote the attempt and before it heard any answer finds the attempt unsettled.
	crashed := t.TempDir()
	if err := programIn(v, crashed, clock).journal.put(Marker("r9"), attempt{Account: "acct", State: attemptUnsettled, At: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := programIn(v, crashed, clock).Create(ctx, createParams("r9")); err == nil || !strings.Contains(err.Error(), "still unknown") {
		t.Fatalf("a request whose program died mid-create %v", err)
	}
	if creates, _, _ := v.counts(); creates != 1 {
		t.Fatalf("%d creates after the crash", creates)
	}
	// The list catches up: the first request is answered with what it made.
	v.set(func() { v.lag = false })
	got, err := programIn(v, dir, clock).Create(ctx, createParams("r1"))
	if err != nil || got.Instance == nil || got.Instance.ID != wire.CloudInstanceID("i-"+Marker("r1")) {
		t.Fatalf("once the list shows it %+v %v", got, err)
	}
	if _, held, _ := programIn(v, dir, clock).journal.get(Marker("r1"), now); held {
		t.Fatal("a settled attempt stayed in the journal")
	}
	// After the hold, an account whose list is empty is taken to be empty: another request may create.
	v.set(func() { v.made, v.create = nil, nil })
	now = now.Add(UnsettledHold + time.Minute)
	if got, err := programIn(v, crashed, clock).Create(ctx, createParams("r3")); err != nil || got.Instance == nil {
		t.Fatalf("another request after the hold %+v %v", got, err)
	}
}

// A program without a data directory forgets an unsettled attempt when it restarts: with a list that still lags, the
// same request then creates again. A provider built by Host always has the directory the hub gives it.
func TestCreateRestartWithoutDataDirectory(t *testing.T) {
	v, ctx := newVendor(), context.Background()
	v.lag = true
	v.create = func(wire.CloudInstance) (wire.CloudInstance, error) {
		return wire.CloudInstance{}, Failed("api.example.com did not answer in time")
	}
	_, _ = program(v).Create(ctx, createParams("r1"))
	_, _ = program(v).Create(ctx, createParams("r1"))
	if creates, _, _ := v.counts(); creates != 2 {
		t.Fatalf("%d creates: the documented limit of a program without a data directory changed", creates)
	}
}

// A vendor that takes the request id as its own idempotency key is sent the same create again: it answers what the
// first try made, and makes nothing more.
func TestCreateResendsToAnIdempotentVendor(t *testing.T) {
	v, ctx := newVendor(), context.Background()
	v.lag, v.idempotent = true, true
	lost := true
	v.create = func(in wire.CloudInstance) (wire.CloudInstance, error) {
		if lost {
			lost = false
			return wire.CloudInstance{}, Failed("api.example.com did not answer in time")
		}
		return in, nil
	}
	p := program(v)
	if _, err := p.Create(ctx, createParams("r1")); err == nil {
		t.Fatal("the lost answer was not an error")
	}
	got, err := p.Create(ctx, createParams("r1"))
	if err != nil || got.Instance == nil {
		t.Fatalf("the create sent again %+v %v", got, err)
	}
	if creates, live, _ := v.counts(); creates != 2 || live != 1 {
		t.Fatalf("%d creates sent, %d servers", creates, live)
	}
}

// Two different requests for one account at the same time create once: the second waits for the first, then finds
// its server. A request that gives up while it waits asks the vendor nothing.
func TestCreateOneAtATimePerAccount(t *testing.T) {
	v := newVendor()
	v.meet, v.wait = make(chan struct{}), 300*time.Millisecond
	p := program(v)
	results := make(chan wire.CloudCreateResult, 2)
	for _, id := range []string{"r1", "r2"} {
		go func() {
			res, err := p.Create(context.Background(), createParams(id))
			if err != nil {
				t.Error(err)
			}
			results <- res
		}()
	}
	a, b := <-results, <-results
	if creates, live, _ := v.counts(); creates != 1 || live != 1 || (a.Status == wire.CloudActionStatusRefused) == (b.Status == wire.CloudActionStatusRefused) {
		t.Fatalf("%d creates, %d servers; answers %+v and %+v", creates, live, a, b)
	}

	// Another account is not held up, and a request that ends while it waits for its turn asked nothing.
	v.set(func() { v.meet, v.made, v.hold = nil, nil, make(chan struct{}) })
	p.SetMaxManaged(2)
	first := make(chan error, 1)
	go func() {
		_, err := p.Create(context.Background(), createParams("r3"))
		first <- err
	}()
	for v.countCreates() < 2 {
		time.Sleep(time.Millisecond)
	}
	short, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	began := time.Now()
	if _, err := p.Create(short, createParams("r4")); err == nil || time.Since(began) > 2*time.Second {
		t.Fatalf("a request that gave up while waiting: %v after %s", err, time.Since(began))
	}
	if n := v.countCreates(); n != 2 {
		t.Fatalf("%d creates: the request that gave up reached the vendor", n)
	}
	close(v.hold)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if got, err := p.Create(context.Background(), createParams("r4")); err != nil || got.Instance == nil {
		t.Fatalf("the same request once the turn is free %+v %v", got, err)
	}
}

func (v *vendor) countCreates() int {
	creates, _, _ := v.counts()
	return creates
}

// When what exists cannot be read, nothing is created; it is not taken for "nothing exists". The request may be
// tried again with the same id once the vendor answers.
func TestCreateRefusedWhenExistingUnknown(t *testing.T) {
	v, ctx := newVendor(), context.Background()
	v.managedErr = RateLimited("slow down " + secret)
	p := program(v)
	_, err := p.Create(ctx, createParams("r1"))
	if code(err) != string(wire.CloudErrorCodeRateLimited) || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "nothing was created") {
		t.Fatalf("an unreadable account %v", err)
	}
	if creates, _, _ := v.counts(); creates != 0 {
		t.Fatal("created without knowing what exists")
	}
	v.vmu.Lock()
	v.managedErr = nil
	v.vmu.Unlock()
	if got, err := p.Create(ctx, createParams("r1")); err != nil || got.Instance == nil {
		t.Fatalf("the same id once the vendor answers %+v %v", got, err)
	}
}

// A create that named what the vendor made and then failed removes that one server; when the removal fails the error
// names what is left. Without a name from this call's answer nothing is removed (TestCreateLostAnswer).
func TestCreateRollback(t *testing.T) {
	v, ctx := newVendor(), context.Background()
	v.create = func(in wire.CloudInstance) (wire.CloudInstance, error) {
		return in, Failed("the server is not the size that was asked for")
	}
	_, err := program(v).Create(ctx, createParams("r1"))
	if code(err) != string(wire.CloudErrorCodeFailed) || !strings.Contains(err.Error(), "removed again") {
		t.Fatalf("a half-made server %v", err)
	}
	if _, live, deletes := v.counts(); live != 0 || deletes != 1 {
		t.Fatalf("%d servers left, %d deletes", live, deletes)
	}
	v.deleteErr = Failed("the vendor refused")
	dir := t.TempDir()
	left := programIn(v, dir, nil)
	_, err = left.Create(ctx, createParams("r2"))
	if err == nil || !strings.Contains(err.Error(), "i-"+Marker("r2")) || !strings.Contains(err.Error(), "delete it yourself") {
		t.Fatalf("a rollback that failed %v", err)
	}
	// What was left carries the request's marker; the request again is not answered with it as if it were what was
	// asked for, after a restart either.
	v.set(func() { v.create = nil })
	for _, again := range []*Provider{left, programIn(v, dir, nil)} {
		if _, err := again.Create(ctx, createParams("r2")); err == nil || !strings.Contains(err.Error(), "i-"+Marker("r2")) {
			t.Fatalf("the rejected request again %v", err)
		}
	}
	if creates, _, _ := v.counts(); creates != 2 {
		t.Fatalf("%d creates", creates)
	}
}

// An offer that is gone or blocked is not created; offers leave the program cleaned.
func TestLifecycleOffers(t *testing.T) {
	v, ctx := newVendor(), context.Background()
	v.offers = []wire.CloudOffer{
		{Account: "acct", ID: "small", Title: "Small\n" + secret, Cost: "cheap", URL: "http://vendor.example.com", Notes: []string{"", "key " + secret}},
		{Account: "acct", ID: "small", Title: "Twice", Cost: wire.CloudCostFree},
		{Account: "acct", ID: "web", Title: "On the site", Cost: wire.CloudCostFree, Blocked: "Add a payment card at the vendor first.", URL: "https://vendor.example.com/new"},
		{Account: "acct", ID: wire.CloudOfferID(secret), Title: "Named by a key", Cost: wire.CloudCostFree},
		{Account: "acct", ID: "untitled", Cost: wire.CloudCostFree},
	}
	p := program(v)
	list, err := p.Offers(ctx, wire.CloudOffersParams{Locale: "en"})
	if err != nil || len(list.Offers) != 2 {
		t.Fatalf("offers %+v %v", list, err)
	}
	if o := list.Offers[0]; o.Title != "Small [redacted]" || o.Cost != wire.CloudCostUnknown || o.URL != "" || len(o.Notes) != 1 || strings.Contains(o.Notes[0], secret) {
		t.Fatalf("the cleaned offer %+v", o)
	}
	params := createParams("r1")
	params.Offer = "web"
	if got, err := p.Create(ctx, params); err != nil || got.Status != wire.CloudActionStatusRefused || !strings.Contains(got.Message, "payment card") {
		t.Fatalf("a blocked offer %+v %v", got, err)
	}
	params = createParams("r2")
	params.Offer = "nope"
	if _, err := p.Create(ctx, params); code(err) != string(wire.CloudErrorCodeNotFound) {
		t.Fatalf("an unknown offer %v", err)
	}
	if creates, _, _ := v.counts(); creates != 0 {
		t.Fatal("a blocked or unknown offer was created")
	}
}

// A delete that was cut off: the same id answers the same failure in this run, and after a restart the server that is
// already gone is done, not an error. What a delete would lose is unknown unless the adapter says.
func TestDelete(t *testing.T) {
	v, ctx := newVendor(), context.Background()
	p := program(v)
	made, _ := p.Create(ctx, createParams("r1"))
	ref := wire.CloudInstanceRef{Account: "acct", ID: made.Instance.ID}
	v.deletion = wire.CloudDeletion{Unsaved: "maybe", Detail: "2 commits\nnot pushed " + secret}
	d, err := p.Deletion(ctx, wire.CloudDeletionParams{Locale: "en", Instance: ref})
	if err != nil || d.Unsaved != wire.CloudUnsavedUnknown || d.Detail != "2 commits not pushed [redacted]" {
		t.Fatalf("deletion %+v %v", d, err)
	}
	v.deleteErr = Failed("api.example.com did not answer in time")
	params := wire.CloudDeleteParams{Locale: "en", Instance: ref, RequestID: "d1"}
	if _, err := p.Delete(ctx, params); code(err) != string(wire.CloudErrorCodeFailed) {
		t.Fatalf("the cut-off delete %v", err)
	}
	if _, err := p.Delete(ctx, params); code(err) != string(wire.CloudErrorCodeFailed) {
		t.Fatalf("the same id again %v", err)
	}
	if got, err := program(v).Delete(ctx, params); err != nil || got.Status != wire.CloudActionStatusDone {
		t.Fatalf("after a restart %+v %v", got, err)
	}
	if _, _, deletes := v.counts(); deletes != 1 {
		t.Fatalf("%d deletes at the vendor", deletes)
	}
}

// The cost the person agreed to comes with the request. When the adapter reads the offer as another cost by then
// (free became paid, or cannot be read any more), nothing is created.
func TestCreateHeldToTheAgreedCost(t *testing.T) {
	for _, now := range []wire.CloudCost{wire.CloudCostPaid, wire.CloudCostUnknown} {
		v, ctx := newVendor(), context.Background()
		v.offers[0].Cost = now
		got, err := program(v).Create(ctx, createParams("r1"))
		if err != nil || got.Status != wire.CloudActionStatusRefused || !strings.Contains(got.Message, "not the free that was agreed to") {
			t.Fatalf("an offer that reads %s after free was agreed to: %+v %v", now, got, err)
		}
		if creates, live, _ := v.counts(); creates != 0 || live != 0 {
			t.Fatalf("%d creates, %d servers for a cost nobody agreed to", creates, live)
		}
	}
	v := newVendor()
	params := createParams("r2")
	params.Cost = ""
	if _, err := program(v).Create(context.Background(), params); err == nil {
		t.Fatal("a create without the agreed cost")
	}
}

// What a request already made is found before its offer is read: an offer that reads as used up or blocked by then
// (the account holds its one server, which is the one this request made) does not hide it. And a look (find_only)
// creates nothing, whatever it finds.
func TestCreateFindsItsOwnBeforeTheOffer(t *testing.T) {
	v, ctx := newVendor(), context.Background()
	v.create = func(wire.CloudInstance) (wire.CloudInstance, error) {
		return wire.CloudInstance{}, Failed("api.example.com did not answer in time")
	}
	p := program(v)
	if _, err := p.Create(ctx, createParams("r1")); err == nil {
		t.Fatal("the lost answer was not an error")
	}
	v.set(func() { v.offers[0].Blocked = "This workspace already holds the 1 sandbox its plan allows." })
	for _, again := range []*Provider{p, program(v)} {
		got, err := again.Create(ctx, createParams("r1"))
		if err != nil || got.Instance == nil || got.Instance.ID != wire.CloudInstanceID("i-"+Marker("r1")) {
			t.Fatalf("the same request with its offer used up %+v %v", got, err)
		}
	}
	look := createParams("r1")
	look.FindOnly = true
	if got, err := program(v).Create(ctx, look); err != nil || got.Instance == nil {
		t.Fatalf("a look for what r1 made %+v %v", got, err)
	}
	v.set(func() { v.offers[0].Blocked, v.create = "", nil })
	p.SetMaxManaged(5)
	look = createParams("r7")
	look.FindOnly = true
	if got, err := p.Create(ctx, look); err != nil || got.Status != wire.CloudActionStatusRefused || got.Instance != nil {
		t.Fatalf("a look for what nothing made %+v %v", got, err)
	}
	if creates, live, _ := v.counts(); creates != 1 || live != 1 {
		t.Fatalf("%d creates, %d servers: a look created", creates, live)
	}
	// The look left no record: the request itself still creates.
	if got, err := p.Create(ctx, createParams("r7")); err != nil || got.Instance == nil {
		t.Fatalf("the request after its look %+v %v", got, err)
	}
}

// A refusal decided nothing, so it is not what the same request id is answered with for good: once its reason has
// passed (the hold on the account ran out), the same id creates.
func TestCreateRefusalIsNotKept(t *testing.T) {
	v, ctx := newVendor(), context.Background()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p := programIn(v, t.TempDir(), func() time.Time { return now })
	v.lag = true
	v.create = func(wire.CloudInstance) (wire.CloudInstance, error) {
		return wire.CloudInstance{}, Failed("api.example.com did not answer in time")
	}
	_, _ = p.Create(ctx, createParams("r1"))
	if got, _ := p.Create(ctx, createParams("r2")); got.Status != wire.CloudActionStatusRefused {
		t.Fatalf("another request while the first is unsettled %+v", got)
	}
	v.set(func() { v.made, v.create = nil, nil })
	now = now.Add(UnsettledHold + time.Minute)
	if got, err := p.Create(ctx, createParams("r2")); err != nil || got.Instance == nil {
		t.Fatalf("the same id once the hold ran out %+v %v", got, err)
	}
}

// The record of earlier creates that cannot be used stops every create: damaged, holding no journal (null), or not
// readable. Only a file that is not there is an empty record.
func TestCreateStopsOnAnUnusableRecord(t *testing.T) {
	ctx := context.Background()
	for what, spoil := range map[string]func(path string){
		"damaged":    func(path string) { _ = os.WriteFile(path, []byte(`{"persona-`), 0o600) },
		"null":       func(path string) { _ = os.WriteFile(path, []byte(`null`), 0o600) },
		"unreadable": func(path string) { _ = os.Mkdir(path, 0o700) }, // reading a directory fails for every user
	} {
		v, dir := newVendor(), t.TempDir()
		spoil(filepath.Join(dir, "cloudkit-creates-test.json"))
		p := programIn(v, dir, nil)
		for _, id := range []string{"r1", "r1", "r2"} {
			_, err := p.Create(ctx, createParams(id))
			if err == nil || !strings.Contains(err.Error(), "record of earlier creates") || !strings.Contains(err.Error(), "Nothing was created") {
				t.Fatalf("%s: a create over an unusable record: %v", what, err)
			}
		}
		if creates, _, _ := v.counts(); creates != 0 {
			t.Fatalf("%s: %d creates over an unusable record", what, creates)
		}
	}
	v, dir := newVendor(), t.TempDir()
	if got, err := programIn(v, dir, nil).Create(ctx, createParams("r1")); err != nil || got.Instance == nil {
		t.Fatalf("no record yet %+v %v", got, err)
	}
}

// When the vendor only took the delete of a half-made server, the error says it is being removed, not that it is gone.
func TestCreateRollbackWording(t *testing.T) {
	v, ctx := newVendor(), context.Background()
	v.deleteRes = wire.CloudActionStatusAccepted
	v.create = func(in wire.CloudInstance) (wire.CloudInstance, error) {
		return in, Failed("not the size that was asked for")
	}
	_, err := program(v).Create(ctx, createParams("r1"))
	if err == nil || !strings.Contains(err.Error(), "is being removed again") || strings.Contains(err.Error(), "was removed again") {
		t.Fatalf("a rollback the vendor only accepted %v", err)
	}
}

// What running an instance costs is sent only to a hub that takes the field; words lose what is not seen.
func TestBillingAndUnseenCharacters(t *testing.T) {
	list := []wire.CloudInstance{{Account: "acct", ID: "i-1", State: wire.CloudInstanceStateRunning, Billing: "Billed\u202e per\u200b second to " + secret,
		StateDetail: "ok\u2066 then"}}
	old := program(&fake{list: list})
	got, _ := old.Instances(context.Background(), wire.CloudInstancesParams{Locale: "en"})
	if got.Instances[0].Billing != "" {
		t.Fatalf("billing sent to a hub that does not take it: %q", got.Instances[0].Billing)
	}
	r := &Redactor{}
	r.Add(secret)
	got, _ = NewProvider(&fake{list: list}, Options{ID: "test", Redactor: r, Billing: true}).Instances(context.Background(), wire.CloudInstancesParams{Locale: "en"})
	if in := got.Instances[0]; in.Billing != "Billed per second to [redacted]" || in.StateDetail != "ok then" {
		t.Fatalf("billing %q, detail %q", in.Billing, in.StateDetail)
	}
	if a, b, same := SameCredential([]NamedToken{{"one", "k1"}, {"two", "k2"}, {"three", "k1"}}); !same || a != "one" || b != "three" {
		t.Fatalf("the same credential under two names: %q %q %v", a, b, same)
	}
	if _, _, same := SameCredential([]NamedToken{{"one", "k1"}, {"two", "k2"}}); same {
		t.Fatal("two credentials taken for one")
	}
}
