package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestResolvePeopleAndCard(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/users/octocat":
			_, _ = w.Write([]byte(`{
				"login":"octocat",
				"type":"User",
				"name":"The Octocat",
				"company":"@github",
				"location":"San Francisco",
				"bio":"GitHub mascot",
				"avatar_url":"https://avatars.githubusercontent.com/u/583231?v=4",
				"html_url":"https://github.com/octocat",
				"followers":1000,
				"public_repos":8
			}`))
		case "/users/noname":
			_, _ = w.Write([]byte(`{
				"login":"noname",
				"type":"User",
				"name":"",
				"avatar_url":"https://avatars.githubusercontent.com/u/2?v=2",
				"html_url":"https://github.com/noname"
			}`))
		case "/users/example-org":
			_, _ = w.Write([]byte(`{
				"login":"example-org",
				"type":"Organization",
				"name":"Example Org"
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	c := New(Config{}, "laptop", func(context.Context, string) (string, error) { return "tok", nil })
	c.api = srv.URL
	c.client = srv.Client()
	c.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	res, err := c.ResolvePeople(context.Background(), wire.PeopleLookupResolveParams{
		Contribution: wire.PeopleLookupContributionID("github"),
		Queries: []string{
			"@octocat",
			"noname",
			"example-org",
			"missing-user",
			"not/a/path",
			"persona://person/github/octocat",
			"persona://person/lark/someone",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 3 {
		t.Fatalf("matches = %+v, want 3 (@octocat, noname, persona://person/github/octocat)", res.Matches)
	}
	first := res.Matches[0]
	if first.Query != "@octocat" || first.Name != "The Octocat" || first.Handle != "@octocat" ||
		first.AvatarRef != "avatar:octocat:4" || first.URL != "https://github.com/octocat" || first.SourceLabel != "GitHub" || !first.HasCard {
		t.Fatalf("octocat match = %+v", first)
	}
	second := res.Matches[1]
	if second.Query != "noname" || second.Name != "noname" || second.Handle != "@noname" || second.AvatarRef != "avatar:noname:2" {
		t.Fatalf("noname fallback = %+v", second)
	}
	// Cached hit: re-querying both positive (octocat) and negative (missing-user, example-org) does not call GitHub again.
	before := hits.Load()
	_, err = c.ResolvePeople(context.Background(), wire.PeopleLookupResolveParams{
		Contribution: wire.PeopleLookupContributionID("github"),
		Queries:      []string{"@octocat", "missing-user", "example-org"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != before {
		t.Fatalf("expected cache hit: before=%d after=%d", before, hits.Load())
	}

	// Card reuses cached user profile and returns bio/company/location fields and actions.
	card, err := c.PeopleCard(context.Background(), wire.PeopleLookupCardParams{
		Contribution: wire.PeopleLookupContributionID("github"),
		ID:           "octocat",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !card.Found || card.Name != "The Octocat" || len(card.CardFields) < 3 || len(card.Actions) != 2 {
		t.Fatalf("card = %+v", card)
	}
	if hits.Load() != before {
		t.Fatalf("card should reuse positive cache: before=%d after=%d", before, hits.Load())
	}

	// After negative TTL expires, missing-user is re-queried.
	mu.Lock()
	now = now.Add(peopleNegativeTTL + time.Second)
	mu.Unlock()
	_, _ = c.ResolvePeople(context.Background(), wire.PeopleLookupResolveParams{
		Contribution: wire.PeopleLookupContributionID("github"),
		Queries:      []string{"missing-user"},
	})
	if hits.Load() != before+1 {
		t.Fatalf("expected negative cache expiry: before=%d after=%d", before, hits.Load())
	}

	// Logout clears account-scoped people cache.
	c.resetAuthState()
	_, _ = c.PeopleCard(context.Background(), wire.PeopleLookupCardParams{
		Contribution: wire.PeopleLookupContributionID("github"),
		ID:           "octocat",
	})
	if hits.Load() != before+2 {
		t.Fatalf("expected cache clear on auth reset: before=%d after=%d", before, hits.Load())
	}
}

func TestParseGitHubPersonQuery(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"@octocat", "octocat", true},
		{"octocat", "octocat", true},
		{"github:octo-cat", "octo-cat", true},
		{"gh:@octo-cat", "octo-cat", true},
		{"persona://person/github/octocat", "octocat", true},
		{"persona://person/lark/alice", "", false},
		{"src/main.go", "", false},
		{"-leading-hyphen", "", false},
		{"has space", "", false},
	}
	for _, tc := range cases {
		got, ok := ParseGitHubPersonQuery(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseGitHubPersonQuery(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
