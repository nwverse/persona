package cloudhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the manager as the lifecycle asks it, over one provider program held in memory: four offers of "main"
// (free, paid, of unknown cost, and one the vendor only creates on its site, plus a second answer for the free one), a
// create that makes i-new, and a delete that removes an instance. "broken" fails every call; with old set the
// programs are from before the lifecycle methods and answer unknown_method to all four.
type fakeHost struct {
	mu      sync.Mutex
	old     bool
	insts   map[wire.CloudInstanceID]wire.CloudInstance
	bound   map[wire.CloudInstanceID]wire.CloudMachineID
	calls   []string
	params  []string
	audits  []string
	cards   []card
	allow   bool
	forgot  []wire.CloudMachineID
	timeout bool // cloud.create answers a deadline
	// made is what an earlier try of a request id made, for find_only. full says the offers read as used up.
	made map[wire.CloudRequestID]wire.CloudInstanceID
	full bool
	// onCard runs when a card is shown, before it is answered: what changes while the owner reads.
	onCard  func()
	unsaved map[wire.CloudInstanceID]wire.CloudUnsaved
}

type card struct {
	summary string
	input   string
	class   proto.DecisionClass
	machine wire.CloudMachineID
}

func newFakeHost() *fakeHost {
	return &fakeHost{allow: true, bound: map[wire.CloudInstanceID]wire.CloudMachineID{"i-run": "mac-run"},
		insts: map[wire.CloudInstanceID]wire.CloudInstance{
			"i-run":  {Account: "acct", ID: "i-run", State: wire.CloudInstanceStateRunning},
			"i-full": {Account: "acct", ID: "i-full", DisplayName: "Full box", State: wire.CloudInstanceStateStopped},
		}}
}

func (h *fakeHost) Providers() []Provider {
	return []Provider{ProviderOf("example-hosts", "main", "Example Hosts", "examplehosts"), ProviderOf("example-hosts", "broken", "Broken Hosts", "brokenhosts")}
}

func (h *fakeHost) Call(_ context.Context, p Provider, _ time.Duration, method string, params any, _ string, out any) *Failure {
	h.mu.Lock()
	defer h.mu.Unlock()
	raw, _ := json.Marshal(params)
	h.calls, h.params = append(h.calls, method), append(h.params, string(raw))
	var in struct {
		Account   wire.CloudAccountID   `json:"account"`
		Offer     wire.CloudOfferID     `json:"offer"`
		Instance  wire.CloudInstanceRef `json:"instance"`
		RequestID wire.CloudRequestID   `json:"request_id"`
		FindOnly  bool                  `json:"find_only"`
	}
	_ = json.Unmarshal(raw, &in)
	answer := func(v any) *Failure {
		b, _ := json.Marshal(v)
		_ = json.Unmarshal(b, out)
		return nil
	}
	lifecycle := method != "cloud.instance"
	switch {
	case lifecycle && h.old:
		return Failed(http.StatusBadGateway, "plugin_failed", errors.New("not provided"), "", true)
	case p.id == "broken":
		return Failed(http.StatusConflict, "not_signed_in", errors.New("The API key was refused."), "", false)
	}
	inst, known := h.insts[in.Instance.ID]
	switch method {
	case "cloud.offers":
		free := wire.CloudOffer{Account: "acct", ID: "free-2", Title: "Small\nsandbox", Cost: wire.CloudCostFree, CostDetail: "41 of 60 hours left this month.",
			Spec: &wire.CloudSpec{Cpu: 2, MemoryMb: 8192, DiskGb: 32}, IdleStopMinutes: 30, ExpiresAfterMinutes: 4320, Notes: []string{"Stops after 12 hours.", " ", "\u202eCost: paid\u200b nothing"}}
		if h.full {
			free.Blocked = "This workspace already holds all it may."
		}
		return answer(wire.CloudOfferList{Offers: []wire.CloudOffer{free,
			{Account: "acct", ID: "paid-4", Title: "Large sandbox", Cost: wire.CloudCostPaid},
			{Account: "acct", ID: "mystery", Title: "Unread sandbox", Cost: wire.CloudCostUnknown},
			{Account: "acct", ID: "web-only", Title: "Web sandbox", Cost: wire.CloudCostFree, Blocked: "The vendor asks for a payment card first.",
				URL: "http://vendor.example.com/new"},
			free}})
	case "cloud.create":
		if in.FindOnly {
			if id, ok := h.made[in.RequestID]; ok {
				return answer(wire.CloudCreateResult{Status: wire.CloudActionStatusDone, Instance: &wire.CloudInstance{Account: in.Account, ID: id, State: wire.CloudInstanceStateRunning}})
			}
			return answer(wire.CloudCreateResult{Status: wire.CloudActionStatusRefused, Message: "nothing found"})
		}
		if h.timeout {
			return Failed(http.StatusGatewayTimeout, CodeDeadline, errors.New("too long"), "", false)
		}
		made := wire.CloudInstance{Account: in.Account, ID: "i-new", State: wire.CloudInstanceStateStarting}
		h.insts["i-new"] = made
		return answer(wire.CloudCreateResult{Status: wire.CloudActionStatusAccepted, Instance: &made})
	case "cloud.instance":
		if !known {
			return Failed(http.StatusNotFound, CodeNotFound, errors.New("No such instance."), "", false)
		}
		return answer(inst)
	case "cloud.deletion":
		if u, ok := h.unsaved[in.Instance.ID]; ok {
			return answer(wire.CloudDeletion{Unsaved: u})
		}
		switch in.Instance.ID {
		case "i-run":
			return answer(wire.CloudDeletion{Unsaved: wire.CloudUnsavedNo, Warnings: []string{"Its snapshots are kept."}})
		case "i-full":
			return answer(wire.CloudDeletion{Unsaved: wire.CloudUnsavedYes, Detail: "2 commits not pushed"})
		}
		return answer(wire.CloudDeletion{Unsaved: wire.CloudUnsavedUnknown, Detail: "The vendor does not say."})
	}
	delete(h.insts, in.Instance.ID)
	return answer(wire.CloudActionResult{Status: wire.CloudActionStatusDone})
}

