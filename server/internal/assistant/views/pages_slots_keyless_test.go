package views

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// keylessPageView is a dashboard the way assistants draw one: no component has a key. The header and the markdown are
// not display fields; the stat grid, the two charts, the table and the detail page's progress bar are.
const keylessPageView = `{"fallback":"Spending","sections":[
	{"items":[
		{"type":"header","title":"Spending","facts":[{"label":"Month","value":"May"}]},
		{"type":"stat_grid","stats":[{"label":"Spent","value":"$420"},{"label":"Left","value":"$580"}]},
		{"type":"chart","kind":"bar","unit":"USD","series":[{"name":"Food","points":[{"label":"W1","value":120},{"label":"W2","value":90}]}]},
		{"type":"chart","kind":"line","title":"Daily","series":[{"name":"Total","points":[{"label":"Mon","value":30},{"label":"Tue","value":12}]}]}]},
	{"items":[
		{"type":"markdown","text":"Updated **Monday**"},
		{"type":"table","columns":[{"title":"Item"},{"title":"Cost"}],"rows":[["Rent","$300"]]}]}],
	"pages":{"budget":{"fallback":"Budget","sections":[{"items":[
		{"type":"progress","label":"Budget used","ratio":0.42}]}]}}}`

// keylessKinds are keylessPageView's display fields by type, in page order.
var keylessKinds = []string{"stat_grid", "chart", "chart", "table", "progress"}

// viewKeys are view's component keys in page order ("" for a component without one) with their types.
func viewKeys(t *testing.T, raw json.RawMessage) (keys, kinds []string) {
	t.Helper()
	_, items := pageViewItems(raw)
	if items == nil {
		t.Fatalf("not a view: %s", raw)
	}
	for _, item := range items {
		keys, kinds = append(keys, item.key()), append(kinds, item.kind())
	}
	return keys, kinds
}

// generated are view's hub-made keys in page order, with their types.
func generated(t *testing.T, raw json.RawMessage) ([]string, []string) {
	t.Helper()
	keys, kinds := viewKeys(t, raw)
	var outKeys, outKinds []string
	for i, key := range keys {
		if strings.HasPrefix(key, pageFieldKeyPrefix) {
			outKeys, outKinds = append(outKeys, key), append(outKinds, kinds[i])
		}
	}
	return outKeys, outKinds
}

// TestPageKeysWritten: writing a page gives its display components without a key a hub-made key, and the assistant
// can neither invent one nor move one to a component of another type.
func TestPageKeysWritten(t *testing.T) {
	stored := keyNewPageView(json.RawMessage(keylessPageView), nil)
	keys, kinds := generated(t, stored)
	if !slices.Equal(kinds, keylessKinds) {
		t.Fatalf("keyed %v %v", keys, kinds)
	}
	all, allKinds := viewKeys(t, stored)
	for i, kind := range allKinds {
		if (kind == "header" || kind == "markdown") && all[i] != "" {
			t.Fatalf("a %s got key %q", kind, all[i])
		}
	}
	if again := keyNewPageView(stored, stored); string(again) != string(stored) {
		t.Fatal("writing a keyed page again changed its keys")
	}

	// A new page may not bring a hub-made key of its own.
	invented := strings.Replace(keylessPageView, `{"type":"table",`, `{"type":"table","key":"persona.field.mine",`, 1)
	if got, _ := viewKeys(t, keyNewPageView(json.RawMessage(invented), nil)); slices.Contains(got, "persona.field.mine") {
		t.Fatal("an invented hub-made key was kept")
	}
	// An update keeps a hub-made key on a component of the type it had, and drops it on another type or a second use.
	chart, table := keys[1], keys[3]
	moved := strings.Replace(string(stored), `"`+table+`"`, `"`+chart+`"`, 1)
	got, gotKinds := viewKeys(t, keyNewPageView(json.RawMessage(moved), stored))
	for i, key := range got {
		if key == chart && gotKinds[i] != "chart" {
			t.Fatalf("the chart's key moved to a %s", gotKinds[i])
		}
	}
	if strings.Count(strings.Join(got, ","), chart) != 1 {
		t.Fatalf("keys after the move: %v", got)
	}
	// An own key is the assistant's and stays as it is.
	own := strings.Replace(keylessPageView, `{"type":"table",`, `{"type":"table","key":"top",`, 1)
	if got, _ := viewKeys(t, keyNewPageView(json.RawMessage(own), nil)); !slices.Contains(got, "top") {
		t.Fatalf("own key lost: %v", got)
	}
}

