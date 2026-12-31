package nodeupdate

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

// recordingGate is a resident's admission that writes down what the swap asks of it.
type recordingGate struct {
	mu          sync.Mutex
	calls       []string
	grace       time.Duration
	busy        bool
	preparing   bool
	paused      bool
	announceErr error
	reopened    chan struct{} // one for each CancelAnnouncement
}

func newRecordingGate() *recordingGate { return &recordingGate{reopened: make(chan struct{}, 8)} }

func (g *recordingGate) note(call string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, call)
}

func (g *recordingGate) took() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := g.calls
	g.calls = nil
	return out
}

func (g *recordingGate) isPaused() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.paused
}

func (g *recordingGate) Preparing() bool          { return g.preparing }
func (g *recordingGate) SetGrace(d time.Duration) { g.grace = d; g.note("grace") }
func (g *recordingGate) Prepare(context.Context) error {
	g.note("prepare")
	g.mu.Lock()
	g.paused = true
	g.mu.Unlock()
	return nil
}
func (g *recordingGate) Announce(context.Context) error { g.note("announce"); return g.announceErr }
func (g *recordingGate) Resume() {
	g.note("resume")
	g.mu.Lock()
	g.paused = false
	g.mu.Unlock()
}
func (g *recordingGate) CancelAnnouncement() { g.note("unannounce"); g.reopened <- struct{}{} }
func (g *recordingGate) Freeze(onlyIdle bool) bool {
	if onlyIdle && g.busy {
		return false
	}
	g.note("freeze")
	g.mu.Lock()
	g.paused = true
	g.mu.Unlock()
	return true
}

func (g *recordingGate) mark() error { g.note("mark"); return nil }

func sock(t *testing.T, u BundleUpdate, kind, input string) (map[string]any, func()) {
	t.Helper()
	resp, post, handled := u.HandleSock(t.Context(), kind, json.RawMessage(input))
	if !handled {
		t.Fatalf("%s was not handled", kind)
	}
	return resp.(map[string]any), post
}

func TestBundleParkPrepareCancelAndTTLExpiry(t *testing.T) {
	gate, park := newRecordingGate(), NewBundlePark(nil)
	u := NewBundleUpdate(park, gate, gate.mark)
	token, err := u.prepare(t.Context(), 2*time.Second, time.Minute)
	if err != nil || token == "" || gate.grace != 2*time.Second {
		t.Fatalf("prepare = (%q, %v) with grace %v, want a token", token, err, gate.grace)
	}
	if got := gate.took(); !slices.Equal(got, []string{"grace", "prepare", "mark", "announce"}) {
		t.Fatalf("prepare asked the gate %q", got)
	}
	// Idempotent re-prepare returns the same token without re-draining.
	if again, err := u.prepare(t.Context(), 2*time.Second, time.Minute); err != nil || again != token || len(gate.took()) != 0 {
		t.Fatalf("second prepare = (%q, %v), want %q and no drain", again, err, token)
	}
	if u.cancel("wrong-token") || !gate.isPaused() {
		t.Fatal("a wrong token ended the park")
	}
	if !u.cancel(token) || gate.isPaused() || u.cancel(token) {
		t.Fatal("cancel did not end the park once")
	}
	<-gate.reopened
	if got := gate.took(); !slices.Equal(got, []string{"resume", "unannounce"}) {
		t.Fatalf("cancel asked the gate %q", got)
	}

	// The time limit resumes and clears the restart barrier if the swap never finishes.
	if _, err := u.prepare(t.Context(), time.Second, 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gate.reopened:
	case <-time.After(5 * time.Second):
		t.Fatal("the park outlived its time limit")
	}
	if gate.isPaused() || u.cancel("") {
		t.Fatal("still parked after the time limit")
	}
}

// Re-preparing starts the time limit anew: the limit of the park before it does not end this one.
func TestBundleParkIgnoresAnEarlierLimit(t *testing.T) {
	gate, park := newRecordingGate(), NewBundlePark(nil)
	u := NewBundleUpdate(park, gate, gate.mark)
	token, err := u.prepare(t.Context(), 0, time.Minute)
	if err != nil || gate.grace != defaultBundleHandoffGrace {
		t.Fatalf("prepare: %v, grace %v", err, gate.grace)
	}
	earlier := park.gen
	if _, err := u.prepare(t.Context(), 0, time.Minute); err != nil {
		t.Fatal(err)
	}
	u.expire(earlier)
	if !gate.isPaused() || !u.cancel(token) {
		t.Fatal("the earlier limit ended the renewed park")
	}
}

