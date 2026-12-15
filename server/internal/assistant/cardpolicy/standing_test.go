package cardpolicy

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestRevokedStandingScopesThreeState(t *testing.T) {
	appID := proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: "/real/app", Root: "/real/app", CommonDir: "/real/app/.git"}
	wtID := proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: "/wt/app/sub", Root: "/wt/app", CommonDir: "/real/app/.git"}
	otherID := proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: "/real/other", Root: "/real/other", CommonDir: "/real/other/.git"}

	sc, ok := NewRevokedScope("box", "/code/app", &appID)
	if !ok {
		t.Fatal("expected valid revoked scope")
	}
	scopes := AppendRevokedScope(nil, sc)
	// Round-trip JSON through Postgres jsonb representation.
	raw, err := json.Marshal(scopes)
	if err != nil {
		t.Fatal(err)
	}
	var loaded []RevokedScope
	if err := json.Unmarshal(raw, &loaded); err != nil || len(loaded) != 1 {
		t.Fatalf("unmarshal revoked scopes: %+v %v", loaded, err)
	}

	read := func(dir string) (proto.RepositoryIdentity, bool) {
		switch dir {
		case "/wt/app/sub":
			return wtID, true
		case "/code/other":
			return otherID, true
		default:
			return proto.RepositoryIdentity{}, false
		}
	}
	if got := MatchRevokedScopes(loaded, "box", []string{"/code/app"}, read); got != ScopeMatch {
		t.Fatalf("exact match = %v, want ScopeMatch", got)
	}
	if got := MatchRevokedScopes(loaded, "box", []string{"/wt/app/sub"}, read); got != ScopeMatch {
		t.Fatalf("linked worktree match = %v, want ScopeMatch", got)
	}
	if got := MatchRevokedScopes(loaded, "box", []string{"/code/other"}, read); got != ScopeNoMatch {
		t.Fatalf("disjoint repo = %v, want ScopeNoMatch", got)
	}
	if got := MatchRevokedScopes(loaded, "box", []string{"/code/other", "/wt/app/sub"}, read); got != ScopeMatch {
		t.Fatalf("multi-repo container with one revoked repo = %v, want ScopeMatch", got)
	}
	if got := MatchRevokedScopes(loaded, "box", []string{"/code/unknown"}, read); got != ScopeUnknown {
		t.Fatalf("unverifiable path on machine with revocation = %v, want ScopeUnknown", got)
	}
	// Machine with no revocations does not call readIdentity and returns ScopeNoMatch.
	called := false
	if got := MatchRevokedScopes(loaded, "other-box", []string{"/code/unknown"}, func(string) (proto.RepositoryIdentity, bool) {
		called = true
		return proto.RepositoryIdentity{}, false
	}); got != ScopeNoMatch || called {
		t.Fatalf("unrelated machine = %v (called=%v), want ScopeNoMatch without RPC", got, called)
	}

	// Narrower subdirectory regrant does NOT clear a repo-root revocation; equal-scope linked worktree regrant DOES clear it.
	if kept := ClearRegrantedScope(loaded, "box", "/wt/app/sub", &wtID); len(kept) != 1 {
		t.Fatalf("narrower regrant cleared root revocation: %+v", kept)
	}
	wtRootID := proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: "/wt/app", Root: "/wt/app", CommonDir: "/real/app/.git"}
	if cleared := ClearRegrantedScope(loaded, "box", "/wt/app", &wtRootID); len(cleared) != 0 {
		t.Fatalf("regrant did not clear revoked scope: %+v", cleared)
	}
}

func TestCheckStandingGrantFieldsRejectsInvalidInputs(t *testing.T) {
	for _, dir := range []string{"/", "/code", "~/code/example", "relative/path", "/code/*", "/code/app/../other", "/code/example/"} {
		if err := CheckStandingGrantFields(false, "box", dir, []string{"merge"}, nil, "quote", "main"); err == nil {
			t.Errorf("broad/ambiguous directory accepted: %q", dir)
		}
	}
	for _, tc := range []struct {
		name, machine, quote, source string
		actions                      []string
	}{
		{"machine", "", "quote", "main", []string{"merge"}},
		{"actions", "box", "quote", "main", []string{"all"}},
		{"quote", "box", "", "main", []string{"merge"}},
		{"source", "box", "quote", "", []string{"merge"}},
	} {
		if err := CheckStandingGrantFields(false, tc.machine, "/code/example", tc.actions, nil, tc.quote, tc.source); err == nil {
			t.Errorf("invalid %s accepted", tc.name)
		}
	}
}
