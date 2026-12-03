package devices

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func modelWindow(used float64, resets time.Time, model string) proto.UsageWindow {
	w := uw("7d", 10080, used, resets)
	w.Model = model
	return w
}

func TestCleanHiddenModels(t *testing.T) {
	got, ok := cleanHiddenModels([]string{
		" Agy : Claude and GPT models ", "antigravity:claude and gpt models", "antigravity:Gemini Models", "codex:gpt-5:high",
	})
	want := []string{"antigravity:Claude and GPT models", "antigravity:Gemini Models", "codex:gpt-5:high"}
	if !ok || !slices.Equal(got, want) {
		t.Fatalf("got %q %v, want %q", got, ok, want)
	}
	if got, ok := cleanHiddenModels(nil); !ok || len(got) != 0 {
		t.Fatalf("empty: %q %v", got, ok)
	}
	many := make([]string, hiddenModelsMost+1)
	for i := range many {
		many[i] = "antigravity:m" + strings.Repeat("x", i)
	}
	for _, bad := range [][]string{
		{"antigravity"}, {":Gemini Models"}, {"a b:Gemini Models"}, {"antigravity:"}, {"antigravity:   "},
		{"antigravity:" + strings.Repeat("m", hiddenModelNameMost+1)}, {"antigravity:Gemini\nModels"}, many,
	} {
		if _, ok := cleanHiddenModels(bad); ok {
			t.Fatalf("accepted %q", bad)
		}
	}
	if _, ok := cleanHiddenModels([]string{"antigravity:" + strings.Repeat("模", hiddenModelNameMost)}); !ok {
		t.Fatal("the length limit counts characters, not bytes")
	}
}

