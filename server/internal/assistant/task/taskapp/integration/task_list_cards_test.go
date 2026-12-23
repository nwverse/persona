package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// cardsHub is a manager with waiting tasks waiting on the owner's decision and working others at work.
func cardsHub(t testing.TB, waiting, working int) func(method, target, body, role string) *httptest.ResponseRecorder {
	t.Helper()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	database, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	store := repositorystore.New(database)
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	type review struct {
		At      time.Time `json:"at"`
		Verdict string    `json:"verdict"`
		Note    string    `json:"note"`
	}
	for i := range waiting + working {
		id := fmt.Sprintf("todo_%03d", i)
		if err := store.CreateTodo(ctx, db.TodoRow{ID: id, Title: "Example task " + id, Notes: strings.Repeat("A line of notes. ", 60),
			ItemType: db.ItemTypeTask, Origin: "dir_example", CreatedAt: at, UpdatedAt: at.Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
		state, reviews := "", []review{}
		if i < waiting {
			state = "needs_user"
			for n := range 8 { // seven rounds the card leaves out, and the one that waits
				reviews = append(reviews, review{At: at.Add(time.Duration(n-8) * time.Minute), Verdict: "rework", Note: strings.Repeat("What to change next. ", 40)})
			}
			reviews[7].Verdict = state
		}
		raw, err := json.Marshal(reviews)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: id, Supervisor: "dir_example",
			DoneWhen: []string{"The example works"}, State: state, Reviews: raw, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	svc := assistant.New(assistant.Options{Hub: &inboxHub{}, Store: func() assistant.Store { return store }, Logf: t.Logf})
	return func(method, target, body, role string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set(w.RoleHeader, role)
		res := httptest.NewRecorder()
		svc.ServeHTTP(res, req)
		return res
	}
}

const cardsList = "/api/v1/tasks?filter=active&limit=200&include=owner_rows"

func readCards(t testing.TB, do func(method, target, body, role string) *httptest.ResponseRecorder, target string) (w.WaitingCardList, *httptest.ResponseRecorder) {
	t.Helper()
	res := do(http.MethodGet, target, "", "full")
	var list w.WaitingCardList
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || res.Code != http.StatusOK {
		t.Fatalf("%s: %d %s (%v)", target, res.Code, res.Body, err)
	}
	return list, res
}

func cardOf(t testing.TB, list w.WaitingCardList, id w.TaskID) w.WaitingCard {
	t.Helper()
	i := slices.IndexFunc(list.Cards, func(c w.WaitingCard) bool { return c.ID == id })
	if i < 0 {
		t.Fatalf("no card of %s in %d cards", id, len(list.Cards))
	}
	return list.Cards[i]
}

// The cards are there for a reader of the owner's that asks, for the page's waiting tasks alone, with the long parts cut.
func TestTaskListCardsAreForWaitingTasksAlone(t *testing.T) {
	do := cardsHub(t, 2, 3)
	list, res := readCards(t, do, cardsList+"&cards=waiting")
	if len(list.Tasks) != 5 || len(list.Cards) != 2 {
		t.Fatalf("%d tasks, %d cards: %s", len(list.Tasks), len(list.Cards), res.Body)
	}
	for _, task := range list.Tasks {
		if has := slices.ContainsFunc(list.Cards, func(c w.WaitingCard) bool { return c.ID == task.ID }); has != task.WaitsOnOwner() {
			t.Errorf("%s in %s: card %v", task.ID, task.Phase, has)
		}
	}
	var row struct {
		w.TaskSummary
		Origin       string
		Notes        *string
		NotesPreview string `json:"notes_preview"`
		Supervision  struct {
			Supervisor, State string
			Reviews           []struct {
				Verdict, Note string
			}
		}
		DecisionReview *struct {
			ReviewAt time.Time `json:"review_at"`
		} `json:"decision_review"`
	}
	card := cardOf(t, list, "todo_000")
	if err := json.Unmarshal(card.Task, &row); err != nil {
		t.Fatal(err)
	}
	if row.ID != "todo_000" || row.Phase != w.CoreTaskPhaseNeedsYou || row.Origin != "dir_example" || row.Supervision.State != "needs_user" ||
		len(row.Supervision.Reviews) != 1 || row.DecisionReview == nil || card.Version == "" || card.Manager != list.Tasks[0].Manager {
		t.Errorf("the card lacks what it shows: %s", card.Task)
	}
	if row.Notes != nil || row.NotesPreview == "" || len(row.Supervision.Reviews[0].Note) > 200 {
		t.Errorf("the card is not cut: %s", card.Task)
	}

	if _, plain := readCards(t, do, cardsList); strings.Contains(plain.Body.String(), `"cards"`) {
		t.Error("a reader that does not ask is given cards")
	}
	if w := do(http.MethodGet, cardsList+"&cards=waiting", "", "extension"); strings.Contains(w.Body.String(), `"cards"`) {
		t.Errorf("an extension is given cards: %s", w.Body)
	}
	// a page carries its own tasks' cards only
	first, _ := readCards(t, do, "/api/v1/tasks?filter=needs_you&limit=1&cards=waiting")
	second, _ := readCards(t, do, "/api/v1/tasks?filter=needs_you&limit=1&cards=waiting&cursor="+url.QueryEscape(first.NextCursor.String()))
	if len(first.Cards) != 1 || len(second.Cards) != 1 || first.Cards[0].ID != first.Tasks[0].ID || second.Cards[0].ID != second.Tasks[0].ID || first.Cards[0].ID == second.Cards[0].ID {
		t.Errorf("pages: %+v and %+v", first, second)
	}
}

// Another task's change leaves a card's version as it was, so nobody reads its detail again; its own change, Later
// pressed on another device included, moves its version and the list's revision.
func TestTaskCardVersionFollowsItsOwnTask(t *testing.T) {
	do := cardsHub(t, 2, 1)
	before, res := readCards(t, do, cardsList+"&cards=waiting")
	if res := do(http.MethodPatch, "/api/v1/tasks/todo_002", `{"title":"Another title"}`, "full"); res.Code != http.StatusOK {
		t.Fatalf("rename: %d %s", res.Code, res.Body)
	}
	other, moved := readCards(t, do, cardsList+"&cards=waiting")
	for _, id := range []w.TaskID{"todo_000", "todo_001"} {
		if a, b := cardOf(t, before, id), cardOf(t, other, id); a.Version != b.Version {
			t.Errorf("%s: another task's change moved its version", id)
		}
	}
	if moved.Header().Get(w.TaskRevisionHeader) == res.Header().Get(w.TaskRevisionHeader) {
		t.Error("the rename did not move the list's revision")
	}

	var round struct {
		DecisionReview struct {
			ReviewAt time.Time `json:"review_at"`
		} `json:"decision_review"`
	}
	if err := json.Unmarshal(cardOf(t, other, "todo_000").Task, &round); err != nil {
		t.Fatal(err)
	}
	if res := do(http.MethodPut, "/api/v1/tasks/todo_000/decision-later", fmt.Sprintf(`{"round_at":%q}`, round.DecisionReview.ReviewAt.Format(time.RFC3339Nano)), "full"); res.Code != http.StatusOK {
		t.Fatalf("later: %d %s", res.Code, res.Body)
	}
	after, later := readCards(t, do, cardsList+"&cards=waiting")
	if card := cardOf(t, after, "todo_000"); card.Version == cardOf(t, other, "todo_000").Version || !strings.Contains(string(card.Task), `"decision_later"`) {
		t.Errorf("Later is not on the card: %s", card.Task)
	}
	if cardOf(t, after, "todo_001").Version != cardOf(t, other, "todo_001").Version {
		t.Error("Later moved the other card's version")
	}
	if later.Header().Get(w.TaskRevisionHeader) == moved.Header().Get(w.TaskRevisionHeader) {
		t.Error("Later did not move the list's revision: the pages would keep the old list")
	}
}

// BenchmarkTaskListCards reads a list of 200 tasks, 60 of them waiting on the owner, as built anew each time.
func BenchmarkTaskListCards(b *testing.B) {
	do := cardsHub(b, 60, 140)
	for name, target := range map[string]string{"plain": cardsList, "cards": cardsList + "&cards=waiting"} {
		b.Run(name, func(b *testing.B) {
			var size int
			for i := range b.N {
				b.StopTimer()
				if res := do(http.MethodPatch, "/api/v1/tasks/todo_199", fmt.Sprintf(`{"title":"Title %d"}`, i), "full"); res.Code != http.StatusOK {
					b.Fatal(res.Code)
				}
				b.StartTimer()
				size = do(http.MethodGet, target, "", "full").Body.Len()
			}
			b.ReportMetric(float64(size), "bytes")
		})
	}
	b.Run("60 details", func(b *testing.B) {
		size := 0
		for range b.N {
			size = 0
			for i := range 60 {
				size += do(http.MethodGet, fmt.Sprintf("/api/v1/tasks/todo_%03d", i), "", "full").Body.Len()
			}
		}
		b.ReportMetric(float64(size), "bytes")
	})
}
