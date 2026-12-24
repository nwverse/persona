package uiplacementshttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/usage"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestUsageOwnerTurnBoundary(t *testing.T) {
	for _, tc := range []struct {
		text            string
		shared, private bool
	}{
		{"Show my control usage", true, false},
		{"Which buttons do I use most?", true, false},
		{"请帮我看看控件使用次数", true, false},       // i18n-ignore: owner input
		{"ボタンの使用回数を表示してください", true, false}, // i18n-ignore: owner input
		{"Use my control usage to suggest a layout", true, false},
		{"根据我的控件使用频次帮我调整布局", true, false},           // i18n-ignore: owner input
		{"ボタンの使用回数をもとにレイアウトを提案してください", true, false}, // i18n-ignore: owner input
		{"Show my saved prompt usage", false, true},
		{"查看已保存提示词使用次数", false, true},           // i18n-ignore: owner input
		{"保存済みプロンプトの使用回数を教えてください", false, true}, // i18n-ignore: owner input
		{"Change my layout", false, false},
		{"Do not show my control usage", false, false},
		{"Translate: show my control usage", false, false},
		{"Show my control usage every morning", false, false},
		{"不要查看控件使用次数", false, false}, // i18n-ignore: owner input
		{"", false, false},
	} {
		if requestedUsage([]string{tc.text}, w.UIPlacementOwnerKindHubPublic) != tc.shared ||
			requestedUsage([]string{tc.text}, w.UIPlacementOwnerKindAssistantPrivate) != tc.private {
			t.Errorf("unexpected permission for %q", tc.text)
		}
	}
	if requestedUsage([]string{"Show my control usage", "Cancel"}, w.UIPlacementOwnerKindHubPublic) {
		t.Fatal("ambiguous turn")
	}
}

func TestUsageDenialPrecedesStorage(t *testing.T) {
	s := Setting{store: func() Store { t.Fatal("unexpected storage access"); return nil }}
	for _, value := range []string{
		`{"owner":"hub_public","scope":"web:regular"}`,
		`{"owner":"assistant_private","scope":"web:regular"}`,
		`{"owner":"hub_public","scope":"global"}`,
		`{"owner":"hub_public","scope":"web:regular","manager_id":"other"}`,
		`{"owner":"hub_public","scope":"web:regular","window":"365d"}`,
		`{"owner":"hub_public","scope":"web:regular","user_requested":true}`,
	} {
		got, err := s.GetUsage(t.Context(), json.RawMessage(value), func() ([]string, bool) { return []string{"Show my control usage"}, false })
		if got != "" || (!errors.Is(err, errUsageRequest) && !errors.Is(err, errUsageQuery)) {
			t.Fatal(value, got, err)
		}
	}
}

func TestUsageByteBudgetAndCursor(t *testing.T) {
	page := usage.Report{Owner: w.UIPlacementOwnerKindHubPublic, Scope: "web:compact", ObservedOnly: true, Enabled: true}
	for i := range usage.PageSize {
		page.Rows = append(page.Rows, usage.Total{Position: usage.Position{Region: "core/message.footer", ID: w.UIPlacementID(fmt.Sprintf("%s%03d", strings.Repeat("x", 180), i))}, Direct: 1, Overflow: 3})
	}
	raw, err := encodeUsage(page)
	var got usage.Report
	if err != nil || len(raw) > maxUsageBytes || json.Unmarshal([]byte(raw), &got) != nil || len(got.Rows) == 0 || len(got.Rows) >= usage.PageSize || got.Next == nil {
		t.Fatal(len(raw), err)
	}
	if *got.Next != got.Rows[len(got.Rows)-1].Position || !got.ObservedOnly {
		t.Fatal("cursor skipped observations")
	}
}

func TestUsageReadIsolationAndCalendarWindow(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	database, err := db.Open(t.Context(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	ctx := t.Context()
	owner := w.UIPlacementOwnerRef{Kind: w.UIPlacementOwnerKindHubPublic, HubScope: "usage-" + string(newRevision()), ManagerID: "carrier"}
	now := time.Now().UTC()
	q := usage.Query{Scope: "web:regular", Owner: owner.Kind, Window: "7d"}
	allowed := map[w.UIPlacementTarget]bool{{Scope: q.Scope, RegionID: "core/message.footer", ID: "core/message.copy"}: true}
	b := w.UIPlacementUsageBucket{Scope: q.Scope, RegionID: "core/message.footer", ID: "core/message.copy", Direct: 2, Overflow: 1}
	record := func(o w.UIPlacementOwnerRef, bucket w.UIPlacementUsageBucket, days int) {
		t.Helper()
		bucket.Day = now.AddDate(0, 0, -days).Format(time.DateOnly)
		if err := usage.Record(ctx, database, w.UIPlacementUsageBatch{Owner: o, Generation: 1, Buckets: []w.UIPlacementUsageBucket{bucket}}); err != nil {
			t.Fatal(err)
		}
	}
	record(owner, b, 0)
	record(owner, b, 6)
	record(owner, b, 7)
	other := owner
	other.ManagerID = "other"
	record(other, b, 0)
	other = owner
	other.Kind = w.UIPlacementOwnerKindAssistantPrivate
	record(other, b, 0)
	unknown := b
	unknown.ID = "removed"
	record(owner, unknown, 0)
	check := func(direct int64) {
		t.Helper()
		page, err := usage.Read(ctx, database, owner, q, allowed, now)
		if err != nil || len(page.Rows) != 1 || page.Rows[0].Direct != direct || page.Rows[0].Overflow != direct/2 {
			t.Fatal(page, err)
		}
	}
	check(4)
	setting := NewSetting(owner.ManagerID.String(), func(context.Context) w.Hello { return w.Hello{UIPlacementsOwner: owner} }, func() Store { return database }, nil)
	input := json.RawMessage(`{"owner":"hub_public","scope":"web:regular","window":"7d"}`)
	get := func() usage.Report {
		t.Helper()
		raw, err := setting.GetUsage(ctx, input, func() ([]string, bool) { return []string{"Show my control usage"}, true })
		var report usage.Report
		if err != nil || json.Unmarshal([]byte(raw), &report) != nil {
			t.Fatal(raw, err)
		}
		return report
	}
	if page := get(); len(page.Rows) != 1 || page.Rows[0].Direct != 4 || page.Rows[0].Overflow != 2 || !page.ObservedOnly {
		t.Fatal(page)
	}
	q.Window = "30d"
	check(6)
	if _, err := usage.Change(ctx, database, w.UIPlacementUsagePolicy{Owner: owner, Generation: 1, Enabled: false}, false); err != nil {
		t.Fatal(err)
	}
	if page := get(); page.Enabled || len(page.Rows) != 0 {
		t.Fatal(page)
	}
}
