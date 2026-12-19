package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestKBRPCBodylessItemsVisibilityObservedSinceAndSeen(t *testing.T) {
	hub := newFakeHub()
	hub.grants = map[string]DocGrant{
		"plain":  docGrant{},
		"health": docGrant{categories: []string{"health"}},
		"owner":  docGrant{owner: true},
	}
	s := kbServiceOn(t, hub, newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	at := func(hours int) time.Time { return base.Add(time.Duration(hours) * time.Hour) }
	for _, it := range []*kb.Item{
		{Kind: kb.KindDoc, ID: "public", Source: "example", URL: "https://example.com/public", At: at(2), Seen: at(1)},
		{Kind: kb.KindDoc, ID: "health", Source: "example", URL: "https://example.com/health", At: at(5), Seen: base,
			Tagging: kb.Tagging{SensitiveCategories: []string{"health"}}},
		{Kind: kb.KindDoc, ID: "untyped", Source: "example", URL: "https://example.com/untyped", At: at(4), Seen: base, Sensitive: true},
		{Kind: kb.KindDoc, ID: "multi", Source: "example", URL: "https://example.com/multi", At: at(3), Seen: base,
			Tagging: kb.Tagging{SensitiveCategories: []string{"health", "finance"}}},
		{Kind: kb.KindDoc, ID: "seen-later", Source: "example", URL: "https://example.com/seen", At: base, Seen: at(3)},
		{Kind: kb.KindDoc, ID: "at-later", Source: "example", URL: "https://example.com/at", At: at(3).Add(30 * time.Minute), Seen: base},
	} {
		if err := e.Store.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(ctx context.Context, p assistantwire.KBBodylessItemsParams) (assistantwire.KBBodylessItemsResult, error) {
		t.Helper()
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		out, handled, err := s.Request(ctx, assistantwire.MethodKBBodylessItems, raw)
		if !handled {
			t.Fatal("kb.bodyless_items was not handled")
		}
		if err != nil {
			return assistantwire.KBBodylessItemsResult{}, err
		}
		res, ok := out.(assistantwire.KBBodylessItemsResult)
		if !ok {
			t.Fatalf("unexpected result type %T", out)
		}
		return res, nil
	}
	ctx := func(ext string) context.Context {
		return assistantwire.WithEntriesReader(context.Background(), ext)
	}
	ids := func(res assistantwire.KBBodylessItemsResult) map[string]bool {
		got := map[string]bool{}
		for _, item := range res.Items {
			got[item.ID.String()] = true
		}
		return got
	}
	res, err := ask(ctx("plain"), assistantwire.KBBodylessItemsParams{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	got := ids(res)
	if len(got) != 3 || !got["public"] || !got["seen-later"] || !got["at-later"] || got["health"] || got["untyped"] || got["multi"] {
		t.Fatalf("plain extension saw %v, want only public items", got)
	}
	res, err = ask(ctx("health"), assistantwire.KBBodylessItemsParams{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	got = ids(res)
	if !got["health"] || got["untyped"] || got["multi"] {
		t.Fatalf("health grant saw %v; want health but not untyped or multi-category items", got)
	}
	res, err = ask(ctx("owner"), assistantwire.KBBodylessItemsParams{Limit: 10})
	if err != nil || len(res.Items) != 6 {
		t.Fatalf("owner result = %d items, err = %v; want all 6", len(res.Items), err)
	}

	// Visibility is applied before the cap: the newest row is hidden, so the first visible row fills limit=1.
	res, err = ask(ctx("plain"), assistantwire.KBBodylessItemsParams{Limit: 1})
	if err != nil || len(res.Items) != 1 || res.Items[0].ID.String() != "at-later" {
		t.Fatalf("limit after filtering = %+v, err = %v; want at-later", res.Items, err)
	}

	boundary := at(3).Format(time.RFC3339)
	res, err = ask(ctx("plain"), assistantwire.KBBodylessItemsParams{Limit: 10, ObservedSince: boundary})
	if err != nil {
		t.Fatal(err)
	}
	got = ids(res)
	if len(got) != 2 || !got["seen-later"] || !got["at-later"] {
		t.Fatalf("observed_since boundary saw %v; want seen-later at equality and at-later", got)
	}
	after := at(3).Add(time.Second).Format(time.RFC3339)
	res, err = ask(ctx("plain"), assistantwire.KBBodylessItemsParams{Limit: 10, ObservedSince: after})
	if err != nil {
		t.Fatal(err)
	}
	got = ids(res)
	if len(got) != 1 || !got["at-later"] {
		t.Fatalf("observed_since after seen-later saw %v; want at-later only", got)
	}
	res, err = ask(ctx("plain"), assistantwire.KBBodylessItemsParams{Limit: 10, ObservedSince: ""})
	if err != nil || len(res.Items) != 3 {
		t.Fatalf("empty observed_since = %d items, err = %v; want unfiltered behavior", len(res.Items), err)
	}

	_, err = ask(ctx("plain"), assistantwire.KBBodylessItemsParams{ObservedSince: "not-a-time"})
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != bus.CodeInvalidParams {
		t.Fatalf("invalid observed_since error = %v, want invalid_params", err)
	}

	res, err = ask(ctx("plain"), assistantwire.KBBodylessItemsParams{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range res.Items {
		if item.ID.String() == "seen-later" {
			if item.Seen != at(3).Format(time.RFC3339) || item.At != base.Format(time.RFC3339) {
				t.Fatalf("seen-later times = at %q seen %q; want original at and seen", item.At, item.Seen)
			}
			return
		}
	}
	t.Fatal("seen-later row missing from response")
}

func TestKBRPCListBodylessOnly(t *testing.T) {
	hub := newFakeHub()
	hub.grants = map[string]DocGrant{"plain": docGrant{}}
	s := kbServiceOn(t, hub, newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)
	base := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	for _, it := range []*kb.Item{
		{Kind: kb.KindDoc, ID: "public-doc", Source: "example", URL: "https://example.com/doc", At: base.Add(2 * time.Hour), Seen: base.Add(time.Hour)},
		{Kind: kb.KindMeeting, ID: "seen-meeting", Source: "example", URL: "https://example.com/minutes", At: base, Seen: base.Add(4 * time.Hour)},
		{Kind: kb.KindDoc, ID: "hidden", Source: "example", URL: "https://example.com/hidden", At: base.Add(5 * time.Hour),
			Tagging: kb.Tagging{SensitiveCategories: []string{"health"}}},
		{Kind: kb.KindDoc, ID: "filled", Source: "example", URL: "https://example.com/filled", Content: "body", At: base.Add(6 * time.Hour)},
	} {
		if err := e.Store.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(p assistantwire.KBListParams) (assistantwire.KBListResult, error) {
		t.Helper()
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		ctx := assistantwire.WithEntriesReader(context.Background(), "plain")
		out, handled, err := s.Request(ctx, assistantwire.MethodKBList, raw)
		if !handled {
			t.Fatal("kb.list was not handled")
		}
		if err != nil {
			return assistantwire.KBListResult{}, err
		}
		return out.(assistantwire.KBListResult), nil
	}
	res, err := ask(assistantwire.KBListParams{BodylessOnly: true, Limit: 2000})
	if err != nil {
		t.Fatal(err)
	}
	if !res.BodylessOnly || res.Total != 2 || len(res.Items) != 2 {
		t.Fatalf("bodyless list = marker %v total %d items %d; want true, 2, 2", res.BodylessOnly, res.Total, len(res.Items))
	}
	for _, en := range res.Items {
		switch en.ID {
		case "seen-meeting":
			if en.Extra != "https://example.com/minutes" || !en.Seen.Equal(base.Add(4*time.Hour)) {
				t.Fatalf("seen meeting entry = %+v, want URL and seen metadata", en)
			}
		case "public-doc":
		default:
			t.Fatalf("unexpected bodyless entry %q", en.ID)
		}
	}
	res, err = ask(assistantwire.KBListParams{BodylessOnly: true, Limit: 2000,
		ObservedSince: base.Add(4 * time.Hour).Format(time.RFC3339)})
	if err != nil || res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != "seen-meeting" {
		t.Fatalf("observed_since boundary = %+v, err %v; want only seen-meeting", res, err)
	}
	_, err = ask(assistantwire.KBListParams{BodylessOnly: true, ObservedSince: "bad-time"})
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != bus.CodeInvalidParams {
		t.Fatalf("bad observed_since error = %v, want invalid_params", err)
	}
	if _, err = ask(assistantwire.KBListParams{Kind: kb.KindDoc, Limit: 2001}); err == nil {
		t.Fatal("ordinary kb.list accepted a bodyless-scale limit")
	}
	if _, err = ask(assistantwire.KBListParams{BodylessOnly: true, Kind: kb.KindProject}); err == nil {
		t.Fatal("bodyless list accepted a non-item kind")
	}
}