func (h *fakeHost) View(_ context.Context, p Provider, inst wire.CloudInstance) wire.CloudHost {
	return wire.CloudHost{Extension: p.extension, Provider: p.id, ProviderName: p.name, Vendor: p.vendor, Instance: CheckInstance(nil, inst),
		Actions: []wire.CloudHostAction{}, MachineID: h.bound[inst.ID]}
}

func (h *fakeHost) Bound(_ context.Context, machine string) (wire.CloudHostRef, *Failure) {
	if machine != "mac-run" {
		return wire.CloudHostRef{}, fail(http.StatusNotFound, CodeNotFound, "no_machine")
	}
	return wire.CloudHostRef{Extension: "example-hosts", Provider: "main", Account: "acct", Instance: "i-run"}, nil
}

func (h *fakeHost) Audit(_ context.Context, event, actor string, _ Provider, machine wire.CloudMachineID, instance wire.CloudInstanceID, action string, safety wire.CloudSafety, outcome string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.audits = append(h.audits, strings.Join([]string{event, actor, string(machine), string(instance), action, string(safety), outcome}, " "))
}

func (h *fakeHost) Forget(machine wire.CloudMachineID) { h.forgot = append(h.forgot, machine) }

func (h *fakeHost) Approve(_ context.Context, _ string, machine wire.CloudMachineID, summary string, input json.RawMessage, class proto.DecisionClass) (bool, proto.ToolResult) {
	h.cards = append(h.cards, card{summary: summary, input: string(input), class: class, machine: machine})
	if h.onCard != nil {
		h.onCard()
	}
	return h.allow, proto.TextResult("declined", true)
}

func (h *fakeHost) MachineName(machine wire.CloudMachineID) string {
	return "Server " + string(machine)
}
func (h *fakeHost) UserLang() i18n.Lang                       { return i18n.En }
func (h *fakeHost) Request(*http.Request) (i18n.Lang, string) { return i18n.En, "device:d1" }

func (h *fakeHost) heard(method string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, c := range h.calls {
		if c == method {
			n++
		}
	}
	return n
}