// What the manager loads from manager.json keeps the entries that parse, at most hiddenModelsMost of them.
func TestCanonicalHiddenUsageModels(t *testing.T) {
	got := canonicalHiddenUsageModels([]string{"bad", "agy:Gemini Models", "antigravity:GEMINI MODELS", " codex : o3 "})
	if want := []string{"antigravity:Gemini Models", "codex:o3"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	var many []string
	for i := range hiddenModelsMost + 4 {
		many = append(many, "antigravity:m"+strings.Repeat("x", i))
	}
	capped := canonicalHiddenUsageModels(many)
	if len(capped) != hiddenModelsMost {
		t.Fatalf("kept %d", len(capped))
	}
	if again := canonicalHiddenUsageModels(capped); !slices.Equal(again, capped) {
		t.Fatal("canonicalizing twice must not change the list")
	}
}

func TestHideUsageModels(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	week := now.Add(3 * 24 * time.Hour)
	in := []proto.UsageAccount{
		{Provider: "antigravity", Name: "Antigravity", Windows: []proto.UsageWindow{modelWindow(100, week, "Claude and GPT models"), modelWindow(30, week, "Gemini Models")}},
		{Provider: "agy", Name: "Antigravity 2", Windows: []proto.UsageWindow{modelWindow(10, week, " claude AND gpt MODELS ")}},
		// An external source sends each group as its own account, its plan window without a Model.
		{Provider: "antigravity", Name: "Antigravity · Claude/GPT", Sources: []string{"Relay"}, Windows: []proto.UsageWindow{uw("7d", 10080, 50, week)}},
		{Provider: "antigravity", Name: "Antigravity · Gemini", Sources: []string{"Relay"}, Windows: []proto.UsageWindow{uw("7d", 10080, 40, week)}},
		// Another provider's window of the same name is not this provider's group.
		{Provider: "codex", Name: "Codex", Windows: []proto.UsageWindow{uw("5h", 300, 5, week), modelWindow(5, week, "Claude and GPT models")}},
		// A row with no window (a gateway that can't be read) is not one whose windows were all hidden.
		{Provider: "antigravity", Name: "Antigravity 3", Problem: "unreachable"},
	}
	if got := hideUsageModels(in, nil); len(got) != len(in) {
		t.Fatalf("nothing hidden: %+v", got)
	}
	got := hideUsageModels(in, []string{"agy:Claude and GPT models"})
	var names []string
	for _, a := range got {
		names = append(names, a.Name)
	}
	if want := []string{"Antigravity", "Antigravity · Gemini", "Codex", "Antigravity 3"}; !slices.Equal(names, want) {
		t.Fatalf("rows %q, want %q", names, want)
	}
	if w := got[0].Windows; len(w) != 1 || w[0].Model != "Gemini Models" {
		t.Fatalf("the Gemini group must stay: %+v", w)
	}
	if len(got[2].Windows) != 2 {
		t.Fatalf("codex windows: %+v", got[2].Windows)
	}
	if len(in) != 6 || len(in[0].Windows) != 2 || in[0].Windows[0].Model != "Claude and GPT models" {
		t.Fatalf("the input was changed: %+v", in)
	}
	got = hideUsageModels(in, []string{"antigravity:gemini models", "codex:Claude and GPT models"})
	if len(got) != 5 || len(got[0].Windows) != 1 || got[0].Windows[0].Model != "Claude and GPT models" || len(got[3].Windows) != 1 {
		t.Fatalf("hide Gemini and a codex model: %+v", got)
	}
}

// The filter runs after the Antigravity rows of a computer and a gateway are paired: the gateway's Gemini row still takes
// the computers' newer reading, and hiding the other group leaves only that row.
func TestUsageWindowsAnswerHidesModelsAfterReconcile(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	week := now.Add(3 * 24 * time.Hour)
	nodeA := proto.UsageAccount{Provider: "agy", Name: "Antigravity", Local: true, Origin: "node-a/0", Machines: []string{"node-a"}, SampledAt: now.Add(-2 * time.Minute),
		Windows: []proto.UsageWindow{modelWindow(100, week, "Claude and GPT models"), modelWindow(30, week, "Gemini Models")}}
	nodeB := proto.UsageAccount{Provider: "agy", Name: "Antigravity", Local: true, Origin: "node-b/0", Machines: []string{"node-b"}, SampledAt: now,
		Windows: []proto.UsageWindow{modelWindow(100, week, "Claude and GPT models"), modelWindow(35, week, "Gemini Models")}}
	extGemini := proto.UsageAccount{Provider: "antigravity", Name: "Antigravity · Gemini", Pass: true, Origin: "ext#0", Sources: []string{"External"}, SampledAt: now.Add(-time.Minute),
		Windows: []proto.UsageWindow{uw("7d", 10080, 32, week)}}
	merged := mergeUsageAccounts([]proto.UsageAccount{nodeA, nodeB, extGemini}, now)
	answer := func(hidden ...string) []proto.UsageAccount {
		return usageWindowsAnswer(merged, nil, hidden, now)["accounts"].([]proto.UsageAccount)
	}
	if got := answer(); len(got) != 2 {
		t.Fatalf("nothing hidden: %+v", got)
	}

	got := answer("antigravity:Claude and GPT models")
	if len(got) != 1 || !got[0].Pass || len(got[0].Windows) != 1 || got[0].Windows[0].UsedPercent != 35 ||
		!slices.Equal(got[0].Machines, []string{"node-a", "node-b"}) {
		t.Fatalf("want only the gateway's Gemini row with the computers' reading: %+v", got)
	}

	got = answer("agy:Gemini Models")
	if len(got) != 1 || got[0].Pass || len(got[0].Windows) != 1 || got[0].Windows[0].Model != "Claude and GPT models" {
		t.Fatalf("want only the computers' Claude and GPT row: %+v", got)
	}
	if got := answer("antigravity:Gemini Models", "antigravity:Claude and GPT models"); got == nil || len(got) != 0 {
		t.Fatalf("every window hidden: want an empty list, not null: %+v", got)
	}
	if len(merged) != 2 {
		t.Fatalf("the merged list was changed: %+v", merged)
	}
}

// The setting is display only and lives in manager.json beside hidden_providers: the usage routes leave the group out,
// the poll (the scheduler's capacity view) keeps it, the admin page reads and writes it, and other edits keep it.
func TestAdminUsageHiddenModels(t *testing.T) {
	d, c := usageTestDevices(t, `{"usage":{"hidden_providers":["codex"],"hidden_models":["agy:Claude and GPT models","not an entry"],"poll_minutes":7}}`)
	now := time.Now()
	week := now.Add(3 * 24 * time.Hour)
	fixture := []proto.UsageAccount{
		{ID: "codex-1", Provider: "codex", Name: "Codex Pro", SampledAt: now, Windows: []proto.UsageWindow{uw("7d", 10080, 10, week)}},
		{ID: "claude-1", Provider: "claude", Name: "Claude", SampledAt: now, Windows: []proto.UsageWindow{uw("5h", 300, 20, week)}},
		{ID: "agy-1", Provider: "antigravity", Name: "Antigravity", Local: true, SampledAt: now,
			Windows: []proto.UsageWindow{modelWindow(90, week, "Claude and GPT models"), modelWindow(30, week, "Gemini Models")}},
		{ID: "agy-2", Provider: "antigravity", Name: "Antigravity 2", Local: true, SampledAt: now,
			Windows: []proto.UsageWindow{modelWindow(50, week, "Claude and GPT models")}},
	}
	seed := func() {
		d.usageWin.mu.Lock()
		defer d.usageWin.mu.Unlock()
		d.usageWin.merged, d.usageWin.at = fixture, now
	}
	shown := func() map[string]int {
		t.Helper()
		seed() // an edit drops the merged list; with no machines here a fresh poll would be empty
		code, body, _ := c.do("GET", "/api/v1/usage/windows", "")
		if code != http.StatusOK {
			t.Fatalf("usage/windows: %d", code)
		}
		out := map[string]int{}
		for _, a := range body["accounts"].([]any) {
			a := a.(map[string]any)
			out[a["id"].(string)] = len(a["windows"].([]any))
		}
		return out
	}

	code, view, _ := c.do("GET", "/api/v1/admin/usage-sources", "")
	if code != http.StatusOK || !sameStrings(view["hidden_models"], "antigravity:Claude and GPT models") || !sameStrings(view["hidden_providers"], "codex") {
		t.Fatalf("admin view: %d %v", code, view)
	}
	if got := shown(); len(got) != 2 || got["claude-1"] != 1 || got["agy-1"] != 1 {
		t.Fatalf("codex hidden, the Claude and GPT group hidden, agy-2 gone with its only window: %v", got)
	}
	seed()
	kept := d.usageWin.poll(t.Context(), nil, now)
	if i := slices.IndexFunc(kept, func(a proto.UsageAccount) bool { return a.ID == "agy-1" }); len(kept) != 4 || i < 0 || len(kept[i].Windows) != 2 {
		t.Fatalf("the poll must keep every window for the capacity view: %+v", kept)
	}

	if code, body, _ := c.do("PUT", "/api/v1/admin/usage-sources", `{"hidden_models":["antigravity"]}`); code != http.StatusBadRequest || body["code"] != "invalid_models" {
		t.Fatalf("a bad entry: %d %v", code, body)
	}
	if code, _, _ := c.do("PUT", "/api/v1/admin/usage-sources", `{"poll_minutes":10,"hidden_providers":[]}`); code != http.StatusOK {
		t.Fatal(code)
	}
	u := managerJSON(t, d)["usage"].(map[string]any)
	if !sameStrings(u["hidden_models"], "agy:Claude and GPT models", "not an entry") || u["hidden_providers"] != nil {
		t.Fatalf("an edit of other settings must keep hidden_models as written: %v", u)
	}
	if got := shown(); len(got) != 3 || got["codex-1"] != 1 || got["agy-1"] != 1 {
		t.Fatalf("providers shown again, the group still hidden: %v", got)
	}

	code, view, _ = c.do("PUT", "/api/v1/admin/usage-sources", `{"hidden_models":[" AGY : gemini models ","antigravity:Gemini Models"]}`)
	if code != http.StatusOK || !sameStrings(view["hidden_models"], "antigravity:gemini models") {
		t.Fatalf("put: %d %v", code, view)
	}
	if u := managerJSON(t, d)["usage"].(map[string]any); !sameStrings(u["hidden_models"], "antigravity:gemini models") {
		t.Fatalf("manager.json: %v", u)
	}
	if got := shown(); len(got) != 4 || got["agy-1"] != 1 || got["agy-2"] != 1 {
		t.Fatalf("the Gemini group hidden: %v", got)
	}

	c.do("PUT", "/api/v1/admin/usage-sources", `{"hidden_models":[]}`)
	if u := managerJSON(t, d)["usage"].(map[string]any); u["hidden_models"] != nil {
		t.Fatalf("cleared setting left in manager.json: %v", u)
	}
	if got := shown(); len(got) != 4 || got["agy-1"] != 2 {
		t.Fatalf("cleared: %v", got)
	}
}

// The manager takes the setting up when it starts, from manager.json as it is.
func TestNewLoadsHiddenModels(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	if err := os.WriteFile(file, []byte(`{"usage":{"hidden_models":["agy:Gemini Models",""]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d := New(Options{Hub: &fakeHost{}, Store: newMemStore(), ConfigFile: file})
	if got := d.usageGW.config().HiddenModels; !slices.Equal(got, []string{"antigravity:Gemini Models"}) {
		t.Fatalf("loaded %q", got)
	}
}

func sameStrings(v any, want ...string) bool {
	list, _ := v.([]any)
	if len(list) != len(want) {
		return false
	}
	for i, s := range list {
		if s != want[i] {
			return false
		}
	}
	return true
}
