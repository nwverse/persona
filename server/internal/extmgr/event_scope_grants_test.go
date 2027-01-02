package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/eventbus"
)

func installEventPackage(t *testing.T, h *Manager, id string, permissions map[string]any, subscribe []string) {
	t.Helper()
	dir := uiPackage(t)
	path := filepath.Join(dir, extension.ManifestFile)
	raw, _ := os.ReadFile(path)
	var manifest map[string]any
	_ = json.Unmarshal(raw, &manifest)
	manifest["id"] = id
	permissions["launcher_keys"] = true
	manifest["permissions"] = permissions
	manifest["contributes"] = map[string]any{"ui": []any{map[string]any{"id": "home", "title": "Home", "placement": "plugin_page"}},
		"events": []any{map[string]any{"id": id, "subscribe": subscribe}}}
	raw, _ = json.Marshal(manifest)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	mux := h.routes()
	code, pv := call(t, mux, "POST", "/api/v1/extensions/-/preview", h.cfg.Token, `{"source":"dir:`+dir+`"}`)
	if code != 200 {
		t.Fatalf("preview %s: %d %v", id, code, pv)
	}
	if id != "example-declared" && !strings.Contains(fmt.Sprint(pv["warnings"]), "contributes.events") && permissions["hub_api"] == nil {
		t.Fatalf("%s: a subscription without its scope is warned of before installing: %v", id, pv["warnings"])
	}
	if code, out := call(t, mux, "POST", "/api/v1/extensions/-/install", h.cfg.Token,
		fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, pv["preview_id"], pv["permissions_digest"])); code != 200 {
		t.Fatalf("install %s: %d %v", id, code, out)
	}
}

func eventAudits(store *extensionStore, id string) []string {
	var out []string
	for _, a := range store.audits() {
		if a.plugin == id && strings.HasPrefix(a.action, "event_scope_implied") {
			var d struct {
				Topics []string `json:"topics"`
			}
			_ = json.Unmarshal(a.detail, &d)
			out = append(out, a.action+" "+strings.Join(d.Topics, ","))
		}
	}
	return out
}

func restartEventGrants(ps *extensions) { restartEventGrantsListed(ps, true) }

func restartEventGrantsListed(ps *extensions, listed bool) {
	ps.eventGrants.mu.Lock()
	ps.eventGrants.settings = eventbus.ImpliedGrantState{}
	ps.eventGrants.audits = nil
	ps.eventGrants.mu.Unlock()
	ps.loadEventGrants(context.Background(), listed)
}

func storedEventGrants(t *testing.T, store *extensionStore) eventbus.ImpliedGrantState {
	t.Helper()
	var saved eventbus.ImpliedGrantState
	if _, err := store.Setting(context.Background(), eventbus.ImpliedEventGrantsKey, &saved); err != nil {
		t.Fatal(err)
	}
	return saved
}

func editEventGrantsRaw(t *testing.T, store *extensionStore, edit func(map[string]any)) {
	t.Helper()
	var raw map[string]any
	if _, err := store.Setting(context.Background(), eventbus.ImpliedEventGrantsKey, &raw); err != nil {
		t.Fatal(err)
	}
	if raw == nil {
		raw = map[string]any{}
	}
	edit(raw)
	if err := store.PutSetting(context.Background(), eventbus.ImpliedEventGrantsKey, raw); err != nil {
		t.Fatal(err)
	}
}

