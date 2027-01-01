// Loaded into the real projection tests with go test -overlay. Only requests, never Rust results,
// enter this process. The eleven fixture lists go through the manager's full filing pass.
package projection

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/prefscope"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/routeowner"
	"github.com/nwverse/persona/server/internal/hub/routeowner/lists"
	"github.com/nwverse/persona/server/internal/proto"
)

// Stub only the roster and transport. Reader.TodoPlaces performs the actual hub join.
type replayManagers struct {
	lists.Host
	answers map[string]assistantwire.TodoPlaces
}

func (replayManagers) DefaultOwner(context.Context) string                         { return "primary" }
func (replayManagers) Connected() []string                                         { return []string{"other", "primary"} }
func (replayManagers) ReadBody(http.ResponseWriter, *http.Request) ([]byte, error) { return nil, nil }
func (m replayManagers) Forward(w http.ResponseWriter, _ *http.Request, id string) {
	_ = json.NewEncoder(w).Encode(m.answers[id])
}

func joined(t *testing.T, a, b assistantwire.TodoPlaces) assistantwire.TodoPlaces {
	m := replayManagers{answers: map[string]assistantwire.TodoPlaces{"primary": a, "other": b}}
	selector := routeowner.NewSelector(func(*http.Request) string { return "" }, m.DefaultOwner, nil, nil, nil, nil)
	reader := new(lists.State).Reader(m, selector, nil, nil)
	w := httptest.NewRecorder()
	reader.TodoPlaces(w, httptest.NewRequest(http.MethodGet, "/api/v1/todos/places", nil))
	var answer assistantwire.TodoPlaces
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &answer) != nil {
		t.Fatalf("manager join failed: %d %s", w.Code, w.Body.String())
	}
	return answer
}

type filedList struct {
	Rows []struct {
		ID                   string                        `json:"id"`
		PartOf               string                        `json:"part_of"`
		Section              assistantwire.TodoListSection `json:"section"`
		Reason               assistantwire.TodoReason      `json:"reason"`
		Project              string                        `json:"project"`
		Closed               bool                          `json:"closed"`
		Quiet                bool                          `json:"quiet"`
		ForBriefing          *bool                         `json:"for_briefing"`
		AskPresent           bool                          `json:"ask_present"`
		SupervisionNeedsUser bool                          `json:"supervision_needs_user"`
		DeliveryOwner        bool                          `json:"delivery_owner"`
		IndependentAsk       bool                          `json:"independent_ask"`
	} `json:"rows"`
	Projects map[string]string `json:"projects"`
}

func (l filedList) project(t *testing.T, fileDecisions bool) assistantwire.TodoPlaces {
	t.Helper()
	facts := make([]Facts, len(l.Rows))
	views := make([]assistantwire.TodoSummary, len(l.Rows))
	now := time.Unix(1800000000, 0).UTC()
	for i, r := range l.Rows {
		f := Facts{ID: r.ID, PartOf: r.PartOf, Project: r.Project, Quiet: r.Quiet}
		v := assistantwire.TodoSummary{Section: r.Section, Reason: r.Reason}
		if r.Closed {
			v.Phase = assistantwire.TodoPhaseDone
		}
		if r.AskPresent {
			f.Ask = &Ask{AskedAt: now, Verdict: "Decision", Outcome: "decide", ForBriefing: r.ForBriefing != nil && *r.ForBriefing}
		}
		if r.SupervisionNeedsUser {
			f.Supervision = &Supervision{State: "needs_user"}
		}
		if r.DeliveryOwner {
			f.Delivery = &Delivery{Owner: true}
		}
		if r.IndependentAsk {
			v.Asks = []assistantwire.OwnerAsk{{Kind: assistantwire.OwnerAskKindQuestion, Home: assistantwire.OwnerAskHomeRun}}
		}
		// After an explicit release Apple may still carry a stale Can wait reason. The
		// manager refiles first. Check that release even when only supervision (or no
		// ask at all) remains; do not substitute a guessed replacement reason.
		if r.ForBriefing != nil && !*r.ForBriefing && r.Reason == assistantwire.TodoReasonCanWait && r.Section == assistantwire.TodoListSectionNeedsYou {
			v.Reason = View(f, now).Reason
			if v.Reason == assistantwire.TodoReasonCanWait {
				t.Fatalf("explicit release still held: ask=%v supervision=%v", r.AskPresent, r.SupervisionNeedsUser)
			}
		}
		facts[i], views[i] = f, v
	}
	if fileDecisions {
		// Use real placement and step metadata, not synthetic view flags. The parent
		// retains its own held reason even when a current sibling decision alerts it.
		views = Views(facts, now)
		for i, view := range views {
			if view.Section != l.Rows[i].Section || view.Reason != l.Rows[i].Reason {
				t.Fatalf("decision %s filed as %s/%s", facts[i].ID, view.Section, view.Reason)
			}
		}
	}
	return Places(facts, views, l.Projects)
}