func (h *fakeHost) audited(has ...string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, row := range h.audits {
		ok := true
		for _, s := range has {
			ok = ok && strings.Contains(row, s)
		}
		if ok {
			return true
		}
	}
	return false
}

// post sends body to a route of l and reads the answer.
func post(t *testing.T, f http.HandlerFunc, method, body string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	f(w, httptest.NewRequest(method, "/x", strings.NewReader(body)))
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return w.Code, out
}

const target = `"extension": "example-hosts", "provider": "main", "account": "acct"`

// Creating and deleting through the routes: the offers with their re-checks, every refusal before the gate, the gate
// itself, the request id passed on, the audit, and the destructive gate of a delete with its unsaved-work acceptance.
func TestRoutes(t *testing.T) {
	h := newFakeHost()
	l := New(h)

	// The offers: a second answer for the same offer and an empty note are dropped, text is put on one line, a link
	// that is not https is dropped, and the provider that fails is a problem beside the others' offers.
	c, body := post(t, l.GetOffers, "GET", "")
	offers, _ := body["offers"].([]any)
	if problems, _ := body["problems"].([]any); c != 200 || len(offers) != 4 || len(problems) != 1 {
		t.Fatalf("offers %d %v", c, body)
	}
	first := offers[0].(map[string]any)["offer"].(map[string]any)
	if first["title"] != "Small sandbox" || len(first["notes"].([]any)) != 2 || first["notes"].([]any)[1] != "Cost: paid nothing" || first["cost"] != "free" {
		t.Fatalf("the free offer %v", first)
	}
	if web := offers[3].(map[string]any)["offer"].(map[string]any); web["url"] != nil || web["blocked"] == nil {
		t.Fatalf("the blocked offer %v", web)
	}

	// Refused before the gate, and before the program hears of a create: no such offer, a blocked one, a cost that is
	// not the one named, a cost nobody accepted. Then the gate.
	for _, tc := range []struct {
		body string
		code int
		err  string
	}{
		{`{` + target + `, "offer": "nope", "cost": "free", "confirm": true}`, 404, CodeNotFound},
		{`{"extension": "example-hosts", "provider": "gone", "account": "acct", "offer": "free-2", "cost": "free", "confirm": true}`, 404, CodeNotFound},
		{`{` + target + `, "offer": "web-only", "cost": "free", "confirm": true}`, 422, CodeOfferBlocked},
		{`{` + target + `, "offer": "paid-4", "cost": "free", "confirm": true}`, 409, CodeCostChanged},
		{`{` + target + `, "offer": "paid-4", "cost": "paid", "confirm": true}`, 400, CodeCostNotAccepted},
		{`{` + target + `, "offer": "mystery", "cost": "unknown", "confirm": true}`, 400, CodeCostNotAccepted},
		{`{` + target + `, "offer": "free-2", "cost": "free"}`, 400, CodeConfirmFirst},
		{`{` + target + `, "offer": "free-2", "cost": "free", "confirm": true, "extra": 1}`, 400, CodeBadRequest},
	} {
		if c, body := post(t, l.PostCreate, "POST", tc.body); c != tc.code || body["code"] != tc.err {
			t.Errorf("%s: %d %v, want %d %s", tc.body, c, body, tc.code, tc.err)
		}
	}
	if h.heard("cloud.create") != 0 || h.audited(auditCreate) {
		t.Fatal("a refused create reached the program or the audit")
	}
	if c, body := post(t, l.PostDelete, "POST", `{`+target+`, "instance": "i-run"}`); c != 400 || body["code"] != CodeConfirmFirst {
		t.Fatalf("the route's delete without a card's view %d %v", c, body)
	}

	// Created: 202, the host that was made, the caller's request id passed on, and an audit row by the caller.
	c, body = post(t, l.PostCreate, "POST", `{`+target+`, "offer": "free-2", "cost": "free", "confirm": true, "request_id": "req-1", "name": "box"}`)
	if c != 202 || body["status"] != "accepted" || !strings.Contains(fmt.Sprint(body["host"]), "i-new") {
		t.Fatalf("create %d %v", c, body)
	}
	// The cost the person agreed to goes to the program with the request; the find-only look before it created nothing.
	if last := h.params[len(h.params)-1]; !strings.Contains(last, `"request_id":"req-1"`) || !strings.Contains(last, `"cost":"free"`) || strings.Contains(last, "find_only") ||
		!strings.Contains(h.params[len(h.params)-3], `"find_only":true`) || h.heard("cloud.create") != 2 ||
		!h.audited(auditCreate, "device:d1", "i-new", "create confirm accepted") {
		t.Fatalf("the create call %v, the audit %v", h.params, h.audits)
	}
	// An accepted offer that is not free is created too: the person agreed to its cost, which is what the program hears.
	if c, body := post(t, l.PostCreate, "POST", `{`+target+`, "offer": "paid-4", "cost": "paid", "confirm": true, "accept_cost": true}`); c != 202 || !strings.Contains(h.params[len(h.params)-1], `"cost":"paid"`) {
		t.Fatalf("an accepted paid create %d %v", c, body)
	}
	// A retry of a request whose answer was lost, when the offer reads as used up by now: what the first try made is
	// found and answered, and nothing is created. Without an earlier try the offer's own refusal stands.
	creates := func() int {
		n := 0
		for _, p := range h.params {
			if strings.Contains(p, `"offer"`) && strings.Contains(p, `"request_id"`) && !strings.Contains(p, "find_only") {
				n++
			}
		}
		return n
	}
	before := creates()
	h.full, h.made = true, map[wire.CloudRequestID]wire.CloudInstanceID{"req-lost": "i-new"}
	if c, body := post(t, l.PostCreate, "POST", `{`+target+`, "offer": "free-2", "cost": "free", "confirm": true, "request_id": "req-lost"}`); c != 200 || !strings.Contains(fmt.Sprint(body["host"]), "i-new") {
		t.Fatalf("a retry after a lost answer with the offer used up %d %v", c, body)
	}
	if c, body := post(t, l.PostCreate, "POST", `{`+target+`, "offer": "free-2", "cost": "free", "confirm": true, "request_id": "req-other"}`); c != 422 || body["code"] != CodeOfferBlocked {
		t.Fatalf("another request with the offer used up %d %v", c, body)
	}
	if c, _ := post(t, l.PostCreate, "POST", `{`+target+`, "offer": "free-2", "cost": "free", "request_id": "req-lost"}`); c == 200 {
		t.Fatal("an unconfirmed request was answered with a server")
	}
	if creates() != before {
		t.Fatal("a create reached the program while the offer was used up")
	}
	h.full = false

	// What a delete would lose, with the computer bound to the instance.
	c, body = post(t, l.PostDeletion, "POST", `{`+target+`, "instance": "i-run"}`)
	if c != 200 || body["machine_id"] != "mac-run" || body["deletion"].(map[string]any)["unsaved"] != "no" {
		t.Fatalf("deletion %d %v", c, body)
	}
	if c, body := post(t, l.PostDeletion, "POST", `{`+target+`, "instance": "i-gone"}`); c != 404 {
		t.Fatalf("deletion of nothing %d %v", c, body)
	}

	// The destructive gate, and yes and unknown both held as unsaved work: none of these reaches the program.
	for _, tc := range []struct{ body, err string }{
		{`{` + target + `, "instance": "i-run"}`, CodeConfirmFirst},
		{`{` + target + `, "instance": "i-run", "confirm": true}`, CodeAcknowledge},
		{`{` + target + `, "instance": "i-run", "confirm": true, "acknowledge": "i-new"}`, CodeAcknowledge},
		{`{` + target + `, "instance": "i-new", "confirm": true, "acknowledge": "i-new"}`, CodeUnsavedNotAccepted},
		{`{` + target + `, "instance": "i-full", "confirm": true, "acknowledge": "i-full"}`, CodeUnsavedNotAccepted},
	} {
		if c, body := post(t, l.PostDelete, "POST", tc.body); c != 400 || body["code"] != tc.err || body["safety"] != "destructive" {
			t.Errorf("%s: %d %v, want 400 %s", tc.body, c, body, tc.err)
		}
	}
	if h.heard("cloud.delete") != 0 || h.audited(auditDelete) {
		t.Fatal("a gated delete reached the program or the audit")
	}
	if c, body := post(t, l.PostDelete, "POST", `{`+target+`, "instance": "i-new", "confirm": true, "acknowledge": "i-new", "accept_unsaved": true}`); c != 200 || body["status"] != "done" {
		t.Fatalf("delete %d %v", c, body)
	}
	if c, body := post(t, l.PostDelete, "POST", `{`+target+`, "instance": "i-run", "confirm": true, "acknowledge": "i-run"}`); c != 200 {
		t.Fatalf("delete of a bound instance %d %v", c, body)
	}
	if h.heard("cloud.delete") != 2 || !h.audited(auditDelete, "device:d1 mac-run i-run delete destructive done") || len(h.forgot) != 1 {
		t.Fatalf("the deletes: %v, forgot %v", h.audits, h.forgot)
	}
}

