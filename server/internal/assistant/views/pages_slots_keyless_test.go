package views

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
)

// keylessPageView is a dashboard the way assistants draw one: no component has a key. The header and the markdown are
// not slot shapes; the stat grid, the chart, the table and the detail page's progress bar are.
const keylessPageView = `{"fallback":"Spending","sections":[
	{"items":[
		{"type":"header","title":"Spending","facts":[{"label":"Month","value":"May"}]},
		{"type":"stat_grid","stats":[{"label":"Spent","value":"$420"},{"label":"Left","value":"$580"}]},
		{"type":"chart","kind":"bar","unit":"USD","series":[{"name":"Food","points":[{"label":"W1","value":120},{"label":"W2","value":90}]}]}]},
	{"items":[
		{"type":"markdown","text":"Updated **Monday**"},
		{"type":"table","columns":[{"title":"Item"},{"title":"Cost"}],"rows":[["Rent","$300"]]}]}],
	"pages":{"budget":{"fallback":"Budget","sections":[{"items":[
		{"type":"progress","label":"Budget used","ratio":0.42}]}]}}}`

// keylessSlots are keylessPageView's display fields under their implicit keys.
var keylessSlots = map[string]string{"auto.1.2": "stat_grid", "auto.1.3": "chart", "auto.2.2": "table", "auto.budget.1.1": "progress"}

// TestPageSlotKeyless: a component drawn without a key is a slot under the key of its place, and the empty grant Keep
// records on a page that declared nothing then lets the routine update every display field, while a grant that lists
// fields, a NULL grant and a page without display fields stay as they were.
func TestPageSlotKeyless(t *testing.T) {
	page := &db.AssistantPageRow{View: json.RawMessage(keylessPageView)}
	declared := declaredPageSlots(page)
	if declared.Reading || !maps.Equal(declared.Items, keylessSlots) {
		t.Fatalf("declared %+v, want %v", declared, keylessSlots)
	}
	if !pageHasRoutineData(page) {
		t.Fatal("a keyless dashboard has nothing to refresh")
	}
	for _, empty := range []string{`{"items":{},"reading":false}`, `{"reading":false}`, `{}`} {
		slots, err := EffectivePageSlots(page, json.RawMessage(empty))
		if err != nil || slots.Reading || !maps.Equal(slots.Items, keylessSlots) {
			t.Fatalf("empty grant %s: %+v, %v", empty, slots, err)
		}
	}
	listed, err := EffectivePageSlots(page, json.RawMessage(`{"reading":false,"items":{"auto.1.3":"chart"}}`))
	if err != nil || !maps.Equal(listed.Items, map[string]string{"auto.1.3": "chart"}) {
		t.Fatalf("listed grant: %+v, %v", listed, err)
	}
	if _, err := EffectivePageSlots(page, json.RawMessage(`{"items":{"auto.1.3":"table"}}`)); err == nil {
		t.Fatal("a grant for another type reaches the chart")
	}
	if _, err := EffectivePageSlots(page, nil); err == nil {
		t.Fatal("a NULL grant on a page without a watch reaches the display fields")
	}
	bare := &db.AssistantPageRow{View: json.RawMessage(`{"fallback":"Notes","sections":[{"items":[{"type":"markdown","text":"Hi"}]}]}`)}
	if _, err := EffectivePageSlots(bare, json.RawMessage(`{"items":{},"reading":false}`)); err == nil {
		t.Fatal("an empty grant on a page with nothing to update is allowed")
	}

	// An own key that is another component's implicit key makes both ambiguous: neither is a slot.
	clash := &db.AssistantPageRow{View: json.RawMessage(`{"fallback":"Clash","sections":[{"items":[
		{"type":"text","key":"auto.1.2","text":"Own"},
		{"type":"text","text":"Implicit"},
		{"type":"text","text":"Third"}]}]}`)}
	if got := declaredPageSlots(clash).Items; !maps.Equal(got, map[string]string{"auto.1.3": "text"}) {
		t.Fatalf("clashing keys: %v", got)
	}

	// get shows each component with its implicit key, and sending it back as it is patches it in place.
	shown := pageDisplayItems(page.View)
	if shown["auto.1.3"]["key"] != "auto.1.3" {
		t.Fatalf("get shows %v", shown["auto.1.3"])
	}
	echo, err := json.Marshal(shown["auto.1.3"])
	if err != nil {
		t.Fatal(err)
	}
	if err := slotPatch(listed, string(echo)); err != nil {
		t.Fatalf("the chart as get shows it: %v", err)
	}
	refreshed := `{"type":"chart","key":"auto.1.3","kind":"bar","unit":"USD","series":[{"name":"Food","points":[{"label":"W1","value":120},{"label":"W2","value":90},{"label":"W3","value":75}]}]}`
	if err := slotPatch(listed, refreshed); err != nil {
		t.Fatalf("refreshed chart: %v", err)
	}
	progress := `{"type":"progress","key":"auto.budget.1.1","label":"Budget used","ratio":0.6}`
	patched, n, err := patchPageViewItems(page.View, []json.RawMessage{json.RawMessage(refreshed), json.RawMessage(progress)})
	if err != nil || n != 2 {
		t.Fatalf("patch by implicit keys: %d, %v", n, err)
	}
	view, err := wire.ParseStoredAgentPage(patched)
	if err != nil {
		t.Fatal(err)
	}
	chart := view.Sections[0].Items[2]
	if chart.Key != "auto.1.3" || len(chart.Series[0].Points) != 3 {
		t.Fatalf("chart not refreshed in place: %+v", chart)
	}
	if bar := view.Pages["budget"].Sections[0].Items[0]; bar.Key != "auto.budget.1.1" || bar.Ratio == nil || *bar.Ratio != 0.6 {
		t.Fatalf("progress not refreshed in place: %+v", bar)
	}
	if header := view.Sections[0].Items[0]; header.Key != "" || header.Type != "header" {
		t.Fatalf("an untouched component changed: %+v", header)
	}
	// The stored key is the implicit one, so the next run finds the same fields.
	if again := declaredPageSlots(&db.AssistantPageRow{View: patched}); !maps.Equal(again.Items, keylessSlots) {
		t.Fatalf("slots after the patch: %v", again.Items)
	}
	if _, _, err := patchPageViewItems(page.View, []json.RawMessage{json.RawMessage(`{"type":"table","key":"auto.1.3","columns":[{"title":"A"}],"rows":[["1"]]}`)}); err == nil {
		t.Fatal("a table replaced the chart")
	}
}

