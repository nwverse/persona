package eventbus

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

func testImpliedExt(t *testing.T, id, version string, installedAt time.Time, source string, granted extension.Permissions, subscribe []string) *extension.Extension {
	t.Helper()
	eventsRaw, err := json.Marshal([]map[string]any{{"id": id, "subscribe": subscribe}})
	if err != nil {
		t.Fatal(err)
	}
	m := &extension.Manifest{
		ID:          id,
		Version:     version,
		Contributes: map[string]json.RawMessage{"events": eventsRaw},
	}
	return &extension.Extension{
		Record: extension.Record{
			ID:          id,
			Version:     version,
			Source:      source,
			InstalledAt: installedAt,
			Granted:     granted,
		},
		Full:     m,
		Manifest: m,
	}
}

func TestImpliedGrantStateLifecycleAndJSONRoundTrip(t *testing.T) {
	now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	all := []string{"agent.needs_you", "agent.finished", "inbox.changed"}
	ext := testImpliedExt(t, "example-ui", "1.0.0", now, extension.SourceInstalled, extension.Permissions{}, all)
	builtin := testImpliedExt(t, "builtin-ext", "1.0.0", now, extension.SourceBuiltin, extension.Permissions{}, all)
	dev := testImpliedExt(t, "dev-ext", "1.0.0", now, extension.SourceDev, extension.Permissions{}, all)
	declared := testImpliedExt(t, "declared-ext", "1.0.0", now, extension.SourceInstalled,
		extension.Permissions{Hub: []string{"agents.attention", "inbox.read"}}, all)

	if !ImpliedGrantable(ext) || ImpliedGrantable(builtin) || ImpliedGrantable(dev) || ImpliedGrantable(nil) {
		t.Fatal("ImpliedGrantable must admit installed extensions only")
	}
	if got := ImpliedTopicsFor(declared); len(got) != 0 {
		t.Fatalf("declared scopes must need no implied topics: %v", got)
	}

	var state ImpliedGrantState
	audits, changed := state.Consider(now, []string{"dormant-key"}, []*extension.Extension{ext, builtin, dev, declared}, nil)
	if !changed || len(audits) != 1 || audits[0].Action() != "event_scope_implied" || audits[0].ID() != "example-ui" {
		t.Fatalf("unexpected consider result: changed=%v audits=%+v", changed, audits)
	}
	if !slices.Equal(state.GrantTopics("example-ui"), all) || !slices.Equal(state.ImpliedEvents(ext), all) {
		t.Fatalf("unexpected granted topics: %v / %v", state.GrantTopics("example-ui"), state.ImpliedEvents(ext))
	}
	if !state.Hears(ext, "inbox.changed") || state.Hears(declared, "inbox.changed") {
		t.Fatal("Hears mismatch")
	}

	// JSON wire format must keep the exact persisted setting keys.
	raw, err := json.Marshal(state.Clone())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded ImpliedGrantState
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !slices.Equal(decoded.GrantTopics("example-ui"), all) || decoded.ConsideredCount() != 2 {
		t.Fatalf("round-trip mismatch: topics=%v considered=%d raw=%s", decoded.GrantTopics("example-ui"), decoded.ConsideredCount(), raw)
	}

	// Revoking an unscoped topic returns ErrNoImpliedEvent; revoking one topic keeps the rest.
	if _, err := state.Revoke(ext, "kb.changed"); !errors.Is(err, ErrNoImpliedEvent) {
		t.Fatalf("expected ErrNoImpliedEvent, got %v", err)
	}
	gone, err := state.Revoke(ext, "inbox.changed")
	if err != nil || !slices.Equal(gone, []string{"inbox.changed"}) {
		t.Fatalf("revoke single topic: gone=%v err=%v", gone, err)
	}
	if state.Hears(ext, "inbox.changed") || !state.Hears(ext, "agent.finished") {
		t.Fatal("single-topic revoke must stop only the named topic")
	}

	// Re-considering the same install (after clearing considered as an older manager rollback would) keeps revoked topics revoked.
	delete(state.considered, "example-ui")
	audits, changed = state.Consider(now.Add(time.Minute), nil, []*extension.Extension{ext}, nil)
	if !changed || len(audits) != 1 || state.Hears(ext, "inbox.changed") || !state.Hears(ext, "agent.finished") {
		t.Fatalf("re-consider restored revoked topic: changed=%v audits=%+v topics=%v", changed, audits, state.GrantTopics("example-ui"))
	}

	// Revoking all clears remaining topics and subsequent revoke is a no-op.
	gone, err = state.Revoke(ext, "")
	if err != nil || !slices.Equal(gone, []string{"agent.needs_you", "agent.finished"}) {
		t.Fatalf("revoke all: gone=%v err=%v", gone, err)
	}
	if again, err := state.Revoke(ext, ""); err != nil || len(again) != 0 {
		t.Fatalf("second revoke should be a no-op: gone=%v err=%v", again, err)
	}
	if len(state.ImpliedEvents(ext)) != 0 {
		t.Fatalf("expected no remaining implied events, got %v", state.ImpliedEvents(ext))
	}
}

