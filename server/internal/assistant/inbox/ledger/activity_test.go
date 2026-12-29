package ledger

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

func TestInboxActivityRestartAndMirror(t *testing.T) {
	for _, mode := range []string{"muted", "extension-unavailable", "mirror", "managed"} {
		t.Run(mode, func(t *testing.T) {
			b, _, st := loaded(t)
			ctx := t.Context()
			at := time.Now().UTC()
			activity := func(id string) *item {
				return &item{ID: id, Source: "github", Kind: "ci_failed", Last: id, StartedAt: at, UpdatedAt: at, Tier: "action", Connector: &assistantwire.InboxConnector{Thread: "ci:example/app@feature", Tags: []connector.Tag{{Key: connector.TagRepo, Value: "example/app", Name: "example/app"}}}}
			}
			if mode == "mirror" {
				if _, err := b.RecordActivity(ctx, activity("notification"), false); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "muted" || mode == "extension-unavailable" {
				rule := InboxMute{Source: "github", Tag: "repo", Value: "example/app", Name: "app"}
				if mode == "extension-unavailable" {
					rule.CreatedByExtension = "example"
				}
				if _, _, err := b.AddMute(ctx, rule); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				muted, err := b.RecordActivity(ctx, activity("observed"), true)
				if err != nil || muted != (mode == "muted") {
					t.Fatalf("mute=%t err=%v", muted, err)
				}
				b, _ = newBook(t, st)
				if err := b.Ready(ctx); err != nil {
					t.Fatal(err)
				}
				if len(b.items) != 1 {
					t.Fatalf("stored rows=%d", len(b.items))
				}
				for _, it := range b.items {
					if it.Open() || it.Last != "observed" {
						t.Fatalf("open=%t last=%s", it.Open(), it.Last)
					}
				}
			}
		})
	}
}

func TestInboxActivitySettlesOnlyOlderFailures(t *testing.T) {
	b, _, _ := loaded(t)
	ctx := t.Context()
	at := time.Now().UTC()
	const url = "https://github.com/example/app/pull/1"
	it := &item{ID: "pending", Kind: "ci_failed", Last: "pr-ci:one", UpdatedAt: at, StartedAt: at, Connector: &assistantwire.InboxConnector{URL: url}}
	if _, err := b.RecordActivity(ctx, it, false); err != nil {
		t.Fatal(err)
	}
	for _, when := range []time.Time{at.Add(-time.Second), at.Add(time.Second)} {
		if err := b.SettleActivity(ctx, it.Kind, url, "pr-ci:", when); err != nil || it.Open() != when.Before(at) {
			t.Fatalf("open=%t err=%v", it.Open(), err)
		}
	}
}