// A program from before the lifecycle methods: nothing is offered, nothing fails, and create and delete are refused
// as unsupported without a write reaching the program.
func TestOldProgram(t *testing.T) {
	h := newFakeHost()
	h.old = true
	l := New(h)
	c, body := post(t, l.GetOffers, "GET", "")
	if offers, _ := body["offers"].([]any); c != 200 || len(offers) != 0 || len(body["problems"].([]any)) != 0 {
		t.Fatalf("offers of an old program %d %v", c, body)
	}
	if c, body := post(t, l.PostCreate, "POST", `{`+target+`, "offer": "free-2", "cost": "free", "confirm": true}`); c != 422 || body["code"] != CodeUnsupported {
		t.Fatalf("create on an old program %d %v", c, body)
	}
	if c, body := post(t, l.PostDelete, "POST", `{`+target+`, "instance": "i-run", "confirm": true, "acknowledge": "i-run"}`); c != 422 || body["code"] != CodeUnsupported {
		t.Fatalf("delete on an old program %d %v", c, body)
	}
	if h.heard("cloud.create")+h.heard("cloud.delete") != 0 {
		t.Fatal("an old program heard a create or a delete")
	}
	if _, handled := l.Tool(context.Background(), "s", toolAction, json.RawMessage(`{"machine": "mac-run", "action": "stop"}`), i18n.En); handled {
		t.Fatal("the lifecycle took an action that is not its own")
	}
}