func TestImpliedGrantStateInstallIsolationPruningAndUpgrade(t *testing.T) {
	t0 := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	all := []string{"agent.needs_you", "agent.finished", "inbox.changed"}
	ext := testImpliedExt(t, "example-ui", "1.0.0", t0, extension.SourceInstalled, extension.Permissions{}, all)

	// Seed an older install (InstalledAt - 1h) and a vanished extension key; Consider must neither inherit nor retain them.
	var state ImpliedGrantState
	state.considered = map[string]installRevision{"example-gone": {InstalledAt: 1, Version: "1.0.0"}}
	state.grants = map[string]impliedGrant{
		"example-ui":   {Rev: installRevision{InstalledAt: t0.Add(-time.Hour).Unix(), Version: "1.0.0"}, Topics: []impliedEvent{{Topic: "agent.finished", At: t0}}, Revoked: []string{"inbox.changed"}},
		"example-gone": {Rev: installRevision{InstalledAt: 1, Version: "1.0.0"}, Topics: []impliedEvent{{Topic: "inbox.changed", At: t0}}},
	}
	_, changed := state.Consider(t0, nil, []*extension.Extension{ext}, nil)
	if !changed || state.HasGrant("example-gone") || state.HasConsidered("example-gone") {
		t.Fatalf("vanished extension must be pruned: changed=%v hasGrant=%v hasConsidered=%v", changed, state.HasGrant("example-gone"), state.HasConsidered("example-gone"))
	}
	// Earlier install's revocation must not carry over to a fresh install with a new InstalledAt.
	if !slices.Equal(state.GrantTopics("example-ui"), all) {
		t.Fatalf("new install must not inherit earlier install's revocations: %v", state.GrantTopics("example-ui"))
	}

	// Upgrading via NoteOwnRevision ends the grant for the old version and emits event_scope_implied_ended.
	upgraded := testImpliedExt(t, "example-ui", "1.1.0", t0, extension.SourceInstalled, extension.Permissions{}, all)
	audit, noted := state.NoteOwnRevision(upgraded, ext, nil)
	if !noted || audit == nil || audit.Action() != "event_scope_implied_ended" {
		t.Fatalf("expected event_scope_implied_ended audit: noted=%v audit=%+v", noted, audit)
	}
	if state.Hears(upgraded, "agent.finished") {
		t.Fatal("upgraded version must not inherit prior version's implied grant")
	}

	// Forget removes both grant and considered entries.
	if !state.Forget("example-ui") || state.HasGrant("example-ui") || state.HasConsidered("example-ui") {
		t.Fatal("Forget must remove grant and considered entries")
	}
	if state.Forget("example-ui") {
		t.Fatal("second Forget must report false")
	}
}

func TestImpliedGrantStateStoredShape(t *testing.T) {
	const stored = `{"considered":{"a":{"installed_at":5,"version":"1"}},"grants":{"a":{"rev":{"installed_at":5,"version":"1"},"topics":[{"topic":"agent.finished","at":"2026-09-01T00:00:00Z"}],"revoked":["inbox.changed"]}}}`
	var state ImpliedGrantState
	if err := json.Unmarshal([]byte(stored), &state); err != nil {
		t.Fatal(err)
	}
	if raw, err := json.Marshal(state.Clone()); err != nil || string(raw) != stored || ImpliedEventGrantsKey != "extension_event_scope_grants" {
		t.Fatalf("stored shape changed: %s (%v)", raw, err)
	}
}