// #19435 & #19652: end-to-end manager wiring for implied event grants, server-computed can_revoke_implied_events,
// DELETE …/-/implied-events, delivery, audits, restart idempotency, and uninstall cleanup.
// Pure state-machine edge cases (install isolation, pruning, upgrade transitions) live in eventbus/implied_grants_test.go.
func TestImpliedEventGrantsForOlderInstalls(t *testing.T) {
	h, store := extensionTestHub(t)
	ps := h.extensions
	ctx := context.Background()
	all := []string{"agent.needs_you", "agent.finished", "inbox.changed"}
	installEventPackage(t, h, "example-ui", map[string]any{}, all)
	installEventPackage(t, h, "example-kb", map[string]any{"hub": []any{"kb.read"}}, []string{"agent.finished"})
	installEventPackage(t, h, "example-declared", map[string]any{"hub": []any{"agents.attention", "inbox.read"}}, all)
	installEventPackage(t, h, "example-legacy", map[string]any{"hub_api": true}, all)

	told := func(topic string) []string { return ps.eventSubscribers(topic) }
	if err := store.PutSetting(ctx, eventbus.ImpliedEventGrantsKey, eventbus.ImpliedGrantState{}); err != nil {
		t.Fatal(err)
	}
	restartEventGrants(ps)
	for _, topic := range all {
		want := []string{"example-declared", "example-legacy", "example-ui"}
		if topic == "agent.finished" {
			want = []string{"example-declared", "example-kb", "example-legacy", "example-ui"}
		}
		if got := told(topic); !slices.Equal(got, want) {
			t.Errorf("%s: told %v, want %v", topic, got, want)
		}
	}
	if got := eventAudits(store, "example-ui"); !slices.Equal(got, []string{"event_scope_implied agent.needs_you,agent.finished,inbox.changed"}) {
		t.Fatalf("the implied grant's audit: %v", got)
	}
	if got := eventAudits(store, "example-kb"); !slices.Equal(got, []string{"event_scope_implied agent.finished"}) {
		t.Fatalf("the implied grant's audit: %v", got)
	}
	for _, id := range []string{"example-declared", "example-legacy"} {
		if got := eventAudits(store, id); len(got) != 0 {
			t.Fatalf("%s holds a scope and needs no implied grant: %v", id, got)
		}
	}
	if saved := storedEventGrants(t, store); len(saved.GrantTopics("example-ui")) != 3 || saved.ConsideredCount() != 4 {
		t.Fatalf("saved topics=%v considered=%d", saved.GrantTopics("example-ui"), saved.ConsideredCount())
	}

	restartEventGrants(ps)
	restartEventGrants(ps)
	if got := eventAudits(store, "example-ui"); len(got) != 1 {
		t.Fatalf("granted again on a restart: %v", got)
	}
	if !slices.Contains(told("inbox.changed"), "example-ui") {
		t.Fatal("a restart dropped the implied grant")
	}

	mux := h.routes()
	master := h.cfg.Token
	implied := func() (string, bool) {
		_, d := call(t, mux, "GET", "/api/v1/extensions/example-ui/-/", master, "")
		canRevoke, _ := d["can_revoke_implied_events"].(bool)
		for _, line := range d["permissions"].([]any) {
			if l := line.(map[string]any); l["key"] == "implied_events" {
				return fmt.Sprint(l["detail"]), canRevoke
			}
		}
		return "", canRevoke
	}
	if got, canRevoke := implied(); !strings.Contains(got, "Agent") || !strings.Contains(got, "收件箱") || !canRevoke {
		t.Fatalf("implied grant & affordance: detail=%q canRevoke=%v", got, canRevoke)
	}
	if code, d := call(t, mux, "GET", "/api/v1/extensions/example-ui/-/", deviceToken("dev_phone", roleFull), ""); code != 200 || d["can_revoke_implied_events"] != true {
		t.Fatalf("full-rights device must see can_revoke_implied_events=true: code=%d got=%v", code, d["can_revoke_implied_events"])
	}
	if code, _ := call(t, mux, "GET", "/api/v1/extensions/example-ui/-/", deviceToken("dev_watch", "readonly"), ""); code != 403 {
		t.Fatalf("restricted device detail must be refused: code=%d", code)
	}
	// Direct detail() parity with full(): restricted roles stay false; full owner (including SourceHubJSON) stays true.
	if snap := ps.reg.Snapshot("example-ui"); snap != nil {
		for _, role := range []string{"readonly", roleAnswer, "scoped", roleExtension} {
			if ps.detail(withPrincipal(ctx, principal{ID: "dev_" + role, Role: role}), snap).CanRevokeImpliedEvents {
				t.Fatalf("role %q must not receive CanRevokeImpliedEvents=true", role)
			}
		}
		roSnap := *snap
		roSnap.Record.Source = extension.SourceHubJSON
		for _, target := range []*extension.Extension{snap, &roSnap} {
			if !ps.detail(withPrincipal(ctx, principal{Role: roleFull, Owner: true}), target).CanRevokeImpliedEvents {
				t.Fatalf("full owner must receive CanRevokeImpliedEvents=true for source=%s", target.Record.Source)
			}
		}
	}
	if _, d := call(t, mux, "GET", "/api/v1/extensions/example-declared/-/", master, ""); strings.Contains(fmt.Sprint(d["permissions"]), "implied_events") || d["can_revoke_implied_events"] != nil {
		t.Fatalf("declared extension must omit implied_events and can_revoke_implied_events: %v", d["can_revoke_implied_events"])
	}

	waitLong(t, "example-ui running", func() bool { p := ps.get("example-ui"); return p != nil && p.proc != nil && p.proc.Ready() })
	b1Emit(h, "agent.finished", map[string]any{"machine_id": "mac", "session_id": "s1", "title": "Done"})
	waitLong(t, "agent.finished told through the implied grant", func() bool {
		_, out := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/home", master, `{}`)
		return strings.Contains(fmt.Sprint(out["view"]), "value:1")
	})

	if code, _ := call(t, mux, "DELETE", "/api/v1/extensions/example-ui/-/implied-events?topic=inbox.changed", deviceToken("dev_watch", "readonly"), ""); code == 200 {
		t.Fatal("a read-only device revoked a grant")
	}
	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/example-ui/-/implied-events?topic=kb.changed", master, ""); code != 400 {
		t.Fatalf("revoking what no implied grant holds: %d %v", code, out)
	}
	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/example-ui/-/implied-events?topic=inbox.changed", deviceToken("dev_phone", roleFull), ""); code != 200 || out["can_revoke_implied_events"] != true {
		t.Fatalf("revoke one topic keeps remaining revoke affordance: %d %v", code, out)
	}
	if slices.Contains(told("inbox.changed"), "example-ui") || !slices.Contains(told("agent.finished"), "example-ui") {
		t.Fatal("revoking one topic stops that one only")
	}
	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/example-ui/-/implied-events", master, ""); code != 200 || out["can_revoke_implied_events"] != nil {
		t.Fatalf("revoke all clears revoke affordance: %d %v", code, out)
	}
	for _, topic := range all {
		if slices.Contains(told(topic), "example-ui") {
			t.Errorf("%s: still told after the revoke", topic)
		}
	}
	if got, canRevoke := implied(); got != "" || canRevoke {
		t.Fatalf("a revoked grant is still shown: detail=%q canRevoke=%v", got, canRevoke)
	}
	call(t, mux, "DELETE", "/api/v1/extensions/example-ui/-/implied-events", master, "")
	got := eventAudits(store, "example-ui")
	if len(got) != 3 || got[1] != "event_scope_implied_revoke inbox.changed" || got[2] != "event_scope_implied_revoke agent.needs_you,agent.finished" {
		t.Fatalf("the audit of the revokes: %v", got)
	}
	restartEventGrants(ps)
	if slices.Contains(told("agent.finished"), "example-ui") || len(eventAudits(store, "example-ui")) != 3 {
		t.Fatal("a restart gave back a revoked grant")
	}

	installEventPackage(t, h, "example-newer", map[string]any{}, all)
	restartEventGrants(ps)
	for _, topic := range all {
		if slices.Contains(told(topic), "example-newer") {
			t.Errorf("%s: a new install without the scope is told", topic)
		}
	}
	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/example-kb/-/", master, ""); code != 200 {
		t.Fatalf("uninstall: %d %v", code, out)
	}
	after := storedEventGrants(t, store)
	if after.HasGrant("example-kb") || after.HasConsidered("example-kb") {
		t.Fatalf("uninstalled extension grant/considered stayed")
	}
}