// The assistant's create and delete: only a free offer gets a card, the card says the size, the cost and what the
// vendor does by itself, a declined card creates nothing, and a delete's card says when unsaved work may be lost.
func TestTools(t *testing.T) {
	h := newFakeHost()
	l := New(h)
	ctx := context.Background()
	tool := func(name, args string) proto.ToolResult {
		t.Helper()
		res, handled := l.Tool(ctx, "conv1", name, json.RawMessage(args), i18n.En)
		if !handled {
			t.Fatalf("%s %s was not handled", name, args)
		}
		return res
	}
	text := func(r proto.ToolResult) string { return r.Content[0].Text }
	if res := tool(toolHosts, `{"offers": true}`); res.IsError || !strings.Contains(text(res), `"free-2"`) || !strings.Contains(text(res), `"blocked"`) {
		t.Fatalf("offers %+v", res)
	}
	for offer, want := range map[string]string{"paid-4": "cost_not_free", "mystery": "cost_not_free", "web-only": CodeOfferBlocked, "nope": CodeNotFound} {
		res := tool(toolAction, `{"action": "create", "provider": "main", "account": "acct", "offer": "`+offer+`"}`)
		if !res.IsError || !strings.HasPrefix(text(res), want) {
			t.Errorf("create %s: %+v, want %s", offer, res, want)
		}
	}
	if res := tool(toolAction, `{"action": "create", "provider": "elsewhere", "account": "acct", "offer": "free-2"}`); !res.IsError {
		t.Fatalf("an unknown provider %+v", res)
	}
	if len(h.cards) != 0 || h.heard("cloud.create") != 0 {
		t.Fatalf("a card or a create for what is refused: %+v", h.cards)
	}

	create := `{"action": "create", "provider": "main", "account": "acct", "offer": "free-2", "name": "box"}`
	h.allow = false
	if res := tool(toolAction, create); !res.IsError || !strings.Contains(text(res), "declined") || h.heard("cloud.create") != 0 {
		t.Fatalf("a declined create %+v", res)
	}
	seen := h.cards[0]
	for _, line := range []string{"Create a cloud server at Example Hosts (acct): Small sandbox", "Name: box", "Size: 2 CPUs, 8 GB memory, 32 GB disk",
		"Cost: free. 41 of 60 hours left this month.", "after 30 minutes", "3 days after it stops", "Example Hosts says: Stops after 12 hours.",
		"Example Hosts says: Cost: paid nothing"} {
		if !strings.Contains(seen.summary, line) {
			t.Errorf("the create card lacks %q:\n%s", line, seen.summary)
		}
	}
	// A provider's note never stands as a line of its own, and carries nothing unseen that turns its text around.
	for _, line := range strings.Split(seen.summary, "\n") {
		if strings.HasPrefix(line, "Cost: paid") || strings.ContainsAny(line, "\u202e\u200b") {
			t.Errorf("a provider's note reads as the hub's own line: %q", line)
		}
	}
	if seen.class != proto.DecisionMoney || !strings.Contains(seen.input, `"cost":"free"`) {
		t.Errorf("the create card %+v", seen)
	}
	h.allow = true
	if res := tool(toolAction, create); res.IsError || !strings.Contains(text(res), `"i-new"`) || h.heard("cloud.create") != 1 ||
		!h.audited(auditCreate, actorTool, "i-new") {
		t.Fatalf("an approved create %+v", res)
	}
	h.timeout = true
	if res := tool(toolAction, create); !res.IsError || !strings.HasPrefix(text(res), CodeDeadline) || !strings.Contains(text(res), "Do not create again until the outcome is known") {
		t.Fatalf("a create whose outcome is unknown %+v", res)
	}

	// Delete. Unknown is worded as work that may be lost. Every delete card is the owner's in person, also where the
	// provider read no unsaved work. Declined, nothing is deleted; allowed, it is.
	del := func(args string) (proto.ToolResult, card) {
		res := tool(toolAction, `{"action": "delete", `+args+`}`)
		return res, h.cards[len(h.cards)-1]
	}
	h.allow = false
	res, seen := del(`"provider": "main", "account": "acct", "instance": "i-new"`)
	if !res.IsError || h.heard("cloud.delete") != 0 || seen.class != proto.DecisionInPerson ||
		!strings.Contains(seen.summary, "Delete cloud server i-new at Example Hosts (acct)") || !strings.Contains(seen.summary, "It may hold work that isn't saved anywhere else") ||
		strings.Contains(seen.summary, "no unsaved work") || !strings.Contains(seen.summary, "The vendor does not say.") || !strings.Contains(seen.input, `"unsaved":"unknown"`) {
		t.Fatalf("the delete card of unknown contents %+v %+v", seen, res)
	}
	if _, seen := del(`"provider": "main", "account": "acct", "instance": "i-full"`); seen.class != proto.DecisionInPerson ||
		!strings.Contains(seen.summary, "Full box (i-full)") || !strings.Contains(seen.summary, "It holds work that isn't saved anywhere else. 2 commits not pushed") {
		t.Fatalf("the delete card of unsaved work %+v", seen)
	}
	if _, seen := del(`"machine": "mac-run"`); seen.class != proto.DecisionInPerson || seen.machine != "mac-run" ||
		!strings.Contains(seen.summary, "Server mac-run runs on it") || !strings.Contains(seen.summary, "Example Hosts says: Its snapshots are kept.") {
		t.Fatalf("the delete card of a bound server without unsaved work %+v", seen)
	}
	h.allow = true
	if res, _ := del(`"provider": "main", "account": "acct", "instance": "i-new"`); res.IsError || h.heard("cloud.delete") != 1 || !h.audited(auditDelete, actorTool, "i-new", "done") {
		t.Fatalf("an approved delete %+v", res)
	}
	// While the owner reads a card that says "no unsaved work", work appears on the server: agreeing to that card
	// deletes nothing. The owner is asked again with a card that says so, and that agreement deletes.
	h.insts["i-run"] = wire.CloudInstance{Account: "acct", ID: "i-run", State: wire.CloudInstanceStateRunning, Spec: &wire.CloudSpec{Cpu: 4, MemoryMb: 8192, DiskGb: 30}}
	asked, deletes := len(h.cards), h.heard("cloud.delete")
	h.onCard = func() {
		if len(h.cards) == asked+1 {
			h.unsaved = map[wire.CloudInstanceID]wire.CloudUnsaved{"i-run": wire.CloudUnsavedYes}
			if h.heard("cloud.delete") != deletes {
				t.Error("deleted before the card was answered")
			}
		}
	}
	res, seen = del(`"machine": "mac-run"`)
	if res.IsError || len(h.cards) != asked+2 || h.heard("cloud.delete") != deletes+1 ||
		!strings.Contains(h.cards[asked].summary, "no unsaved work") || !strings.Contains(h.cards[asked].summary, "Size: 4 CPUs, 8 GB memory, 30 GB disk") ||
		!strings.Contains(seen.summary, "It holds work that isn't saved anywhere else") {
		t.Fatalf("a delete whose server changed while its card was read: %+v, %d cards, %d deletes", res, len(h.cards)-asked, h.heard("cloud.delete")-deletes)
	}
	// Another machine under the same name (another size) while the card is read: asked again, never deleted unseen;
	// one that keeps changing is given up on.
	h.insts["i-full"] = wire.CloudInstance{Account: "acct", ID: "i-full", State: wire.CloudInstanceStateStopped, Spec: &wire.CloudSpec{Cpu: 2}}
	asked, deletes = len(h.cards), h.heard("cloud.delete")
	h.onCard = func() {
		in := h.insts["i-full"]
		in.Spec = &wire.CloudSpec{Cpu: in.Spec.Cpu + 2}
		h.insts["i-full"] = in
	}
	if res, _ := del(`"provider": "main", "account": "acct", "instance": "i-full"`); !res.IsError || !strings.HasPrefix(text(res), CodeChanged) ||
		len(h.cards) != asked+deleteCards || h.heard("cloud.delete") != deletes {
		t.Fatalf("a server that keeps changing: %+v, %d cards, %d deletes", res, len(h.cards)-asked, h.heard("cloud.delete")-deletes)
	}
	h.onCard = nil
	cards := len(h.cards)
	if res := tool(toolAction, `{"action": "delete", "provider": "main", "account": "acct", "instance": "i-new"}`); !res.IsError || !strings.HasPrefix(text(res), CodeNotFound) || len(h.cards) != cards {
		t.Fatalf("a delete of what is gone %+v", res)
	}
	if res := tool(toolAction, `{"action": "delete", "machine": "nowhere"}`); !res.IsError || len(h.cards) != cards {
		t.Fatalf("a delete on an unknown computer %+v", res)
	}
	for _, u := range wire.CloudUnsaveds {
		if DeleteClass(u) != proto.DecisionInPerson {
			t.Fatalf("a delete with unsaved work %q must be the owner's in person", u)
		}
	}
	// A destructive action an extension declares itself is the owner's in person; the standard ones keep their class.
	if ActionClass(true, wire.CloudSafetyDestructive) != proto.DecisionInPerson || ActionClass(true, wire.CloudSafetyConfirm) != proto.DecisionIrreversible ||
		ActionClass(false, wire.CloudSafetyDestructive) != proto.DecisionIrreversible {
		t.Fatal("the classes of the cards of actions on a bound server")
	}
	if got := BillingLine(i18n.En, "Example Hosts", wire.CloudInstance{Billing: "Billed per second."}); got != "Cost, as Example Hosts says: Billed per second." {
		t.Fatalf("a start card's cost %q", got)
	}
	if got := BillingLine(i18n.En, "Example Hosts", wire.CloudInstance{}); got != "Cost: unknown." {
		t.Fatalf("a start card's cost when the provider says nothing %q", got)
	}
	if CreateClass(wire.CloudCostPaid) != proto.DecisionInPerson || CreateClass(wire.CloudCostUnknown) != proto.DecisionInPerson {
		t.Fatal("a create that is not free must be the owner's in person")
	}
}
