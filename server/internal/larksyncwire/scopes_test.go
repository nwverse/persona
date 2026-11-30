package larksyncwire

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// The fixture records the official API requirements, independently of the requested packs. In particular,
// field permissions and similarly named list/get permissions must not stand in for API access.
func TestScopePacksCoverSyncReaders(t *testing.T) {
	raw, err := os.ReadFile("testdata/sync_scope_requirements.json")
	if err != nil {
		t.Fatal(err)
	}
	var requirements []struct {
		Reader   string   `json:"reader"`
		URL      string   `json:"url"`
		AnyOf    []string `json:"any_of"`
		FullOnly bool     `json:"full_only"`
	}
	if err := json.Unmarshal(raw, &requirements); err != nil {
		t.Fatal(err)
	}
	for _, tier := range []string{TierDocs, TierFull} {
		scopes := ScopesFor(tier)
		seen := map[string]bool{}
		for _, scope := range scopes {
			if seen[scope] {
				t.Errorf("%s requests duplicate scope %s", tier, scope)
			}
			seen[scope] = true
		}
		for _, required := range requirements {
			if required.FullOnly && tier != TierFull {
				continue
			}
			if !slices.ContainsFunc(required.AnyOf, func(scope string) bool { return slices.Contains(scopes, scope) }) {
				t.Errorf("%s: %s requires one of %v (%s)", tier, required.Reader, required.AnyOf, required.URL)
			}
		}
	}
}

func TestMissingScopes(t *testing.T) {
	if got := MissingScopes(TierDocs, ScopesFor(TierDocs)); got != nil {
		t.Fatalf("all docs scopes granted: got %v, want nil", got)
	}
	if got := MissingScopes(TierFull, ScopesFor(TierFull)); got != nil {
		t.Fatalf("all full scopes granted: got %v, want nil", got)
	}
	// Extra whitespace and extra scopes from TierFull still satisfy TierDocs cleanly.
	withSpaces := make([]string, 0, len(ScopesFor(TierFull)))
	for _, s := range ScopesFor(TierFull) {
		withSpaces = append(withSpaces, " "+s+" ")
	}
	if got := MissingScopes(TierDocs, withSpaces); got != nil {
		t.Fatalf("trimmed full scopes for docs tier: got %v, want nil", got)
	}

	// Docs tier missing two specific scopes reports only those two in ScopesDocs order (no IM scopes).
	partialDocs := slices.DeleteFunc(ScopesFor(TierDocs), func(s string) bool {
		return s == "search:docs:read" || s == "minutes:minutes.search:read"
	})
	wantDocs := []string{"search:docs:read", "minutes:minutes.search:read"}
	if got := MissingScopes(TierDocs, partialDocs); !slices.Equal(got, wantDocs) {
		t.Fatalf("partial docs missing = %v, want %v", got, wantDocs)
	}
	// Unknown tier falls back to TierDocs, matching ScopesFor.
	if got := MissingScopes("unknown", partialDocs); !slices.Equal(got, wantDocs) {
		t.Fatalf("unknown tier missing = %v, want %v", got, wantDocs)
	}

	// Full tier with only docs scopes granted reports exactly ScopesFullExtra.
	if got := MissingScopes(TierFull, ScopesFor(TierDocs)); !slices.Equal(got, ScopesFullExtra) {
		t.Fatalf("full tier with docs granted = %v, want %v", got, ScopesFullExtra)
	}
	// Empty granted list reports the entire tier pack.
	if got := MissingScopes(TierDocs, nil); !slices.Equal(got, ScopesFor(TierDocs)) {
		t.Fatalf("nil granted = %v, want %v", got, ScopesFor(TierDocs))
	}
}
