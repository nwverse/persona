package readmodel

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/revision"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/timeline/timelinewire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

var readNow = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

// The settings are hashed into every client's kept revision: another spelling would answer each of them in full once
// more after an upgrade.
func TestPrefsKeepTheirFingerprint(t *testing.T) {
	p := Prefs{V2: true, FoldChildren: true, PendingReview: 48, CanWait: 24, Timezone: "UTC", AutoSeen: "all_autonomous", QuietHours: "22:00-08:00", DigestMinutes: 30, RestartResume: true, RuleSuggestions: true}
	raw, err := json.Marshal(p)
	const want = `{"V2":true,"FoldChildren":true,"PendingReview":48,"CanWait":24,"Timezone":"UTC","AutoSeen":"all_autonomous","QuietHours":"22:00-08:00","DigestMinutes":30,"RestartResume":true,"PrioritizeOwnerRequests":false,"RuleSuggestions":true}`
	if err != nil || string(raw) != want {
		t.Fatalf("prefs = %s (%v)\nwant    %s", raw, err, want)
	}
	if got := p.Metadata(); len(got.SettingsRevision) != 32 || got.SettingsRevision == (Prefs{}).Metadata().SettingsRevision {
		t.Fatalf("settings revision %q", got.SettingsRevision)
	}
}

func TestAClosedTodoHasNoLiveGate(t *testing.T) {
	var bound repository.TaskRepository
	bound.RepoID = "example/app"
	repos := RepoGateInputs(todobook.Todo{ID: "t"}, []repository.TaskRepository{bound})
	if len(repos) != 1 || repos[0].RepoKey != "example/app" || !repos[0].IsTarget || len(repos[0].PRs) != 0 {
		t.Fatalf("repositories = %+v", repos)
	}
	if done := readNow; RepoGateInputs(todobook.Todo{ID: "t", DoneAt: &done}, []repository.TaskRepository{bound}) != nil {
		t.Fatal("a closed to-do keeps a live gate")
	}
}

func TestTimelineFeed(t *testing.T) {
	if all, ext := TimelineKinds(false), TimelineKinds(true); !slices.Contains(all, timelinewire.FeedAnswered) || slices.Contains(ext, timelinewire.FeedAnswered) || len(ext) != len(all)-1 {
		t.Fatalf("kinds %v, to an extension %v", all, ext)
	}
	feed := TimelineFeed([]assistantwire.FeedItem{{ID: "n", Kind: assistantwire.FeedNotice}, {ID: "r", Kind: timelinewire.FeedReceipt, Body: json.RawMessage(`{"state":"done"}`)}})
	if len(feed) != 1 || feed[0].ID != "r" || !NamesItsMachines(feed) {
		t.Fatalf("feed %+v", feed)
	}
	feed[0].Body = json.RawMessage(`{"state":"done","machine_id":"m","session_id":"s"}`)
	if NamesItsMachines(feed) {
		t.Fatal("a receipt that names its run asks for no computer's name")
	}
	d := Timeline(timelinewire.Input{}, []db.TodoDecisionRow{{ID: "d", Question: "Which?", Choice: "A", CreatedAt: readNow}})
	if len(d.Rounds) != 1 || len(d.Rounds[0].Entries) != 1 || d.Rounds[0].Entries[0].Question != "Which?" || d.Rounds[0].Entries[0].Text != "A" {
		t.Fatalf("the stored decision is not in the rounds: %+v", d.Rounds)
	}
	full := make([]timelinewire.FeedItem, TimelineFeedCap)
	for i := range full {
		full[i] = timelinewire.FeedItem{ID: fmt.Sprint(i), At: readNow.Add(-time.Duration(i) * time.Minute), Kind: timelinewire.FeedReceipt, Body: json.RawMessage(`{"state":"done"}`)}
	}
	old := []db.TodoDecisionRow{{ID: "old", Question: "Long ago?", CreatedAt: readNow.Add(-1000 * time.Hour)}}
	holds := func(feed []timelinewire.FeedItem) bool {
		return slices.ContainsFunc(Timeline(timelinewire.Input{Feed: feed}, old).Rounds, func(round assistantwire.TodoRound) bool {
			return slices.ContainsFunc(round.Entries, func(e assistantwire.TodoTimelineEntry) bool { return e.Question == "Long ago?" })
		})
	}
	if holds(full) || !holds(full[:TimelineFeedCap-1]) {
		t.Fatal("only a feed at its cap leaves out what came before its newest items")
	}
}