// TestPageKeysFill: the first fill of a page kept without keys keys its display fields and rewrites the empty grant Keep
// wrote to name exactly those fields; NULL and listed grants, and a page whose fields had keys (a chart page kept before
// charts could refresh), are not widened; a second fill changes nothing.
func TestPageKeysFill(t *testing.T) {
	empty := json.RawMessage(`{"items":{},"reading":false}`)
	view, grant, err := FillPageKeys(json.RawMessage(keylessPageView), empty)
	if err != nil || view == nil || grant == nil {
		t.Fatalf("fill: %s %s %v", view, grant, err)
	}
	keys, _ := generated(t, view)
	var rewritten pageSlots
	if err := json.Unmarshal(grant, &rewritten); err != nil || rewritten.Reading || len(rewritten.Items) != len(keylessKinds) {
		t.Fatalf("rewritten grant %s", grant)
	}
	for _, key := range keys {
		if rewritten.Items[key] == "" {
			t.Fatalf("grant %s lacks %s", grant, key)
		}
	}
	page := &db.AssistantPageRow{View: view}
	if slots, err := EffectivePageSlots(page, grant); err != nil || !maps.Equal(slots.Items, rewritten.Items) {
		t.Fatalf("the rewritten grant: %+v, %v", slots, err)
	}
	if again, regrant, err := FillPageKeys(view, grant); again != nil || regrant != nil || err != nil {
		t.Fatalf("a second fill: %s %s %v", again, regrant, err)
	}

	for name, other := range map[string]json.RawMessage{"NULL": nil, "listed": json.RawMessage(`{"items":{"total":"metric"}}`), "reading": json.RawMessage(`{"reading":true}`)} {
		view, grant, err := FillPageKeys(json.RawMessage(keylessPageView), other)
		if err != nil || view == nil || grant != nil {
			t.Fatalf("%s grant: %s %s %v", name, view, grant, err)
		}
	}

	// A page whose chart and table had keys before charts could refresh keeps its empty grant: nothing is keyed.
	keyed := `{"fallback":"Spend","sections":[{"items":[
		{"type":"chart","key":"spend","kind":"bar","series":[{"name":"A","points":[{"label":"W1","value":1}]}]},
		{"type":"table","key":"top","columns":[{"title":"A"}],"rows":[["1"]]}]}]}`
	if view, grant, err := FillPageKeys(json.RawMessage(keyed), empty); view != nil || grant != nil || err != nil {
		t.Fatalf("keyed page: %s %s %v", view, grant, err)
	}
	if _, err := EffectivePageSlots(&db.AssistantPageRow{View: json.RawMessage(keyed)}, empty); err == nil {
		t.Fatal("an empty grant reaches the keyed chart page")
	}

	// A page with a keyed metric and keyless charts: the rewrite names only the charts it keyed.
	mixed := strings.Replace(keylessPageView, `{"type":"stat_grid",`, `{"type":"stat_grid","key":"stats",`, 1)
	_, grant, _ = FillPageKeys(json.RawMessage(mixed), empty)
	rewritten = pageSlots{}
	if err := json.Unmarshal(grant, &rewritten); err != nil || rewritten.Items["stats"] != "" || len(rewritten.Items) != len(keylessKinds)-1 {
		t.Fatalf("mixed page grant %s", grant)
	}

	// An empty grant on a page whose watch came after Keep names the keyed fields, not the readings.
	page = &db.AssistantPageRow{Watch: json.RawMessage(`{"display":"number","question":"Spent"}`)}
	page.View, grant, _ = FillPageKeys(json.RawMessage(keylessPageView), empty)
	slots, err := EffectivePageSlots(page, grant)
	if err != nil || slots.Reading || len(slots.Items) != len(keylessKinds) {
		t.Fatalf("watch page: %+v %v", slots, err)
	}
}

// TestPageFieldNames: the owner's menu names a field by its own words, else as the nth of its type, never by its key.
func TestPageFieldNames(t *testing.T) {
	view, _, _ := FillPageKeys(json.RawMessage(keylessPageView), nil)
	page := &db.AssistantPageRow{View: view}
	order, names := pageFieldNames(page)
	var titles []string
	for _, key := range order {
		titles = append(titles, names[key].title(i18n.En))
	}
	want := []string{"Allow only Spent (stats)", "Allow only chart 1", "Allow only Daily (chart)", "Allow only table 1", "Allow only Budget used (progress bar)"}
	if !slices.Equal(titles, want) {
		t.Fatalf("titles %q, want %q", titles, want)
	}
	for _, title := range titles {
		if strings.Contains(title, pageFieldKeyPrefix) {
			t.Fatalf("a title shows a key: %q", title)
		}
	}
	if got := names[order[1]].title(i18n.ZhHans); got != "仅允许刷新第 1 个图表" { // i18n-ignore
		t.Fatalf("zh-Hans %q", got)
	}
}

