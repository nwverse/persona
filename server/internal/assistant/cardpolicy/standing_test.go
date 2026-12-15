package cardpolicy

import (
	"errors"
	"testing"
)

func TestRevokedStandingScopes(t *testing.T) {
	scopes, added := AppendRevokedStandingScope(nil, "box", "/code/app/")
	if !added || len(scopes) != 1 || scopes[0] != "box\n/code/app" {
		t.Fatalf("unexpected scopes: %+v added=%v", scopes, added)
	}
	if same, dup := AppendRevokedStandingScope(scopes, "box", "/code/app"); dup || len(same) != 1 {
		t.Fatalf("duplicate scope added: %+v dup=%v", same, dup)
	}
	if same, empty := AppendRevokedStandingScope(scopes, "", "/code/app"); empty || len(same) != 1 {
		t.Fatalf("empty machine added: %+v", same)
	}
	exact := func(machine, grantDir, targetDir string) (bool, error) {
		return grantDir == targetDir, nil
	}
	if !MatchesRevokedStanding(scopes, "box", "/code/app", exact) {
		t.Fatal("expected matching revoked scope to block")
	}
	if MatchesRevokedStanding(scopes, "box", "/code/other", exact) {
		t.Fatal("unrelated dir matched revoked scope")
	}
	if MatchesRevokedStanding(scopes, "other", "/code/app", exact) {
		t.Fatal("unrelated machine matched revoked scope")
	}
	failMatch := func(string, string, string) (bool, error) { return false, errors.New("lookup failed") }
	if !MatchesRevokedStanding(scopes, "box", "/code/other", failMatch) {
		t.Fatal("scope match error must fail closed")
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
