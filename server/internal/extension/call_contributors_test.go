package extension

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

// extensions.call_contributors is a scope of its own: the install screen says what it opens (never "the API of
// extension contributors"), the manifest takes it, and no all-scope grant includes or covers it.
func TestCallContributorsScope(t *testing.T) {
	ask := Permissions{Hub: []string{ScopeCallContributors}}
	literal := Permissions{Hub: []string{"extensions.call:contributors"}}
	for l, later := range map[i18n.Lang]string{i18n.En: "added later", i18n.ZhHans: "以后添加", i18n.Ja: "後から追加"} {
		title, ok := ScopeTitleIn(l, ScopeCallContributors)
		named, _ := ScopeTitleIn(l, ScopeCallPrefix+"contributors")
		if !ok || title != permissionText(l, "scope_call_contributors") || strings.Contains(title, "extension-permissions.") {
			t.Fatalf("%s: %q %v", l, title, ok)
		}
		if one := permissionText(l, "scope_call", i18n.Args{"id": "contributors"}); named != one || title == one {
			t.Fatalf("%s: wrong single-extension title: %q", l, named)
		}
		m := &Manifest{Permissions: ask}
		for _, lines := range [][]PermissionLine{ExplainIn(l, m), AddedIn(l, &Manifest{Permissions: literal}, m),
			AddedIn(l, &Manifest{Permissions: Permissions{HubAPI: true}}, m)} {
			if len(lines) != 1 || lines[0].Detail != title || !strings.Contains(title, "API") || !strings.Contains(title, later) {
				t.Fatalf("%s: missing disclosure of future API access: %+v", l, lines)
			}
		}
	}
	if InEveryScope(ScopeCallContributors) || slices.Contains(EveryScope(), ScopeCallContributors) {
		t.Fatal("an all-scope grant includes the contributors")
	}
	if literal.Covers(ask) || ask.Covers(literal) || (Permissions{HubAPI: true}).Covers(ask) || (Permissions{Hub: EveryScope()}).Covers(ask) ||
		(Permissions{Hub: []string{ScopeCallPrefix + "example-notes"}}).Covers(ask) || !ask.Covers(ask) {
		t.Fatal("only a grant naming extensions.call_contributors covers it")
	}
	if err := ask.validate(); err != nil {
		t.Fatal(err)
	}
}

// ContributesNow is exactly who is in the exporter's contributions_to_me: on, ready, with an item switched on, and
// never the exporter itself.
func TestContributesNow(t *testing.T) {
	ctx := context.Background()
	r, _, _ := newTestRegistry(t)
	installDir(t, r, func(m map[string]any) {
		m["id"] = "search"
		m["exports"] = map[string]any{"extension_points": []any{map[string]any{"id": "sources", "version": 1}}}
	})
	installDir(t, r, func(m map[string]any) {
		m["id"] = "notes"
		m["depends"] = []any{map[string]any{"id": "search"}}
		m["contributes"].(map[string]any)["search.sources"] = []any{map[string]any{"id": "notes"}}
	})
	installDir(t, r, func(m map[string]any) { m["id"] = "bystander" })
	if !r.ContributesNow(ctx, "search", "notes") {
		t.Fatal("a ready contributor")
	}
	for _, id := range []string{"search", "bystander", "missing", ""} {
		if r.ContributesNow(ctx, "search", id) {
			t.Fatalf("%q is no contributor", id)
		}
	}
	if err := r.SetContribution(ctx, "notes", "search.sources", "notes", false, "test"); err != nil {
		t.Fatal(err)
	}
	if r.ContributesNow(ctx, "search", "notes") {
		t.Fatal("its only item switched off")
	}
	_ = r.SetContribution(ctx, "notes", "search.sources", "notes", true, "test")
	if err := r.SetEnabled(ctx, "notes", false, "test"); err != nil {
		t.Fatal(err)
	}
	if r.ContributesNow(ctx, "search", "notes") {
		t.Fatal("switched off")
	}
	_ = r.SetEnabled(ctx, "notes", true, "test")
	if !r.ContributesNow(ctx, "search", "notes") {
		t.Fatal("on again")
	}
	if got := r.ContributionsTo("search")["sources"]; len(got) != 1 || got[0].Extension != "notes" || !json.Valid(got[0].Item) {
		t.Fatalf("contributions_to_me: %v", got)
	}
}

type contributorStore struct {
	*memStore
	reads []string
}

func (s *contributorStore) ExtensionSecrets(ctx context.Context, id string) (map[string]string, error) {
	s.reads = append(s.reads, id)
	return s.memStore.ExtensionSecrets(ctx, id)
}

func contributorRegistry(t testing.TB, unrelated int) (*Registry, *contributorStore) {
	t.Helper()
	store := &contributorStore{memStore: newMemStore()}
	r := NewRegistry(t.TempDir(), store, rot13{}, 0)
	add := func(id string, deps ...string) *Manifest {
		m := &Manifest{ID: id, Runtime: &Runtime{}}
		for _, dep := range deps {
			m.Depends = append(m.Depends, Dependency{ID: dep})
		}
		r.extensions[id] = &Extension{Record: Record{ID: id, Enabled: true, Source: SourceInstalled}, Full: m, Manifest: m}
		store.rows[id] = r.extensions[id].Record
		return m
	}
	add("search").Exports = &Exports{ExtensionPoints: []ExportedPoint{{ID: "sources", Version: 1}}}
	add("key").Secrets = []SecretSpec{{Name: "api_key", Required: true}}
	add("storage", "key")
	add("notes", "search", "storage").Contributes = map[string]json.RawMessage{"search.sources": json.RawMessage(`[{"id":"first"},{"id":"second"}]`)}
	r.extensions["notes"].Record.Aliases = []string{"former-notes"}
	for n := range unrelated {
		add(fmt.Sprintf("other-%d", n), "search")
	}
	if err := r.SetSecret(t.Context(), "key", "api_key", "test", "test"); err != nil {
		t.Fatal(err)
	}
	store.reads = nil
	return r, store
}

func TestContributorReadsOnlyDependencies(t *testing.T) {
	ctx := t.Context()
	r, store := contributorRegistry(t, 30)
	for _, id := range []string{"missing", "other-0", "Notes", "search"} {
		if r.ContributesNow(ctx, "search", id) || len(store.reads) != 0 {
			t.Fatalf("unrelated %s read secrets for %v", id, store.reads)
		}
	}
	if p, _ := r.ContributorSnapshot(ctx, "search", "former-notes"); p == nil || p.Record.ID != "notes" {
		t.Fatal("committed alias did not resolve to notes")
	}
	slices.Sort(store.reads)
	if !slices.Equal(store.reads, []string{"key", "notes", "search", "storage"}) {
		t.Fatalf("secret reads: %v", store.reads)
	}
	if err := r.DeleteSecret(ctx, "key", "api_key", "test"); err != nil {
		t.Fatal(err)
	}
	if r.ContributesNow(ctx, "search", "notes") || len(r.ContributionsToContext(ctx, "search")) != 0 {
		t.Fatal("missing transitive secret must hide the contributor")
	}
}

func BenchmarkContributesNow(b *testing.B) {
	r, store := contributorRegistry(b, 100)
	for b.Loop() {
		store.reads = store.reads[:0]
		if !r.ContributesNow(b.Context(), "search", "notes") {
			b.Fatal("missing contributor")
		}
	}
}