// keylessRoutinePage is keylessPageView kept before drafts were given keys, bound to routine "routine", with the empty
// grant Keep wrote then.
func keylessRoutinePage(t *testing.T, database *db.DB) *db.AssistantPageRow {
	t.Helper()
	ctx := context.Background()
	page := keptOverviewPage(t, database, "Spending", "main", keylessPageView)
	if _, _, err := database.BindAssistantPageRoutine(ctx, page.ID, "routine", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := database.GrantAssistantPageData(ctx, db.AssistantPageGrantRow{
		PageID: page.ID, GranteeKind: db.AssistantPageGrantRoutine, GranteeRef: "routine", GrantedBy: "owner",
		CreatedAt: time.Now(), Slots: json.RawMessage(`{"items":{},"reading":false}`),
	}); err != nil {
		t.Fatal(err)
	}
	stored, err := database.AssistantPage(ctx, page.ID)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

// pageGrant is the routine's grant on page id.
func pageGrant(t *testing.T, database *db.DB, id string) pageSlots {
	t.Helper()
	grants, err := database.AssistantPageGrants(context.Background(), id)
	if err != nil || len(grants) != 1 {
		t.Fatalf("grants %+v %v", grants, err)
	}
	var slots pageSlots
	if err := json.Unmarshal(grants[0].Slots, &slots); err != nil {
		t.Fatalf("grant %s: %v", grants[0].Slots, err)
	}
	return slots
}

// TestPageKeysLayoutChanges: once its fields have keys, a page's routine refreshes the components the owner allowed
// whatever the owning conversation does to the layout: keys carried through an update follow their components, and a
// component the update drops or rewrites without its key loses the grant instead of passing it to another.
func TestPageKeysLayoutChanges(t *testing.T) {
	owner, host, database := pagesTestService(t)
	ctx := t.Context()
	page := keylessRoutinePage(t, database)
	id := page.ID
	routine := New(slotHost{host, id})
	call := func(fields map[string]any) (string, error) {
		return routine.ToolPage(ctx, "server", "slot-run", PageJSON(fields))
	}
	update := func(view string) {
		t.Helper()
		caller := PageCaller{machine: "server", session: "main-1", main: true}
		if _, err := owner.pageUpdate(ctx, database, caller, pageToolInput{ID: id, View: json.RawMessage(view)}); err != nil {
			t.Fatal(err)
		}
	}
	stored := func() *db.AssistantPageRow {
		t.Helper()
		p, err := database.AssistantPage(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	// The routine's first get keys the page and names its fields in the grant, once.
	got, err := call(map[string]any{"action": "get", "id": id})
	if err != nil {
		t.Fatal(err)
	}
	filled := stored()
	keys, kinds := generated(t, filled.View)
	if !slices.Equal(kinds, keylessKinds) || filled.Version != page.Version {
		t.Fatalf("filled %v %v, version %d → %d", keys, kinds, page.Version, filled.Version)
	}
	for _, key := range keys {
		if !strings.Contains(got, `"`+key+`"`) {
			t.Fatalf("get lacks %s: %s", key, got)
		}
	}
	if grant := pageGrant(t, database, id); grant.Reading || len(grant.Items) != len(keys) {
		t.Fatalf("grant %+v", grant)
	}
	if _, err := call(map[string]any{"action": "get", "id": id}); err != nil || string(stored().View) != string(filled.View) {
		t.Fatalf("a second get changed the page: %v", err)
	}
	stats, chart, daily, table := keys[0], keys[1], keys[2], keys[3]

	// The routine patches the stat grid.
	if _, err := call(map[string]any{"action": "patch", "id": id, "items": json.RawMessage(
		`[{"type":"stat_grid","key":"` + stats + `","stats":[{"label":"Spent","value":"$610"},{"label":"Left","value":"$390"}]}]`)}); err != nil {
		t.Fatal(err)
	}

	// The owner's conversation inserts a component first and swaps the two charts, carrying their keys.
	view := string(stored().View)
	var root map[string]any
	if err := json.Unmarshal([]byte(view), &root); err != nil {
		t.Fatal(err)
	}
	first := root["sections"].([]any)[0].(map[string]any)
	items := first["items"].([]any)
	items[2], items[3] = items[3], items[2]
	first["items"] = append([]any{map[string]any{"type": "metric", "label": "New", "value": "1"}}, items...)
	update(string(PageJSON(root)))
	after := stored()
	if got, _ := viewKeys(t, after.View); !slices.Contains(got, stats) || !slices.Contains(got, chart) || !slices.Contains(got, daily) {
		t.Fatalf("carried keys lost: %v", got)
	}
	// The new metric has a key of its own, which the grant does not name.
	newKeys, _ := generated(t, after.View)
	if len(newKeys) != len(keys)+1 || pageGrant(t, database, id).Items[newKeys[0]] != "" {
		t.Fatalf("keys after the insert %v, grant %+v", newKeys, pageGrant(t, database, id))
	}
	// The routine's patch by the daily chart's key reaches the daily chart, wherever it is now.
	if _, err := call(map[string]any{"action": "patch", "id": id, "items": json.RawMessage(
		`[{"type":"chart","key":"` + daily + `","kind":"line","title":"Daily","series":[{"name":"Total","points":[{"label":"Mon","value":30},{"label":"Tue","value":12},{"label":"Wed","value":9}]}]}]`)}); err != nil {
		t.Fatal(err)
	}
	patched, err := wire.ParseStoredAgentPage(stored().View)
	if err != nil {
		t.Fatal(err)
	}
	if line := pageItem(patched, daily); line.Title != "Daily" || len(line.Series[0].Points) != 3 {
		t.Fatalf("the daily chart: %+v", line)
	}
	if bar := pageItem(patched, chart); bar.Kind != "bar" || len(bar.Series[0].Points) != 2 {
		t.Fatalf("the other chart changed: %+v", bar)
	}
	if metric := pageItem(patched, newKeys[0]); metric.Value != "1" {
		t.Fatalf("the new metric: %+v", metric)
	}
	if _, err := call(map[string]any{"action": "patch", "id": id, "items": json.RawMessage(
		`[{"type":"metric","key":"` + newKeys[0] + `","label":"New","value":"2"}]`)}); err == nil {
		t.Fatal("the routine patched a component the owner never allowed")
	}

	// The conversation deletes the table: its grant is gone with it, the others still refresh.
	if err := json.Unmarshal(stored().View, &root); err != nil {
		t.Fatal(err)
	}
	root["sections"] = root["sections"].([]any)[:1]
	update(string(PageJSON(root)))
	if _, err := call(map[string]any{"action": "patch", "id": id, "items": json.RawMessage(
		`[{"type":"table","key":"` + table + `","columns":[{"title":"Item"}],"rows":[["Rent"]]}]`)}); err == nil {
		t.Fatal("the deleted table's key reached something")
	}
	if _, err := call(map[string]any{"action": "get", "id": id}); err != nil {
		t.Fatalf("the remaining fields: %v", err)
	}

	// The conversation rewrites the page without its keys: every component is keyed anew and the grant names none of
	// them, so the routine is refused rather than writing a component the owner did not choose.
	update(keylessPageView)
	rekeyed, _ := generated(t, stored().View)
	for _, key := range rekeyed {
		if slices.Contains(keys, key) {
			t.Fatalf("key %s survived a rewrite without keys", key)
		}
	}
	if _, err := call(map[string]any{"action": "get", "id": id}); err == nil || !errors.Is(err, db.ErrPageSlotDenied) && !strings.Contains(err.Error(), "no_grant") {
		t.Fatalf("after a rewrite without keys: %v", err)
	}
}

// TestPageKeysMenu: on a page kept without keys, the owner's menu keys the page, names its fields by their words, and a
// single field chosen there is all the routine may then update.
func TestPageKeysMenu(t *testing.T) {
	_, host, database := pagesTestService(t)
	ctx := t.Context()
	page := keylessRoutinePage(t, database)
	id := page.ID
	service := New(slotHost{host, id})
	defer service.cancelPageRefresh(page.ID)

	v := mustPage(t, service, id, wire.UIRequest{}).View
	if b := pageItem(v, "persona.refresh"); b.Type != wire.ComponentButton {
		t.Fatalf("a keyless dashboard does not offer Refresh now: %+v", b)
	}
	menu := mustPage(t, service, id, wire.UIRequest{Action: "persona.slots"}).View
	var daily string
	var titles []string
	for _, button := range menu.Sections[0].Items {
		titles = append(titles, button.Title)
		if strings.Contains(button.Title, pageFieldKeyPrefix) {
			t.Fatalf("the menu shows a key: %q", button.Title)
		}
		if button.Title == "Allow only Daily (chart)" {
			daily = button.Action.ID
		}
	}
	if daily == "" || !slices.Contains(titles, "Allow only chart 1") {
		t.Fatalf("menu %q", titles)
	}
	mustPage(t, service, id, wire.UIRequest{Action: daily, State: menu.State})
	grant := pageGrant(t, database, id)
	if len(grant.Items) != 1 {
		t.Fatalf("grant %+v", grant)
	}
	var key string
	for k, kind := range grant.Items {
		key = k
		if kind != "chart" {
			t.Fatalf("grant %+v", grant)
		}
	}
	got, err := service.ToolPage(ctx, "server", "slot-run", PageJSON(map[string]any{"action": "get", "id": id}))
	if err != nil || !strings.Contains(got, key) || strings.Contains(got, "stat_grid") || strings.Contains(got, "Budget") {
		t.Fatalf("get after the menu: %s %v", got, err)
	}
}