// TestPageSlotKeylessRefresh: a page kept before its components had keys, holding the empty grant Keep recorded then,
// is refreshed by its bound routine without the owner granting again; revoking the grant still stops it.
func TestPageSlotKeylessRefresh(t *testing.T) {
	_, host, database := pagesTestService(t)
	ctx := t.Context()
	page := keptOverviewPage(t, database, "Spending", "main", keylessPageView)
	id := page.ID
	if _, _, err := database.BindAssistantPageRoutine(ctx, id, "routine", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := database.GrantAssistantPageData(ctx, db.AssistantPageGrantRow{
		PageID: id, GranteeKind: db.AssistantPageGrantRoutine, GranteeRef: "routine", GrantedBy: "owner",
		CreatedAt: time.Now(), Slots: json.RawMessage(`{"items":{},"reading":false}`),
	}); err != nil {
		t.Fatal(err)
	}
	service := New(slotHost{host, id})
	call := func(fields map[string]any) (string, error) {
		return service.ToolPage(ctx, "server", "slot-run", PageJSON(fields))
	}
	got, err := call(map[string]any{"action": "get", "id": id})
	if err != nil {
		t.Fatal(err)
	}
	for key := range keylessSlots {
		if !strings.Contains(got, `"`+key+`"`) {
			t.Fatalf("get lacks %s: %s", key, got)
		}
	}
	if strings.Contains(got, "markdown") || strings.Contains(got, `"header"`) {
		t.Fatalf("get shows a component that is not a display field: %s", got)
	}
	refreshed := `[{"type":"stat_grid","key":"auto.1.2","stats":[{"label":"Spent","value":"$610"},{"label":"Left","value":"$390"}]},
		{"type":"table","key":"auto.2.2","columns":[{"title":"Item"},{"title":"Cost"}],"rows":[["Rent","$300"],["Food","$310"]]}]`
	if _, err := call(map[string]any{"action": "patch", "id": id, "items": json.RawMessage(refreshed)}); err != nil {
		t.Fatal(err)
	}
	stored, err := database.AssistantPage(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	view, err := wire.ParseStoredAgentPage(stored.View)
	if err != nil {
		t.Fatal(err)
	}
	if stats := view.Sections[0].Items[1]; stats.Key != "auto.1.2" || stats.Stats[0].Value != "$610" {
		t.Fatalf("stat grid not refreshed: %+v", stats)
	}
	if table := view.Sections[1].Items[1]; table.Key != "auto.2.2" || len(table.Rows) != 2 {
		t.Fatalf("table not refreshed: %+v", table)
	}
	if _, err := call(map[string]any{"action": "patch", "id": id, "items": json.RawMessage(`[{"type":"text","key":"auto.2.1","text":"Hi"}]`)}); err == nil {
		t.Fatal("the routine replaced the markdown")
	}
	if _, err := database.RevokeAssistantPageData(ctx, id, db.AssistantPageGrantRoutine, "routine"); err != nil {
		t.Fatal(err)
	}
	if _, err := call(map[string]any{"action": "get", "id": id}); err == nil {
		t.Fatal("a revoked routine still reads the page")
	}
}
