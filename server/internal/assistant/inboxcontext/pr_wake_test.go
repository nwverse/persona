package inboxcontext

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
)

func TestPRWakeNeedsNewerEvidence(t *testing.T) {
	at := time.Now()
	for _, tc := range []struct {
		name, kind, state, head string
		clean                   bool
		age                     time.Duration
		want                    bool
	}{
		{"changed head", "review_conflict", "open", "b", false, time.Second, true},
		{"merged", DeploymentSkipKind, "merged", "", false, time.Second, true},
		{"closed", "review_conflict", "closed", "a", false, time.Second, true},
		{"resolved", "review_conflict", "open", "a", true, time.Second, true},
		{"mergeability pending", "review_conflict", "open", "a", false, time.Second, false},
		{"local conflict", DeploymentSkipKind, "open", "a", true, time.Second, false},
		{"missing facts", "review_conflict", "", "", false, time.Second, false},
		{"old observation", "review_conflict", "open", "b", false, -time.Second, false},
		{"ordinary comment", "comment", "open", "b", false, time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := StalePRWake(t.Context(), nil, tc.kind, "url", "a", at, tc.state, tc.head, tc.clean, at.Add(tc.age)); got != tc.want {
				t.Fatalf("stale = %t, want %t", got, tc.want)
			}
		})
	}
}

type conflictReceipts map[string]time.Time

func (r conflictReceipts) Setting(_ context.Context, k string, dst any) (bool, error) {
	at, ok := r[k]
	*dst.(*time.Time) = at
	return ok, nil
}
func (r conflictReceipts) PutSetting(_ context.Context, k string, v any) error {
	r[k] = v.(time.Time)
	return nil
}

func TestConflictEpisodeReceipt(t *testing.T) {
	const url = "https://github.com/example/repo/pull/17"
	ctx, at, st := t.Context(), time.Now().UTC(), conflictReceipts{}
	var rows []connector.InboxThing
	publish := func(i int, want bool) {
		t.Helper()
		thing := connector.InboxThing{Kind: "review_conflict", Thread: "original", HeadOID: "head", Last: "head", At: at.Add(time.Duration(i) * time.Second)}
		added, err := PublishSynthetic(ctx, st, url+"\nhead", thing, func(row connector.InboxThing) error {
			rows = append(rows, row)
			return nil
		})
		if err != nil || added != want {
			t.Fatalf("observation %d, added %v, err %v", i, added, err)
		}
	}
	resolve := func(i int) {
		t.Helper()
		if err := ResolveConflict(ctx, st, url, "head", at.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	publish(0, true)
	publish(1, false)
	resolve(2)
	publish(1, false)
	resolve(3)
	publish(4, true)
	resolve(2)
	publish(5, false)
	if rows[0].Last != "head" || rows[1].Last == rows[0].Last || rows[1].Thread == rows[0].Thread || rows[1].HeadOID != "head" {
		t.Fatalf("episode identities: %v", rows)
	}
	for i, row := range rows {
		if StalePRWake(ctx, st, row.Kind, url, "head", row.At, "open", "head", false, at.Add(6*time.Second)) != (i == 0) {
			t.Fatalf("wrong freshness for row %d", i)
		}
	}
}