// quietTimers run no timer: a test commits what was told by hand.
type quietTimers struct{}

func (quietTimers) ViewActive() bool                                 { return false }
func (quietTimers) ViewRunning() bool                                { return false }
func (quietTimers) ViewLoaded() bool                                 { return true }
func (quietTimers) ViewSettle()                                      {}
func (quietTimers) ViewWake(uint64)                                  {}
func (quietTimers) ViewRecheckBatch(map[string]bool, uint64, uint64) {}

// tell tells the apps each of ids is filed under section, and returns the same rows as a full answer files them.
func tell(views *revision.View, writes *revision.Book, section assistantwire.TodoListSection, ids ...string) projection.RevisionViews {
	facts, rows := make([]projection.Facts, len(ids)), make([]assistantwire.TodoSummary, len(ids))
	for i, id := range ids {
		facts[i], rows[i] = projection.Facts{ID: id}, assistantwire.TodoSummary{Section: section}
	}
	listed, next := taskview.ClassifyViews(facts, rows, true, func(int) (assistantwire.TaskSummary, bool, time.Time, *[32]byte) {
		return assistantwire.TaskSummary{}, false, time.Time{}, nil
	}, func(int) bool { return false }, revision.NewListedClass)
	views.CommitSeen(quietTimers{}, writes, views.Gen(), writes.Writes(), listed, next, nil, false, false, false)
	return taskview.SnapshotClasses(facts, rows, func(int) bool { return false })
}

func TestALateReadNamesNoRevision(t *testing.T) {
	views, writes := new(revision.View), new(revision.Book)
	defer views.Stop()
	r, prefs, labels := New(views, writes), Prefs{V2: true, CanWait: 24}, map[string]string{"conv": "Release"}
	unread := r.CurrentRevision(prefs, labels)
	rev := writes.ListRevision()
	answered := tell(views, writes, assistantwire.TodoListSectionTodo, "first")
	tag, ok := r.RevisionOf(rev, answered, prefs, labels)
	if !ok || tag == unread || tag != r.CurrentRevision(prefs, labels) || !strings.HasPrefix(tag, `W/"tr1-`) {
		t.Fatalf("a read nothing interrupted: %q, %v; current %q", tag, ok, r.CurrentRevision(prefs, labels))
	}
	if !RevisionMatches([]string{`"x", ` + tag}, tag) || !RevisionMatches([]string{"*"}, tag) || RevisionMatches([]string{`"x"`}, tag) {
		t.Fatal("If-None-Match is misread")
	}
	other := prefs
	other.CanWait++
	if r.CurrentRevision(other, labels) == tag || r.CurrentRevision(prefs, map[string]string{"conv": "Launch"}) == tag {
		t.Fatal("a setting or a direction's name left the revision as it was")
	}

	tell(views, writes, assistantwire.TodoListSectionWorking, "first") // with no write: a run started
	if moved, ok := r.RevisionOf(rev, answered, prefs, labels); ok || r.CurrentRevision(prefs, labels) == tag {
		t.Fatalf("an answer filed otherwise than the apps were told was named %q", moved)
	}
	tell(views, writes, assistantwire.TodoListSectionTodo, "first")
	writes.Changed()
	if late, ok := r.RevisionOf(rev, answered, prefs, labels); ok || late != "" {
		t.Fatalf("the late read was named %q", late)
	}
	if r.CurrentRevision(prefs, labels) == tag {
		t.Fatal("a write left the revision as it was")
	}
}

// A read holds no lock while it hashes, and a token is only ever given for the writes it was read at. Run with -race.
func TestReadsNameTheirRevisionWhileOthersWrite(t *testing.T) {
	views, writes := new(revision.View), new(revision.Book)
	defer views.Stop()
	answered := tell(views, writes, assistantwire.TodoListSectionTodo, "b", "a")
	r := New(views, writes)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 200 {
				rev := writes.ListRevision()
				if tag, ok := r.RevisionOf(rev, slices.Clone(answered), Prefs{}, nil); ok && tag == "" {
					t.Error("a named read has no token")
				}
				r.CurrentRevision(Prefs{}, nil)
			}
		})
	}
	wg.Go(func() {
		for range 200 {
			writes.Changed()
		}
	})
	wg.Wait()
}
