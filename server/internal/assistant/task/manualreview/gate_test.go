package manualreview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
)

// sameSeats are directions that never changed hands; failed, seats that cannot be read.
type sameSeats struct{ failed error }

func (s sameSeats) Identities(context.Context, []string) (supervisionstore.Identities, error) {
	return supervisionstore.Identities{}, s.failed
}

const link = "https://github.com/example/project/pull/42"

func testLookup(now time.Time) lookup {
	recent, old := now.Add(-72*time.Hour), now.Add(-72*time.Hour-time.Nanosecond)
	rows := map[string]book.Todo{"todo_ab": {ID: "todo_ab"}, "todo_cd": {ID: "todo_cd", DoneAt: &recent}, "todo_de": {ID: "todo_de", DoneAt: &old}, "todo_ff": {ID: "todo_ff"}}
	return lookup{
		Open: func() []book.Todo { return []book.Todo{rows["todo_ab"], rows["todo_ff"]} },
		Find: func(_ context.Context, id string) (book.Todo, bool, error) { v, ok := rows[id]; return v, ok, nil },
		Repositories: func(context.Context, []string) (map[string][]repository.TaskRepository, error) {
			return map[string][]repository.TaskRepository{"todo_ab": {{Links: []repository.TaskLink{{CanonicalURL: link}}}}}, nil
		},
		Visible: func([]string) (map[string]bool, error) { return map[string]bool{"todo_ab": true, "todo_cd": true}, nil },
	}
}

func TestReviewParentRules(t *testing.T) {
	now := time.Now()
	lookup := testLookup(now)
	distinct := []briefs.TaskDistinctFrom{{TodoID: "todo_ab", Reason: "Independent acceptance"}}
	for _, tc := range []struct {
		name        string
		in          input
		code, match string
	}{
		{"explicit", input{Kind: "review"}, RequiresParent, ""},
		{"distinct cannot waive", input{Kind: "review", Distinct: distinct}, RequiresParent, "todo_ab"},
		{"unrecognized scope", input{Kind: "review", Scope: "external"}, RequiresParent, ""},
		{"external", input{Kind: "review", Scope: External}, "", ""},
		{"external closed", input{Kind: "review", Scope: External, Prompt: "todo_cd"}, "", ""},
		{"external reference", input{Kind: "review", Scope: External, Prompt: "todo_ab"}, RequiresParent, "todo_ab"},
		{"external hidden", input{Kind: "review", Scope: External, Prompt: "todo_ff"}, RequiresParent, ""},
		{"external distinct", input{Kind: "review", Scope: External, Distinct: distinct}, RequiresParent, "todo_ab"},
		{"external link", input{Kind: "review", Scope: External, Goal: link}, RequiresParent, "todo_ab"},
		{"disguise", input{Readonly: true, Title: "Code Review", Context: "todo_ab"}, Disguised, "todo_ab"},
		{"disguise distinct", input{Readonly: true, Goal: "PR review", Distinct: distinct}, Disguised, "todo_ab"},
		{"disguise link", input{Readonly: true, Goal: "PR review", Prompt: link}, Disguised, "todo_ab"},
		{"closed boundary", input{Readonly: true, Goal: "PR review", Prompt: "todo_cd"}, Disguised, "todo_cd"},
		{"closed expired", input{Readonly: true, Goal: "PR review", Prompt: "todo_de"}, "", ""},
		{"ordinary write", input{Title: "Code review", Prompt: "todo_ab"}, "", ""},
		{"research", input{Kind: "research", Readonly: true, Title: "Code review techniques"}, "", ""},
		{"diagnose", input{Kind: "diagnose", Readonly: true, Goal: "Inspect logs", Prompt: "Code review todo_ab"}, "", ""},
		{"unknown id", input{Readonly: true, Title: "PR review todo_abcd"}, "", ""},
		{"missing reason", input{Readonly: true, Goal: "PR review", Distinct: []briefs.TaskDistinctFrom{{TodoID: "todo_ab", Reason: "separate work"}}}, "", ""},
		{"review on parent", input{Kind: "review", Parent: "todo_ab"}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err := check(t.Context(), Enforce, tc.in, lookup, now)
			if err != nil {
				t.Fatal(err)
			}
			if tc.code == "" {
				if d != nil {
					t.Fatal(d)
				}
				return
			}
			if d == nil || d.Code != tc.code || !json.Valid([]byte(d.Error())) || strings.Contains(d.Error(), "todo_ff") || tc.match != "" && !slices.Contains(d.Matches, tc.match) {
				t.Fatalf("unexpected decision: %v", d)
			}
			if tc.name == "explicit" && !slices.Equal(d.Candidates, []string{"todo_ab"}) {
				t.Fatal(d)
			}
		})
	}
	for _, word := range []string{"\u7ec8\u5ba1", "\u590d\u5ba1", "\u5f3a\u5ba1", "\u4e8c\u6863\u5ba1", "\u4ee3\u7801\u5ba1", "\u72ec\u7acb\u5ba1\u67e5", "R1 \u590d\u5ba1", "R9 \u590d\u5ba1", "final review", "re-review", "code review", "PR REVIEW"} {
		d, err := check(t.Context(), Enforce, input{Title: word, Readonly: true, Prompt: "todo_ab"}, lookup, now)
		if err != nil || d == nil || d.Code != Disguised {
			t.Errorf("missed %q", word)
		}
	}
}