// Manager persistence & retry integration (#19435): failed Load lists nothing, rollback re-check preserves
// revoked topics, and a failed setting write retries in the background.
func TestImpliedEventGrantsArePerInstall(t *testing.T) {
	retry := eventGrantsRetry
	eventGrantsRetry = 10 * time.Millisecond
	t.Cleanup(func() { eventGrantsRetry = retry })
	h, store := extensionTestHub(t)
	ps := h.extensions
	ctx := context.Background()
	all := []string{"agent.needs_you", "agent.finished", "inbox.changed"}
	told := func(topic, id string) bool { return slices.Contains(ps.eventSubscribers(topic), id) }
	installEventPackage(t, h, "example-ui", map[string]any{}, all)
	if told("agent.finished", "example-ui") {
		t.Fatal("installed by this manager without a scope, and told")
	}

	editEventGrantsRaw(t, store, func(m map[string]any) { clear(m) })
	restartEventGrantsListed(ps, false)
	if told("agent.finished", "example-ui") || len(eventAudits(store, "example-ui")) != 0 || storedEventGrants(t, store).ConsideredCount() != 0 {
		t.Fatal("a start that did not list every row granted or marked")
	}
	restartEventGrants(ps)
	if !told("agent.finished", "example-ui") || len(eventAudits(store, "example-ui")) != 1 {
		t.Fatal("the next start that listed it did not grant it")
	}

	installEventPackage(t, h, "example-late", map[string]any{}, all)
	editEventGrantsRaw(t, store, func(m map[string]any) {
		if c, _ := m["considered"].(map[string]any); c != nil {
			delete(c, "example-late")
		}
	})
	restartEventGrants(ps)
	restartEventGrants(ps)
	if !told("inbox.changed", "example-late") || len(eventAudits(store, "example-late")) != 1 {
		t.Fatalf("an install by an older manager is granted once: %v", eventAudits(store, "example-late"))
	}
	if err := ps.revokeImpliedEvents(ctx, ps.reg.Snapshot("example-late"), "inbox.changed", "owner"); err != nil {
		t.Fatal(err)
	}
	editEventGrantsRaw(t, store, func(m map[string]any) {
		if c, _ := m["considered"].(map[string]any); c != nil {
			delete(c, "example-late")
		}
	})
	restartEventGrants(ps)
	if told("inbox.changed", "example-late") || !told("agent.finished", "example-late") {
		t.Fatal("a check of the same install gave back a revoked topic")
	}

	// An update of this manager's that still declares no scope ends the grant, audited, and is never checked again.
	editEventGrantsRaw(t, store, func(m map[string]any) {
		m["considered"].(map[string]any)["example-late"].(map[string]any)["version"] = "0.9.0"
		m["grants"].(map[string]any)["example-late"].(map[string]any)["rev"].(map[string]any)["version"] = "0.9.0"
	})
	restartEventGrantsListed(ps, false)
	old := *ps.reg.Snapshot("example-late")
	old.Record.Version = "0.9.0"
	ps.eventGrantsChanged(ctx, extension.Change{ID: "example-late", Kind: "upgraded", Old: &old})
	if got := eventAudits(store, "example-late"); got[len(got)-1] != "event_scope_implied_ended agent.needs_you,agent.finished" {
		t.Fatalf("the end of the grant with the update is audited: %v", got)
	}
	restartEventGrants(ps)
	if told("agent.finished", "example-late") {
		t.Fatal("the update was granted at the next start")
	}

	store.mu.Lock()
	store.failSetting = eventbus.ImpliedEventGrantsKey
	store.mu.Unlock()
	installEventPackage(t, h, "example-y", map[string]any{}, all)
	if storedEventGrants(t, store).HasConsidered("example-y") {
		t.Fatal("written while the database refused")
	}
	store.mu.Lock()
	store.failSetting = ""
	store.mu.Unlock()
	waitLong(t, "the note kept by the retry", func() bool { return storedEventGrants(t, store).HasConsidered("example-y") })
	restartEventGrants(ps)
	if told("inbox.changed", "example-y") || len(eventAudits(store, "example-y")) != 0 {
		t.Fatal("an install of this manager's was granted after its note failed to save")
	}
}
