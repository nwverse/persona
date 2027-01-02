package github

import (
	"context"
	"fmt"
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
			"@noname",
			"co-pilot",
			"autopilot",
			"noname",
			"@example-org",
			"@missing-user",
			"not/a/path",
			"github:octocat",
			"gh:octocat",
			"persona://person/octocat",
			"persona://person/github/octocat",
			"persona://person/gh/octocat",
			"persona://person/lark/someone",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 7 {
		t.Fatalf("matches = %+v, want 7 (@octocat, @noname, github:octocat, gh:octocat, persona://person/octocat, persona://person/github/octocat, persona://person/gh/octocat)", res.Matches)
	}
	first := res.Matches[0]
	if first.Query != "@octocat" || first.Name != "The Octocat" || first.Handle != "@octocat" ||
		first.AvatarRef != "avatar:octocat:4" || first.URL != "https://github.com/octocat" || first.SourceLabel != "GitHub" || !first.HasCard {
		t.Fatalf("octocat match = %+v", first)
	}
	second := res.Matches[1]
	if second.Query != "@noname" || second.Name != "noname" || second.Handle != "@noname" || second.AvatarRef != "avatar:noname:2" {
		t.Fatalf("noname fallback = %+v", second)
	}
	if res.Matches[2].Query != "github:octocat" || res.Matches[3].Query != "gh:octocat" ||
		res.Matches[4].Query != "persona://person/octocat" ||
		res.Matches[5].Query != "persona://person/github/octocat" || res.Matches[6].Query != "persona://person/gh/octocat" {
		t.Fatalf("explicit prefix matches = %+v", res.Matches[2:])
	}
	// Cached hit: re-querying both positive (octocat) and negative (@missing-user, @example-org) does not call GitHub again.
	before := hits.Load()
	_, err = c.ResolvePeople(context.Background(), wire.PeopleLookupResolveParams{
		Contribution: wire.PeopleLookupContributionID("github"),
		Queries:      []string{"@octocat", "@missing-user", "@example-org"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != before {
		t.Fatalf("expected cache hit: before=%d after=%d", before, hits.Load())
	}

	// Card reuses cached user profile and accepts bare login IDs directly.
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

	// ui_lang localizes card field labels, stats, and action labels in zh-Hans and ja without extra API calls.
	cardZH, err := c.PeopleCard(context.Background(), wire.PeopleLookupCardParams{
		Contribution: wire.PeopleLookupContributionID("github"),
		ID:           "octocat",
		UILang:       "zh-Hans",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cardZH.CardFields) < 4 || cardZH.CardFields[0].Label != "简介" || cardZH.CardFields[1].Label != "公司" ||
		cardZH.CardFields[2].Label != "地点" || cardZH.CardFields[3].Value != "8 个仓库 · 1000 位关注者" ||
		cardZH.Actions[1].Label != "复制用户名" {
		t.Fatalf("zh-Hans card = %+v", cardZH)
	}
	cardJA, err := c.PeopleCard(context.Background(), wire.PeopleLookupCardParams{
		Contribution: wire.PeopleLookupContributionID("github"),
		ID:           "octocat",
		UILang:       "ja",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cardJA.CardFields) < 4 || cardJA.CardFields[0].Label != "自己紹介" || cardJA.CardFields[1].Label != "所属" ||
		cardJA.CardFields[2].Label != "所在地" || cardJA.CardFields[3].Value != "8 リポジトリ · 1000 フォロワー" ||
		cardJA.Actions[1].Label != "ハンドルをコピー" {
		t.Fatalf("ja card = %+v", cardJA)
	}
	if hits.Load() != before {
		t.Fatalf("localized card lookups should reuse cache: before=%d after=%d", before, hits.Load())
	}

	// After negative TTL expires, @missing-user is re-queried.
	mu.Lock()
	now = now.Add(peopleNegativeTTL + time.Second)
	mu.Unlock()
	_, _ = c.ResolvePeople(context.Background(), wire.PeopleLookupResolveParams{
		Contribution: wire.PeopleLookupContributionID("github"),
		Queries:      []string{"@missing-user"},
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

func TestResolvePeopleRejectsBareWordsWithoutHTTP(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		login := r.URL.Path[len("/users/"):]
		_, _ = w.Write([]byte(`{"login":"` + login + `","type":"User","name":"Stranger ` + login + `"}`))
	}))
	defer srv.Close()

	c := New(Config{}, "laptop", func(context.Context, string) (string, error) { return "tok", nil })
	c.api = srv.URL
	c.client = srv.Client()

	res, err := c.ResolvePeople(context.Background(), wire.PeopleLookupResolveParams{
		Contribution: wire.PeopleLookupContributionID("github"),
		Queries:      []string{"co-pilot", "autopilot", "noname", "sandbox", "workflow"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 0 {
		t.Fatalf("bare words must not resolve, got %+v", res.Matches)
	}
	if hits.Load() != 0 {
		t.Fatalf("bare words must not trigger GitHub HTTP requests, got %d hits", hits.Load())
	}

	// PeopleCard still accepts a bare login ID directly (from an already-resolved capsule).
	card, err := c.PeopleCard(context.Background(), wire.PeopleLookupCardParams{
		Contribution: wire.PeopleLookupContributionID("github"),
		ID:           "octocat",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !card.Found || card.ID != "octocat" || hits.Load() != 1 {
		t.Fatalf("PeopleCard(octocat) = %+v hits=%d, want Found with 1 hit", card, hits.Load())
	}
}

func TestParseGitHubPersonQuery(t *testing.T) {
	cases := []struct {
		in       string
		want     string
		explicit bool
		ok       bool
	}{
		{"@octocat", "octocat", true, true},
		{"octocat", "octocat", false, true},
		{"co-pilot", "co-pilot", false, true},
		{"autopilot", "autopilot", false, true},
		{"github:octo-cat", "octo-cat", true, true},
		{"gh:octo-cat", "octo-cat", true, true},
		{"gh:@octo-cat", "octo-cat", true, true},
		{"persona://person/octocat", "octocat", true, true},
		{"persona://person/@octocat", "octocat", true, true},
		{"persona://person/", "", false, false},
		{"persona://person/github/octocat", "octocat", true, true},
		{"persona://person/gh/octocat", "octocat", true, true},
		{"persona://person/lark/alice", "", false, false},
		{"lark:alice", "", false, false},
		{"src/main.go", "", false, false},
		{"-leading-hyphen", "", false, false},
		{"has space", "", false, false},
	}
	for _, tc := range cases {
		got, explicit, ok := ParseGitHubPersonQuery(tc.in)
		if ok != tc.ok || explicit != tc.explicit || got != tc.want {
			t.Errorf("ParseGitHubPersonQuery(%q) = (%q, %v, %v), want (%q, %v, %v)", tc.in, got, explicit, ok, tc.want, tc.explicit, tc.ok)
		}
	}
}

func TestResolvePeopleParallelAndPartialOnDeadline(t *testing.T) {
	var inFlight, maxInFlight atomic.Int32
	gate := make(chan struct{})
	twoEntered := make(chan struct{})
	var enteredCount atomic.Int32
	slowDone := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/alice", "/users/bob":
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			if enteredCount.Add(1) == 2 {
				close(twoEntered)
			}
			select {
			case <-gate:
			case <-r.Context().Done():
			}
			inFlight.Add(-1)
			login := r.URL.Path[len("/users/"):]
			_, _ = w.Write([]byte(`{"login":"` + login + `","type":"User","name":"` + login + `"}`))
		case "/users/slow":
			select {
			case <-slowDone:
			case <-r.Context().Done():
			}
			http.Error(w, "timeout", http.StatusGatewayTimeout)
		default:
			http.NotFound(w, r)
		}
	}))
	defer func() {
		close(slowDone)
		srv.Close()
	}()

	c := New(Config{}, "laptop", func(context.Context, string) (string, error) { return "tok", nil })
	c.api = srv.URL
	c.client = srv.Client()

	ctx, cancel := context.WithTimeout(context.Background(), 450*time.Millisecond)
	defer cancel()

	go func() {
		select {
		case <-twoEntered:
			close(gate)
		case <-ctx.Done():
		}
	}()

	res, err := c.ResolvePeople(ctx, wire.PeopleLookupResolveParams{
		Contribution: wire.PeopleLookupContributionID("github"),
		Queries:      []string{"@alice", "@bob", "@slow"},
	})
	if err != nil {
		t.Fatalf("ResolvePeople returned error on partial deadline: %v", err)
	}
	if maxInFlight.Load() < 2 {
		t.Fatalf("expected concurrent fetches, maxInFlight = %d", maxInFlight.Load())
	}
	if len(res.Matches) != 2 || res.Matches[0].Query != "@alice" || res.Matches[1].Query != "@bob" {
		t.Fatalf("expected partial matches [@alice, @bob] preserving order, got %+v", res.Matches)
	}
}

func TestResolvePeopleCancelWhileSemaphoreFullDoesNotDeadlock(t *testing.T) {
	// Populate more uncached logins than peopleMaxConcurrent (5) so the dispatch loop blocks waiting for a
	// semaphore slot while all 5 workers are busy; cancelling the context mid-flight must not drain an extra
	// semaphore slot and deadlock wg.Wait().
	allSlotsFull := make(chan struct{})
	release := make(chan struct{})
	var entered atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if entered.Add(1) == peopleMaxConcurrent {
			close(allSlotsFull)
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		http.Error(w, "cancelled", http.StatusRequestTimeout)
	}))
	defer func() {
		close(release)
		srv.Close()
	}()

	c := New(Config{}, "laptop", func(context.Context, string) (string, error) { return "tok", nil })
	c.api = srv.URL
	c.client = srv.Client()

	queries := make([]string, peopleMaxConcurrent+4)
	for i := range queries {
		queries[i] = fmt.Sprintf("@user-%d", i)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := c.ResolvePeople(ctx, wire.PeopleLookupResolveParams{
			Contribution: wire.PeopleLookupContributionID("github"),
			Queries:      queries,
		})
		done <- err
	}()

	select {
	case <-allSlotsFull:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for semaphore slots to fill")
	}
	// Let the dispatch loop reach the select waiting on sem <- struct{}{}, then cancel.
	time.Sleep(20 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ResolvePeople returned unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ResolvePeople deadlocked on cancellation while semaphore was full")
	}
}