func TestBundleParkAFailedAnnouncementReopensTheNode(t *testing.T) {
	gate, park := newRecordingGate(), NewBundlePark(nil)
	gate.announceErr = errors.New("barrier refused")
	u := NewBundleUpdate(park, gate, gate.mark)
	if _, err := u.prepare(t.Context(), 0, 0); !errors.Is(err, gate.announceErr) {
		t.Fatalf("prepare: %v", err)
	}
	if got := gate.took(); !slices.Equal(got, []string{"grace", "prepare", "mark", "announce", "unannounce", "resume"}) || gate.isPaused() || u.cancel("") {
		t.Fatalf("asked the gate %q, paused %v", got, gate.isPaused())
	}
	gate.preparing = true
	if _, err := u.prepare(t.Context(), 0, 0); err == nil || len(gate.took()) != 0 {
		t.Fatalf("prepared during another reload: %v", err)
	}
}

func TestBundleUpdateSocketCommit(t *testing.T) {
	exits := 0
	gate, park := newRecordingGate(), NewBundlePark(func() { exits++ })
	u := NewBundleUpdate(park, gate, gate.mark)

	prep, _ := sock(t, u, "bundle_update.prepare", `{"handoff_grace_seconds":1,"park_ttl_seconds":5}`)
	token, _ := prep["token"].(string)
	if prep["ok"] != true || prep["parked"] != true || token == "" {
		t.Fatalf("prepare %v", prep)
	}
	if bad, post := sock(t, u, "bundle_update.commit_exit", `{"token":"wrong"}`); bad["ok"] != false || post != nil {
		t.Fatalf("mismatched token %v", bad)
	}
	gate.took()
	gate.busy = true // the park already drained it; what is left does not hold the exit back
	done, post := sock(t, u, "bundle_update.commit_exit", `{"token":"`+token+`"}`)
	if done["ok"] != true || done["exiting"] != true || post == nil || exits != 0 {
		t.Fatalf("commit %v, %d exits before the answer was written", done, exits)
	}
	if got := gate.took(); !slices.Equal(got, []string{"freeze", "mark"}) {
		t.Fatalf("commit asked the gate %q", got)
	}
	if post(); exits != 1 {
		t.Fatalf("%d exits", exits)
	}

	// Not parked any more: a busy node refuses, an idle one exits.
	if refused, _ := sock(t, u, "bundle_update.commit_exit", ``); refused["ok"] != false || len(gate.took()) != 0 {
		t.Fatalf("unparked busy commit %v", refused)
	}
	gate.busy = false
	if idle, _ := sock(t, u, "bundle_update.commit_exit", ``); idle["ok"] != true {
		t.Fatalf("unparked idle commit %v", idle)
	}
}

func TestBundleUpdateSocketRefusals(t *testing.T) {
	gate, park := newRecordingGate(), NewBundlePark(nil)
	u := NewBundleUpdate(park, gate, gate.mark)
	for _, tc := range []struct{ kind, input, want string }{
		{"bundle_update.prepare", `{"handoff_grace_seconds":-1}`, "handoff_grace_seconds out of range"},
		{"bundle_update.prepare", `{"handoff_grace_seconds":999999}`, "handoff_grace_seconds out of range"},
		{"bundle_update.prepare", `{"park_ttl_seconds":61}`, "park_ttl_seconds out of range"},
		{"bundle_update.prepare", `{"park_ttl_seconds":"x"}`, "invalid bundle_update.prepare input"},
		{"bundle_update.cancel", `{"token":1}`, "invalid bundle_update.cancel input"},
		{"bundle_update.commit_exit", `[]`, "invalid bundle_update.commit_exit input"},
	} {
		if resp, post := sock(t, u, tc.kind, tc.input); resp["ok"] != false || resp["error"] != tc.want || post != nil {
			t.Errorf("%s %s: %v, want %q", tc.kind, tc.input, resp, tc.want)
		}
	}
	if resp, _ := sock(t, u, "bundle_update.cancel", `{}`); resp["ok"] != true || resp["canceled"] != false {
		t.Errorf("cancel without a park: %v", resp)
	}
	if resp, _ := sock(t, BundleUpdate{}, "bundle_update.cancel", ``); resp["error"] != "resident reload unavailable" {
		t.Errorf("without a resident: %v", resp)
	}
	if _, _, handled := u.HandleSock(t.Context(), "bundle_update.other", nil); handled {
		t.Error("an unknown kind was handled")
	}
	if len(gate.took()) != 0 {
		t.Error("a refused call reached the gate")
	}
}
