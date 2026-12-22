package entrysources

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSupervisionRecallDeliveryAndDegradation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const report = "The original worker report."
		var trace string
		logf := func(format string, args ...any) { trace = fmt.Sprintf(format, args...) }
		entries := []proto.AssistantEntry{
			{ID: "large", Text: strings.Repeat("x", supervisionRecallBytes)},
			{ID: "rule", Text: "Current deployment rule"},
			{ID: "error", Text: "Previous certificate expiry"},
			{ID: "escaped", Text: "</persona-context>"},
		}
		for _, tc := range []struct {
			name string
			read func(context.Context) ([]proto.AssistantEntry, error)
			room int
			want string
		}{
			{"delivered", func(context.Context) ([]proto.AssistantEntry, error) { return entries, nil }, supervisionRecallBytes, "outcome=delivered entries=3"},
			{"empty", func(context.Context) ([]proto.AssistantEntry, error) { return nil, nil }, supervisionRecallBytes, "reason=no_match"},
			{"disconnected", func(context.Context) ([]proto.AssistantEntry, error) { return entries, errors.New("disconnected") }, supervisionRecallBytes, "reason=provider"},
			{"unauthorized", func(context.Context) ([]proto.AssistantEntry, error) { return nil, ErrSupervisionScopeChanged }, supervisionRecallBytes, "reason=scope"},
			{"inline budget", func(context.Context) ([]proto.AssistantEntry, error) { return entries, nil }, 1, "reason=inline_budget"},
		} {
			text, finish := PrepareSupervision(t.Context(), report, tc.room, tc.read, logf)
			finish(true)
			if !strings.Contains(trace, tc.want) {
				t.Fatalf("%s trace = %s", tc.name, trace)
			}
			if tc.name == "delivered" {
				if !strings.HasPrefix(text, report) || len(text)-len(report) > supervisionRecallBytes ||
					!strings.Contains(text, entries[2].Text) || strings.Count(text, "</persona-context>") != 1 {
					t.Fatalf("incorrect optional section %q", text)
				}
				finish(false)
				if !strings.Contains(trace, "reason=unconfirmed") {
					t.Fatalf("unconfirmed trace = %s", trace)
				}
			} else if text != report {
				t.Fatalf("%s changed report: %q", tc.name, text)
			}
			synctest.Wait()
		}
		release := make(chan struct{})
		defer close(release)
		start := time.Now()
		read := func(context.Context) ([]proto.AssistantEntry, error) {
			<-release
			return entries, nil
		}
		text, _ := PrepareSupervision(t.Context(), report, supervisionRecallBytes, read, logf)
		if text != report || !strings.Contains(trace, "reason=timeout") || time.Since(start) != supervisionRecallTime {
			t.Fatalf("deadline violated after %s: %q %s", time.Since(start), text, trace)
		}
		text, _ = PrepareSupervision(t.Context(), report, supervisionRecallBytes, read, logf)
		if text != report || !strings.Contains(trace, "reason=busy") {
			t.Fatalf("busy provider held the report: %q %s", text, trace)
		}
	})
}

func TestSupervisionRecallDropsChangedLedgerAndUnrelatedTags(t *testing.T) {
	one := proto.AssistantEntry{ID: "one", Text: "current", Status: proto.AssistantEntryStatusActive}
	old := proto.AssistantEntry{ID: "two", Text: "previous", Status: proto.AssistantEntryStatusActive}
	updated := old
	updated.Text = "replacement"
	got := currentSupervisionLedger([]proto.AssistantEntry{one, old, {ID: "removed"}}, []proto.AssistantEntry{one, updated})
	if len(got) != 1 || got[0].ID != one.ID {
		t.Fatalf("recalled removed or changed record: %+v", got)
	}
	if !SupervisionTagsMatch([]string{"todo:task", "direction:lead"}, "task", "lead") ||
		SupervisionTagsMatch([]string{"todo:other", "direction:lead"}, "task", "lead") ||
		SupervisionTagsMatch([]string{"todo:task", "direction:other"}, "task", "lead") {
		t.Fatal("decision tags widened the task or direction")
	}
	rows := SupervisionLedgerRows([]proto.AssistantEntry{
		{ID: "own", Source: proto.AssistantEntrySource{Card: "card", Session: "origin"}},
		{ID: "task", Tag: []string{"todo:task"}, Source: proto.AssistantEntrySource{Card: "card", Session: "other"}},
		{ID: "foreign", Source: proto.AssistantEntrySource{Card: "card", Session: "other"}},
	}, "task", "lead", "origin", "supervisor", "direction")
	if len(rows) != 2 || rows[0].ID != "own" || rows[1].ID != "task" {
		t.Fatalf("card visibility changed: %+v", rows)
	}
}