type replayPreference struct {
	Operation   string                              `json:"operation"`
	Enabled     bool                                `json:"enabled"`
	Preference  assistantwire.PrefScopePreference   `json:"preference"`
	Preferences []assistantwire.PrefScopePreference `json:"preferences"`
}

// A validation error is a refusal, not a successful zero resolution or empty report.
func (p replayPreference) project() any {
	switch p.Operation {
	case "resolve_all":
		items, err := prefscope.ResolveAll(p.Enabled, p.Preferences)
		if err == nil {
			return assistantwire.PrefScopeResolveResponse{Items: items}
		}
	case "drift":
		items, err := prefscope.Drift(p.Enabled, p.Preferences)
		if err == nil {
			return assistantwire.PrefScopeDriftResponse{Items: items}
		}
	case "", "resolve":
		one, err := prefscope.Resolve(p.Enabled, p.Preference)
		if err == nil {
			return one
		}
	default:
		panic("unexpected test operation")
	}
	return nil
}

func TestNativeCountsScopeTypes(t *testing.T) {
	dir := os.Getenv("PERSONA_COUNTS_SCOPE_TYPES_DIR")
	if !filepath.IsAbs(dir) {
		t.Fatal("expected an absolute batch directory")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "inputs.json"))
	if err != nil {
		t.Fatal(err)
	}
	var input struct {
		Lists       []filedList
		Held        []filedList
		Preferences []replayPreference
		Probes      [][]byte
		Extensions  []string
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		t.Fatal(err)
	}
	var singles, merged []assistantwire.TodoPlaces
	for _, c := range readCases[countsInput](t, "todo-counts/todo_counts.json") {
		list := listFacts(t, c.Input)
		views := Views(list, c.Input.Now)
		out := Places(list, views, c.Input.Projects)
		sameJSON(t, "TodoCounts", Counts(list, views), c.Expected.Counts)
		sameJSON(t, "TodoPlaces", out, c.Expected.Places)
		singles = append(singles, out)
	}
	for _, a := range singles {
		for _, b := range singles {
			merged = append(merged, joined(t, a, b))
		}
	}
	for _, l := range input.Lists {
		singles = append(singles, l.project(t, false))
	}
	var held []assistantwire.TodoPlaces
	for _, l := range input.Held {
		held = append(held, l.project(t, true))
	}
	var preferences []any
	for _, p := range input.Preferences {
		preferences = append(preferences, p.project())
	}
	var probes []string
	for _, head := range input.Probes {
		probes = append(probes, proto.ScriptOrStream(head))
	}
	var extensions []bool
	for _, ext := range input.Extensions {
		extensions = append(extensions, proto.ScriptOrStreamExt(ext))
	}
	out, err := json.Marshal(map[string]any{"lists": singles, "held": held, "merged": merged, "preferences": preferences, "probes": probes, "extensions": extensions})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.json"), out, 0600); err != nil {
		t.Fatal(err)
	}
}