func TestReviewGateLiveModes(t *testing.T) {
	ctx := t.Context()
	st := &platformtest.MemStore{}
	var logs []string
	g := Gate{store: st, lookup: testLookup(time.Now()), seats: sameSeats{}, logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }}
	tasks := []Task{{input: input{Kind: "review"}}}
	check := func(caller string, expected string) {
		t.Helper()
		logs = nil
		warnings, err := g.Enforce(ctx, caller, tasks, false)
		switch expected {
		case Off:
			if err != nil || len(warnings)+len(logs) != 0 {
				t.Fatalf("off: %v %v", err, warnings)
			}
		case Shadow:
			if err != nil || len(warnings) != 1 || len(logs) != 1 || !strings.Contains(logs[0], RequiresParent) {
				t.Fatalf("shadow: %v %v", err, warnings)
			}
		case Enforce:
			var d *decision
			if !errors.As(err, &d) || d.Code != RequiresParent {
				t.Fatalf("enforce: %v", err)
			}
		}
	}
	check("main", Off)
	for _, mode := range []string{Shadow, Enforce, Off} {
		raw, _ := json.Marshal(mode)
		if _, err := Save(ctx, st, raw); err != nil {
			t.Fatal(err)
		}
		check("main", mode)
	}
	if _, err := Save(ctx, st, []byte(`{"mode":"shadow","directions":{"team":"enforce"}}`)); err != nil {
		t.Fatal(err)
	}
	check("team", Enforce)
	check("main", Shadow)
	if _, err := Save(ctx, st, []byte(`"unknown"`)); err == nil {
		t.Fatal("invalid mode saved")
	}
	check("team", Enforce)
}

func TestReviewScopeCannotHideInternalReferences(t *testing.T) {
	now := time.Now()
	l := testLookup(now)
	for _, extra := range [][]string{{"todo_ab"}, {link}} {
		d, err := check(t.Context(), Enforce, input{Kind: "review", Scope: External, Extra: extra}, l, now)
		if err != nil || d == nil || !slices.Contains(d.Matches, "todo_ab") {
			t.Fatalf("extra references: %v %v", d, err)
		}
	}
	l.Repositories = func(context.Context, []string) (map[string][]repository.TaskRepository, error) {
		return nil, errors.New("offline")
	}
	if _, err := check(t.Context(), Enforce, input{Kind: "review", Scope: External, Goal: link}, l, now); err == nil {
		t.Fatal("unverified external review admitted")
	}
	l.Find = func(context.Context, string) (book.Todo, bool, error) {
		return book.Todo{}, false, errors.New("offline")
	}
	if _, err := check(t.Context(), Enforce, input{Kind: "review", Scope: External, Goal: "todo_ab"}, l, now); err == nil {
		t.Fatal("failed lookup treated as absence")
	}
}

func TestReviewSessionSelection(t *testing.T) {
	for _, raw := range []string{`{"tasks":[{"session_id":"author"}]}`, `{"tasks":["{\"resume_session_id\":\"author\"}"]}`} {
		if err := RejectSession([]byte(raw)); err == nil {
			t.Fatal("accepted session selection")
		}
	}
	if err := RejectSession([]byte(`{"tasks":[{"title":"Check"}]}`)); err != nil {
		t.Fatal(err)
	}
}

func TestParentDirectionEnablesSlotFromMain(t *testing.T) {
	ctx := t.Context()
	st := &platformtest.MemStore{}
	if _, err := Save(ctx, st, []byte(`{"mode":"off","directions":{"team":"shadow"}}`)); err != nil {
		t.Fatal(err)
	}
	parent := book.Todo{ID: "todo_ab", DirectionID: "team", Supervision: &book.Supervision{Supervisor: "team"}, Agents: []book.TodoAgent{{SessionID: "author"}}}
	l := testLookup(time.Now())
	l.Find = func(context.Context, string) (book.Todo, bool, error) { return parent, true, nil }
	g := Gate{store: st, lookup: l, seats: sameSeats{}, parent: func(context.Context, string, string) (book.Todo, error) { return parent, nil }}
	var called bool
	task := NewTask("review", "", "todo_ab", "").WithLaunch(false, false, false, func(a book.TodoAgent) { called = a.SessionID == "author" })
	if _, err := g.Enforce(ctx, "main", []Task{task}, false); err != nil || !called {
		t.Fatalf("parent direction ignored: %v", err)
	}
	if _, err := Save(ctx, st, []byte(`"off"`)); err != nil {
		t.Fatal(err)
	}
	called = false
	if _, err := g.Enforce(ctx, "main", []Task{task}, false); err != nil || called {
		t.Fatalf("rollback ignored: %v", err)
	}
	task.attached = true
	if _, err := g.Enforce(ctx, "main", []Task{task}, true); err != nil || !called {
		t.Fatalf("waiting review was converted to a takeover: %v", err)
	}
}

func TestReviewDirectionKeysNormalized(t *testing.T) {
	c, err := Parse([]byte(`{"mode":"off","directions":{" team ":"enforce"}}`))
	if err != nil || (policy{config: c}).For("team") != Enforce || c.Directions["team"] != Enforce {
		t.Fatalf("trimmed key: %v %v", c, err)
	}
	for _, raw := range []string{`{"mode":"off","directions":{" ":"enforce"}}`, `{"mode":"off","directions":{"team":"off"," team ":"shadow"}}`} {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Fatal("invalid direction keys accepted")
		}
	}
}
