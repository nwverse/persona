package models

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// circuitRig is a component whose Sorting runs on launcher.prim (model m-prim), with launcher.spare (m-spare) as
// Sorting's fallback, a circuit that opens after two calls, and a clock the test moves. The primary answers as fail
// says; the spare always answers.
type circuitRig struct {
	s    *Component
	mu   sync.Mutex
	fail int // the HTTP status the primary answers with; 0 is an answer
	hits map[string]int
	now  time.Time
}

func newCircuitRig(t *testing.T) *circuitRig {
	t.Helper()
	r := &circuitRig{hits: map[string]int{}, now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	f := newFakeHub().withMachine()
	f.ownModels = true
	r.s = newServiceOn(t, f, &memStoreL3{MemStore: &platformtest.MemStore{}})
	r.s.purposeHealth.MinSamples = 2
	r.s.purposeHealth.Now = func() time.Time {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.now
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		r.mu.Lock()
		r.hits[body.Model]++
		fail := r.fail
		r.mu.Unlock()
		if fail != 0 && body.Model != "m-spare" {
			w.WriteHeader(fail)
			_, _ = w.Write([]byte(`{"error":{"type":"api_error","message":"failing"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": body.Model, "stop_reason": "end_turn",
			"usage":   map[string]int{"input_tokens": 5, "output_tokens": 2},
			"content": []map[string]string{{"type": "text", "text": "ok:" + body.Model}}})
	}))
	t.Cleanup(srv.Close)
	var launchers []StoredLauncher
	for _, name := range []string{"prim", "spare"} {
		key, err := r.s.SealKey("k-" + name)
		if err != nil {
			t.Fatal(err)
		}
		launchers = append(launchers, StoredLauncher{KeySealed: key, ManagedLauncher: proto.ManagedLauncher{
			Name: name, Kind: "api", API: "messages", BaseURL: srv.URL, Model: "m-" + name}})
	}
	putLaunchers(t, r.s, launchers...)
	ctx := t.Context()
	if err := r.s.SaveModelRecord(ctx, "inbox.triage", 0, assistantwire.ModelBinding{Provider: "launcher.prim", Model: "m-prim", Effort: "off"}); err != nil {
		t.Fatal(err)
	}
	if err := r.s.PutSetting(ctx, PurposeFallbacksKey, map[string][]assistantwire.PurposeFallbackBinding{
		"inbox.triage": {{Provider: "launcher.spare"}}}); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *circuitRig) set(fail int, after time.Duration) {
	r.mu.Lock()
	r.fail = fail
	r.now = r.now.Add(after)
	r.mu.Unlock()
}

// call makes one call of purpose and says which model answered it ("" for none) and how many requests reached
// the primary's models for it.
func (r *circuitRig) call(t *testing.T, purpose string) (answered string, primary int) {
	t.Helper()
	r.mu.Lock()
	before := r.hits["m-prim"] + r.hits["m-title"]
	r.mu.Unlock()
	out, err := r.s.PurposeModel(purpose).Complete(t.Context(), "", "hello", 16)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err == nil {
		answered = out[len("ok:"):]
	}
	return answered, r.hits["m-prim"] + r.hits["m-title"] - before
}

func (r *circuitRig) sortingOpen() bool {
	return r.s.purposeHealth.isCoolingDown(PurposeHealthKey{Purpose: "inbox.triage", Provider: "launcher.prim", Model: "m-prim"})
}

// Sorting's open circuit holds for an operation on Sorting's own provider and model: it goes to Sorting's fallback
// and sends nothing to the failing primary. An operation the owner gave a model of its own does not follow it.
func TestTriageOperationFollowsSortingsOpenCircuit(t *testing.T) {
	r := newCircuitRig(t)
	if err := r.s.SaveModelRecord(t.Context(), assistantwire.PurposeInboxTriageTitle, 0, assistantwire.ModelBinding{
		Provider: "launcher.prim", Model: "m-title"}); err != nil {
		t.Fatal(err)
	}
	r.set(http.StatusInternalServerError, 0)
	for range 2 {
		r.call(t, "inbox.triage")
	}
	if !r.sortingOpen() {
		t.Fatal("Sorting's circuit did not open")
	}
	for _, op := range []string{assistantwire.PurposeInboxTriageItem, assistantwire.PurposeInboxTriageGroup, assistantwire.PurposeAgentNaming} {
		if answered, primary := r.call(t, op); answered != "m-spare" || primary != 0 {
			t.Errorf("%s with Sorting's circuit open: answered by %q, %d request(s) to the primary", op, answered, primary)
		}
	}
	if _, primary := r.call(t, assistantwire.PurposeInboxTriageTitle); primary != 1 {
		t.Errorf("an operation on a model of its own followed Sorting's circuit: %d request(s) to the primary", primary)
	}
}

// An outage seen by the operations opens Sorting's circuit, and with it every operation's, after as many failures as
// before they were split off; a failure that is the request's own (a 400) stays in the operation's window.
func TestTriageOperationFailuresCountInSortingsWindow(t *testing.T) {
	r := newCircuitRig(t)
	r.set(http.StatusBadRequest, 0)
	for range 2 {
		r.call(t, assistantwire.PurposeInboxTriageItem)
	}
	if r.sortingOpen() {
		t.Fatal("the operation's own failures opened Sorting's circuit")
	}
	r.set(0, 0)
	if answered, _ := r.call(t, assistantwire.PurposeInboxTriageGroup); answered != "m-prim" {
		t.Fatalf("a sibling left the primary after another operation's request failures: %q", answered)
	}

	r.set(http.StatusInternalServerError, 0)
	r.call(t, assistantwire.PurposeInboxTriageGroup)
	r.call(t, assistantwire.PurposeInboxTriagePromise)
	if !r.sortingOpen() {
		t.Fatal("two operations' upstream failures did not open Sorting's circuit")
	}
	for _, op := range []string{"inbox.triage", assistantwire.PurposeInboxTriageTitle} {
		if answered, primary := r.call(t, op); answered != "m-spare" || primary != 0 {
			t.Errorf("%s after the outage: answered by %q, %d request(s) to the primary", op, answered, primary)
		}
	}
}

// Once Sorting's open time is over, an operation's call is Sorting's probe: a failure opens Sorting's circuit again,
// a success closes it.
func TestTriageOperationProbesSortingsCircuit(t *testing.T) {
	r := newCircuitRig(t)
	r.set(http.StatusInternalServerError, 0)
	for range 2 {
		r.call(t, "inbox.triage")
	}
	r.set(http.StatusInternalServerError, PurposeCircuitCooldown+time.Minute)
	if r.sortingOpen() {
		t.Fatal("Sorting's circuit still cooling down past its open time")
	}
	if _, primary := r.call(t, assistantwire.PurposeInboxTriageRecheck); primary != 1 || !r.sortingOpen() {
		t.Fatalf("a failed probe by an operation: %d request(s) to the primary, Sorting open again: %v", primary, r.sortingOpen())
	}
	if answered, primary := r.call(t, assistantwire.PurposeInboxTriageItem); answered != "m-spare" || primary != 0 {
		t.Fatalf("after the failed probe: answered by %q, %d request(s) to the primary", answered, primary)
	}
	r.set(0, PurposeCircuitCooldown+time.Minute)
	if answered, _ := r.call(t, assistantwire.PurposeInboxTriageItem); answered != "m-prim" {
		t.Fatalf("the probe went to %q", answered)
	}
	if r.s.purposeHealth.IsTripped(PurposeHealthKey{Purpose: "inbox.triage", Provider: "launcher.prim", Model: "m-prim"}) {
		t.Fatal("an operation's successful probe left Sorting's circuit open")
	}
}
