package entrysources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/convproject"
	"github.com/nwverse/persona/server/internal/assistant/entries"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ledgerStore is the manager database's ledger on a MemStore: the entries a lookup finds, every append whole and in
// order, and every lookup, list and behavior event it was asked for, in order.
type ledgerStore struct {
	*platformtest.MemStore
	kept        map[string]proto.AssistantEntry // what AssistantEntry finds, by id
	getErr      error                           // what AssistantEntry answers instead
	appendErrAt int                             // the append (1-based) that fails; 0 for none
	behaviorErr error
	appended    []proto.AssistantEntry
	asked       []string // "get <id>", "list", "behavior <machine> <session> <card> <actor>"
}

var appendedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// AppendAssistantEntry keeps e and answers it stamped, as the database does.
func (s *ledgerStore) AppendAssistantEntry(_ context.Context, e proto.AssistantEntry) (proto.AssistantEntry, error) {
	s.appended = append(s.appended, e)
	if s.appendErrAt == len(s.appended) {
		return proto.AssistantEntry{}, errors.New("append failed")
	}
	e.At = appendedAt
	return e, nil
}

// ListAssistantEntries is not the component's to call directly: the ledger's list goes through entries.Component.List.
func (s *ledgerStore) ListAssistantEntries(_ context.Context, p proto.AssistantEntriesParams, personal bool) (proto.AssistantEntriesResult, error) {
	s.asked = append(s.asked, "list")
	return proto.AssistantEntriesResult{}, errors.New("not the component's")
}

func (s *ledgerStore) AssistantEntry(_ context.Context, id string) (proto.AssistantEntry, error) {
	s.asked = append(s.asked, "get "+id)
	if s.getErr != nil {
		return proto.AssistantEntry{}, s.getErr
	}
	e, ok := s.kept[id]
	if !ok {
		return proto.AssistantEntry{}, errors.New("no such entry")
	}
	return e, nil
}

func (s *ledgerStore) RecordAskBehavior(_ context.Context, machine, session, card, actor string) error {
	s.asked = append(s.asked, strings.Join([]string{"behavior", machine, session, card, actor}, " "))
	return s.behaviorErr
}

// listEntriesStore implements entries.Ledger for entries.Component.List while recording every list call on h.
type listEntriesStore struct {
	*platformtest.MemStore
	h *fakeHost
}

func (s *listEntriesStore) AppendAssistantEntry(context.Context, proto.AssistantEntry) (proto.AssistantEntry, error) {
	return proto.AssistantEntry{}, errors.New("not used")
}

func (s *listEntriesStore) AssistantEntry(context.Context, string) (proto.AssistantEntry, error) {
	return proto.AssistantEntry{}, errors.New("not used")
}

func (s *listEntriesStore) ListAssistantEntries(_ context.Context, p proto.AssistantEntriesParams, personal bool) (proto.AssistantEntriesResult, error) {
	raw, _ := json.Marshal(p)
	s.h.call("ListEntries %s %t", raw, personal)
	return s.h.page, s.h.listErr
}

type fakeEntriesHost struct {
	st platform.Store
}

func (h *fakeEntriesHost) Handle(string, http.HandlerFunc)     {}
func (h *fakeEntriesHost) Store() platform.Store               { return h.st }
func (h *fakeEntriesHost) Logf(string, ...any)                 {}
func (h *fakeEntriesHost) OwnerMachine(context.Context) string { return "" }
func (h *fakeEntriesHost) Hub() ports.Hub                      { return nil }
func (h *fakeEntriesHost) WithExtensionReader(ctx context.Context, _ string) context.Context {
	return ctx
}
func (h *fakeEntriesHost) ExtensionHidesEntry(context.Context) func(proto.AssistantEntry) bool {
	return func(proto.AssistantEntry) bool { return false }
}

type failingSettingsStore struct{ err error }

func (s failingSettingsStore) Setting(context.Context, string, any) (bool, error) {
	return false, s.err
}
func (s failingSettingsStore) PutSetting(context.Context, string, any) error { return s.err }

type directionCore struct{ st platform.Store }

func (c directionCore) Store() platform.Store { return c.st }
func (c directionCore) Logf(string, ...any)   {}

func newGuestPort(st meetingsessionapp.SettingsStore) *meetingbook.Port {
	svc := meetingbook.New(meetingbook.NewDeps(st, time.Now, func(m string) string { return m }, func(a, b string) bool { return a == b }, func(error) {}))
	p := meetingbook.NewPort(func() *meetingsessionapp.Service { return svc }, nil)
	return &p
}

func seedTodoBook(rows map[string]*todobook.Todo, active map[[2]string]string) *todobook.Book {
	var loaded atomic.Bool
	if active == nil {
		active = map[[2]string]string{}
	}
	b := todobook.New(todobook.NewConfig(todobook.WithConfigStore(func() any {
		if !loaded.Load() {
			return struct{}{}
		}
		return nil
	})))
	_, err := b.LoadInventory(context.Background(), todobook.NewInventoryDeps(
		todobook.WithInventoryDepsInventory(func(context.Context, any) (map[string]*todobook.Todo, map[[2]string]string, map[string]string, error) {
			return rows, active, map[string]string{}, nil
		}),
		todobook.WithInventoryDepsAttachObservations(func(context.Context, map[string]*todobook.Todo) error { return nil }),
		todobook.WithInventoryDepsStages(func(context.Context) map[string]stages.TodoStage { return map[string]stages.TodoStage{} }),
		todobook.WithInventoryDepsLoadBriefs(func(context.Context) error { return nil }),
	))
	if err != nil {
		panic(err)
	}
	loaded.Store(true)
	return b
}

// todoRow is a to-do as the book has it: what cardTodoScope reads from *todobook.Book.
type todoRow struct{ project, supervisor, direction string }

// fakeHost is the root's side: the settings, the sessions, the ledger's list and the memory recall, each a value a test
// sets. Collaborator state (guests, entries, todos, leaders, bound projects) lives in real Core collaborators built from
// the test's fields on demand.
type fakeHost struct {
	query        RecallQuery
	project      string
	store        platform.Store
	owner        string
	guest        bool
	guestErr     error
	active       map[[2]string]string // the to-do active in a machine's conversation
	todos        map[string]todoRow
	leaders      map[string]bool
	bound        map[string]string // a leader's bound project's slug
	sessions     map[[2]string]proto.Session
	page         proto.AssistantEntriesResult // what ListEntries answers
	listErr      error
	recall       func([]proto.AssistantEntry) []proto.AssistantEntry // RecallMemory; nil gives the page as it is
	extension    []proto.AssistantEntry                              // what legacy RecallExtensionMemory answers
	queryResults []proto.AssistantEntry                              // what active query RecallExtensionMemory answers
	queryOmitted string                                              // what active query RecallExtensionMemory omits
	calls        []string
}

var _ Host = (*fakeHost)(nil)

func (h *fakeHost) call(format string, args ...any) {
	h.calls = append(h.calls, fmt.Sprintf(format, args...))
}

func (h *fakeHost) Store() platform.Store { return h.store }
func (h *fakeHost) Logf(format string, args ...any) {
	h.call("Logf %s", fmt.Sprintf(format, args...))
}
func (h *fakeHost) Session(_ context.Context, machine, id string) (proto.Session, bool) {
	h.call("Session %s %s", machine, id)
	s, ok := h.sessions[[2]string{machine, id}]
	return s, ok
}
func (h *fakeHost) OwnerMachine(context.Context) string { h.call("OwnerMachine"); return h.owner }
func (h *fakeHost) RecallMemory(_ context.Context, session string, entries []proto.AssistantEntry) []proto.AssistantEntry {
	h.call("RecallMemory %s %v", session, itemsOf(entries))
	if h.recall == nil {
		return entries
	}
	return h.recall(entries)
}
func (h *fakeHost) RecallExtensionMemory(_ context.Context, machine, session, project string, q RecallQuery) ([]proto.AssistantEntry, string) {
	h.query, h.project = q, project
	if q.Query() != "" {
		h.call("RecallExtensionMemoryQuery %s %s %q %q", machine, session, project, q.Query())
		if len(h.queryResults) > 0 {
			h.recordJournal(session, "", "recall", h.queryResults)
		}
		return h.queryResults, h.queryOmitted
	}
	h.call("RecallExtensionMemory %s %s %q %q", machine, session, project, q.Tag())
	if len(h.extension) > 0 {
		h.recordJournal(session, "", "recall", h.extension)
	}
	return h.extension, ""
}

func (h *fakeHost) recordJournal(session, role, scene string, entries []proto.AssistantEntry) {
	var delivered []string
	for _, e := range entries {
		delivered = append(delivered, string(e.ID)+"/"+e.MemoryExtension)
	}
	h.call("JournalMemory %s %q %s %v", session, role, scene, delivered)
}

func (h *fakeHost) collaborators() Option {
	entriesComp := entries.New(&fakeEntriesHost{st: &listEntriesStore{MemStore: &platformtest.MemStore{}, h: h}})
	return WithCollaborators(
		func() *meetingbook.Port {
			if h.guestErr != nil {
				return newGuestPort(failingSettingsStore{err: h.guestErr})
			}
			st := &platformtest.MemStore{}
			p := newGuestPort(st)
			if h.guest {
				_ = p.GuestSet(context.Background(), "box", "conv-main", []string{"ext.read"})
			}
			return p
		},
		func() *entries.Component { return entriesComp },
		func() *todobook.Book {
			rows := make(map[string]*todobook.Todo, len(h.todos))
			for id, tr := range h.todos {
				row := &todobook.Todo{ID: id, Project: tr.project, DirectionID: tr.direction}
				if tr.supervisor != "" {
					row.Supervision = &todobook.Supervision{Supervisor: tr.supervisor}
				}
				rows[id] = row
			}
			return seedTodoBook(rows, h.active)
		},
		nil,
		func(context.Context) *supervisionstore.Directory {
			var leaders []string
			for id, ok := range h.leaders {
				if ok {
					leaders = append(leaders, id)
				}
			}
			dir := supervisionstore.Open(nil, "", "", nil).Shared(new(supervisionstore.Cache), leaders, nil, nil)
			return &dir
		},
		func() *direction.Owner {
			st := &platformtest.MemStore{}
			m := make(map[string]*direction.Direction, len(h.bound))
			for id, slug := range h.bound {
				m[id] = &direction.Direction{Project: slug, By: direction.ByUser}
			}
			_ = st.PutSetting(context.Background(), settings.DirectionsKey, m)
			return direction.New(directionCore{st: st}, time.Now, time.AfterFunc)
		},
		func() *convproject.Book { return &convproject.Book{} },
	)
}

// itemsOf is each entry's id, marked "and more" when the entry carries any other field.
func itemsOf(entries []proto.AssistantEntry) []string {
	items := []string{}
	for _, e := range entries {
		item := string(e.ID)
		if !reflect.DeepEqual(e, proto.AssistantEntry{ID: e.ID}) {
			item += " and more"
		}
		items = append(items, item)
	}
	return items
}

// rig is the component on a fake Host over a ledger, the owner's machine "box".
type rig struct {
	c     *Component
	host  *fakeHost
	store *ledgerStore
}

func newRig() *rig {
	st := &ledgerStore{MemStore: &platformtest.MemStore{}}
	h := &fakeHost{store: st, owner: "box"}
	return &rig{c: New(h, h.collaborators()), host: h, store: st}
}

func wantCalls(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if got == nil {
		got = []string{}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s:\n got %q\nwant %q", what, got, want)
	}
}

var createdAt = time.Date(2026, 12, 8, 12, 0, 0, 999, time.UTC)

// expiry is createdAt, to the microsecond, and fourteen days.
var expiry = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func releaseCard() proto.Interaction {
	yes := true
	return proto.Interaction{ID: "card-1", MachineID: "box", SessionID: "conv-main", Kind: proto.IxQuestion, CreatedAt: createdAt,
		Reversible: &yes, Questions: []proto.Question{
			{Question: "Which release path?", Options: []proto.QuestionOption{{Label: "Stage"}, {Label: "Release"}}},
			{Question: "Which checks?", MultiSelect: true, Options: []proto.QuestionOption{{Label: "Unit"}, {Label: "Race"}}},
			{Question: "Not answered?", Options: []proto.QuestionOption{{Label: "Yes"}}},
			{Question: "Answered blank?", Options: []proto.QuestionOption{{Label: "Yes"}}},
		}}
}

func TestCardDecisionsWriteEachAnsweredQuestionAsTheOwnersDecision(t *testing.T) {
	r := newRig()
	r.host.sessions = map[[2]string]proto.Session{{"box", "conv-main"}: {SessionID: "conv-main", Space: "finance"}}
	answer := proto.Resolution{Reason: "Keep a way back.", Answers: map[string]string{
		"Which release path?": "Stage", "Which checks?": "Unit, Race", "Answered blank?": "  "}}
	if err := r.c.CardDecisions(context.Background(), releaseCard(), answer, "resolved"); err != nil {
		t.Fatal(err)
	}
	yes := true
	entry := func(id, question, answer string, options, selected, rejected []string) proto.AssistantEntry {
		return proto.AssistantEntry{ID: proto.AssistantEntryID(id), Type: "decision", Text: question + ": " + answer, Quote: answer,
			OriginSpace: "finance", Source: proto.AssistantEntrySource{Machine: "box", Session: "conv-main", Card: "card-1"},
			Scope:     proto.AssistantEntryScope{Executor: "system", Machine: []string{"box"}, Personal: true},
			ExpiresAt: expiry, Trust: "user_verbatim", By: "user", Status: "active",
			Decision: &proto.AssistantEntryDecision{Options: options, Selected: selected, Rejected: rejected,
				Reason: "Keep a way back.", Reversible: &yes}}
	}
	want := []proto.AssistantEntry{
		// The ids are the card's, the same for the same card and question, so a replay appends nothing new.
		entry("entry_a6991dc048037068a5197e5c09bc4545", "Which release path?", "Stage",
			[]string{"Stage", "Release"}, []string{"Stage"}, []string{"Release"}),
		// A multi-selection or free answer is kept as it is, one more option, and nothing is rejected.
		entry("entry_ec10882b087181e8760206b7d080dbdf", "Which checks?", "Unit, Race",
			[]string{"Unit", "Race", "Unit, Race"}, []string{"Unit, Race"}, []string{}),
	}
	if !reflect.DeepEqual(r.store.appended, want) {
		t.Fatalf("appended:\n got %+v\nwant %+v", r.store.appended, want)
	}
	wantCalls(t, "ledger", r.store.asked, "behavior box conv-main card-1 owner")
	wantCalls(t, "host", r.host.calls, "Session box conv-main", "Session box conv-main")
}

func TestCardDecisionsWriteOnlyTheOwnersResolvedAnswers(t *testing.T) {
	answered := proto.Resolution{Answers: map[string]string{"Which release path?": "Stage"}}
	for _, tc := range []struct {
		name     string
		edit     func(r *rig, ix *proto.Interaction, res *proto.Resolution, status *string)
		appended int
		ledger   []string // the ledger's lookups and behavior events
		host     []string
	}{
		{"no ledger", func(r *rig, _ *proto.Interaction, _ *proto.Resolution, _ *string) { r.host.store = nil }, 0, nil, nil},
		{"a store without the ledger", func(r *rig, _ *proto.Interaction, _ *proto.Resolution, _ *string) {
			r.host.store = &platformtest.MemStore{}
		}, 0, nil, nil},
		{"an approval", func(_ *rig, ix *proto.Interaction, _ *proto.Resolution, _ *string) { ix.Kind = proto.IxPermission }, 0, nil, nil},
		{"a secret", func(_ *rig, ix *proto.Interaction, _ *proto.Resolution, _ *string) { ix.Secret = true }, 0, nil, nil},
		{"a form", func(_ *rig, ix *proto.Interaction, _ *proto.Resolution, _ *string) {
			ix.Fields = []proto.Field{{Key: "amount"}}
		}, 0, nil, nil},
		{"dismissed", func(_ *rig, _ *proto.Interaction, res *proto.Resolution, _ *string) { res.Dismiss = true }, 0, nil, nil},
		{"cancelled", func(_ *rig, _ *proto.Interaction, res *proto.Resolution, _ *string) { res.Cancel = true }, 0, nil, nil},
		{"expired unanswered", func(_ *rig, _ *proto.Interaction, _ *proto.Resolution, status *string) { *status = "expired" }, 0, nil, nil},
		{"failed", func(_ *rig, _ *proto.Interaction, _ *proto.Resolution, status *string) { *status = "failed" }, 0, nil, nil},
		// An expired card's default answer is an answer event, never the owner's decision.
		{"expired with the default", func(_ *rig, _ *proto.Interaction, res *proto.Resolution, status *string) {
			*status, res.AnsweredBy = "expired", proto.AnsweredByDefault
		}, 0, []string{"behavior box conv-main card-1 default"}, nil},
		{"answered by the assistant", func(_ *rig, _ *proto.Interaction, res *proto.Resolution, _ *string) {
			res.AnsweredBy = proto.AnsweredByAssistant
		}, 0, []string{"behavior box conv-main card-1 agent"}, nil},
		{"answered at the terminal", func(_ *rig, _ *proto.Interaction, res *proto.Resolution, _ *string) {
			res.AnsweredBy = proto.AnsweredByTerminal
		}, 0, []string{"behavior box conv-main card-1 system"}, nil},
		{"a guest's card", func(r *rig, _ *proto.Interaction, _ *proto.Resolution, _ *string) { r.host.guest = true },
			0, nil, nil},
		// A conversation the guests cannot be told about counts as the owner's own, with the error logged.
		{"guests unreadable", func(r *rig, _ *proto.Interaction, _ *proto.Resolution, _ *string) {
			r.host.guestErr = errors.New("guests unreadable")
		}, 1, []string{"behavior box conv-main card-1 owner"}, []string{"Logf assistant: guest conversations unreadable: guests unreadable", "Session box conv-main"}},
		// A card without an id records no answer event; its decision is still written.
		{"no card id", func(_ *rig, ix *proto.Interaction, _ *proto.Resolution, _ *string) { ix.ID = "" },
			1, nil, []string{"Session box conv-main"}},
		{"no answers", func(_ *rig, _ *proto.Interaction, res *proto.Resolution, _ *string) { res.Answers = nil },
			0, nil, nil},
		// An answer event that cannot be recorded is logged and the decision is still written.
		{"answer event refused", func(r *rig, _ *proto.Interaction, _ *proto.Resolution, _ *string) {
			r.store.behaviorErr = errors.New("refused")
		}, 1, []string{"behavior box conv-main card-1 owner"}, []string{"Logf entries: could not record answer event", "Session box conv-main"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig()
			ix, res, status := releaseCard(), answered, "resolved"
			ix.Questions = ix.Questions[:1]
			tc.edit(r, &ix, &res, &status)
			if err := r.c.CardDecisions(context.Background(), ix, res, status); err != nil {
				t.Fatal(err)
			}
			if len(r.store.appended) != tc.appended {
				t.Fatalf("appended %+v, want %d", r.store.appended, tc.appended)
			}
			wantCalls(t, "ledger", r.store.asked, tc.ledger...)
			wantCalls(t, "host", r.host.calls, tc.host...)
		})
	}
}

func TestCardDecisionsStopAtTheFirstAppendTheLedgerRefuses(t *testing.T) {
	r := newRig()
	r.store.appendErrAt = 1
	answer := proto.Resolution{Answers: map[string]string{"Which release path?": "Stage", "Which checks?": "Unit"}}
	if err := r.c.CardDecisions(context.Background(), releaseCard(), answer, "resolved"); err == nil || err.Error() != "append failed" {
		t.Fatalf("err = %v", err)
	}
	if len(r.store.appended) != 1 {
		t.Fatalf("appended after the refusal: %+v", r.store.appended)
	}
}

func TestACardDecisionTakesItsToDoProjectDirectionAndExpiry(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name               string
		ix                 proto.Interaction
		active             string
		todo               todoRow
		leaders            []string
		projects, tags     []string
		expiresAt          time.Time
		noTodoInTheBookFor bool
	}{
		{name: "the to-do the card names, supervised by a leader",
			ix:   proto.Interaction{MachineID: "box", SessionID: "conv-main", TodoID: wireids.TodoID(" todo-1 "), CreatedAt: createdAt},
			todo: todoRow{project: " alpha ", supervisor: " lead ", direction: "dir-ignored"}, leaders: []string{"lead"},
			projects: []string{"alpha"}, tags: []string{"todo:todo-1", "direction:lead"}, expiresAt: expiry},
		{name: "a leader's to-do without a project takes the leader's bound project",
			ix:   proto.Interaction{MachineID: "box", SessionID: "conv-main", ToolInput: json.RawMessage(`{"todo_id":"todo-1"}`)},
			todo: todoRow{supervisor: "lead"}, leaders: []string{"lead"},
			projects: []string{"lead-project"}, tags: []string{"todo:todo-1", "direction:lead"}},
		{name: "a to-do supervised by no leader keeps its own direction",
			ix:       proto.Interaction{MachineID: "box", SessionID: "conv-main", TodoID: "todo-1", ExpiresAt: createdAt},
			todo:     todoRow{project: "alpha", supervisor: "conv-other", direction: " dir-1 "},
			projects: []string{"alpha"}, tags: []string{"todo:todo-1", "direction:dir-1"}, expiresAt: expiry},
		{name: "an unsupervised to-do without a direction",
			ix:   proto.Interaction{MachineID: "box", SessionID: "conv-main", TodoID: "todo-1"},
			todo: todoRow{project: "alpha"}, projects: []string{"alpha"}, tags: []string{"todo:todo-1"}},
		{name: "a to-do the book does not have keeps only its tag",
			ix: proto.Interaction{MachineID: "box", SessionID: "conv-main", TodoID: "todo-gone"}, noTodoInTheBookFor: true,
			tags: []string{"todo:todo-gone"}},
		{name: "a card naming no to-do takes the one active in its conversation",
			ix:     proto.Interaction{MachineID: "box", SessionID: "conv-main", ToolInput: json.RawMessage(`{"todo_id":"  "}`)},
			active: "todo-1", todo: todoRow{project: "alpha"}, projects: []string{"alpha"}, tags: []string{"todo:todo-1"}},
		{name: "a card from a leader's conversation takes its direction and bound project",
			ix: proto.Interaction{MachineID: "box", SessionID: "lead"}, leaders: []string{"lead"},
			projects: []string{"lead-project"}, tags: []string{"direction:lead"}},
		{name: "a leader's card on its own to-do names the direction once and keeps the to-do's project",
			ix:   proto.Interaction{MachineID: "box", SessionID: "lead", TodoID: "todo-1", CreatedAt: createdAt},
			todo: todoRow{project: "alpha", supervisor: "lead"}, leaders: []string{"lead"},
			projects: []string{"alpha"}, tags: []string{"todo:todo-1", "direction:lead"}, expiresAt: expiry},
		{name: "a card of no to-do and no leader",
			ix: proto.Interaction{MachineID: "box", SessionID: "conv-main", ToolInput: json.RawMessage(`not json`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig()
			r.host.bound = map[string]string{"lead": "lead-project"}
			r.host.leaders = map[string]bool{}
			for _, l := range tc.leaders {
				r.host.leaders[l] = true
			}
			r.host.active = map[[2]string]string{{"box", tc.ix.SessionID}: tc.active}
			if !tc.noTodoInTheBookFor {
				r.host.todos = map[string]todoRow{"todo-1": tc.todo}
			}
			projects, tags, expiresAt, err := r.c.cardDecisionScopeAndMeta(ctx, tc.ix)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(projects, tc.projects) || !slices.Equal(tags, tc.tags) || !expiresAt.Equal(tc.expiresAt) {
				t.Fatalf("got (%q, %q, %v), want (%q, %q, %v)", projects, tags, expiresAt, tc.projects, tc.tags, tc.expiresAt)
			}
			wantCalls(t, "host", r.host.calls)
		})
	}
	if cardDecisionDefaultTTL != 14*24*time.Hour || TodoTagPrefix != "todo:" || DirectionTagPrefix != "direction:" {
		t.Fatal("the decision's expiry or its tags changed")
	}
}

func TestTheEntriesToolIsTheOwnersOwnConversationsOnly(t *testing.T) {
	for _, tc := range []struct {
		name    string
		edit    func(h *fakeHost)
		outward bool
	}{
		{"a guest", func(h *fakeHost) { h.guest = true }, false},
		{"guests unreadable", func(h *fakeHost) { h.guestErr = errors.New("unreadable") }, false},
		{"an outward reader", func(*fakeHost) {}, true},
	} {
		for _, name := range []string{"decisions_query", "decision_record"} {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				r := newRig()
				tc.edit(r.host)
				ctx := context.Background()
				if tc.outward {
					ctx = requestrole.WithOutward(ctx)
				}
				out, err := r.c.Tool(ctx, "box", "conv-main", name, json.RawMessage(`{}`))
				if out != "" || err == nil || err.Error() != "entries are only available in the owner's assistant conversations" {
					t.Fatalf("got %q, %v", out, err)
				}
				wantCalls(t, "host", r.host.calls)
				wantCalls(t, "ledger", r.store.asked)
				if len(r.store.appended) != 0 {
					t.Fatalf("appended %+v", r.store.appended)
				}
			})
		}
	}
}

func invalidParams(t *testing.T, err error, method string) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != bus.CodeInvalidParams || !strings.HasPrefix(re.Message, method+": ") {
		t.Fatalf("err = %v, want %s's invalid params", err, method)
	}
}

func TestDecisionsQueryRecallsTheLedgersDecisionsAndTheMemoryExtensions(t *testing.T) {
	ctx := context.Background()
	page := proto.AssistantEntriesResult{Entries: []proto.AssistantEntry{{ID: "e1"}, {ID: "e2"}, {ID: "e3"}}, After: "cursor-1", HasMore: true}
	extension := []proto.AssistantEntry{
		{ID: "memory_ext:m1", Text: "Prefers <short> replies & links", MemoryExtension: "notes", Type: "fact"},
		{ID: "memory_ext:m2", Text: "Works on alpha", MemoryExtension: "notes"},
	}
	r := newRig()
	r.host.page, r.host.extension = page, extension
	r.host.recall = func(es []proto.AssistantEntry) []proto.AssistantEntry { return es[1:] }
	out, err := r.c.Tool(ctx, "box", "conv-main", "decisions_query", json.RawMessage(`{"tag":"deploy","project":" Alpha ","limit":3}`))
	if err != nil {
		t.Fatal(err)
	}
	// The page is the ledger's (its cursor and has_more), less what the recall leaves out; the memory extension's
	// entries come beside it, their id and text only.
	ledger, _ := json.Marshal(proto.AssistantEntriesResult{Entries: page.Entries[1:], After: "cursor-1", HasMore: true})
	want := strings.TrimSuffix(string(ledger), "}") + `,"memory":[{"id":"memory_ext:m1","text":"Prefers \u003cshort\u003e replies \u0026 links"},` +
		`{"id":"memory_ext:m2","text":"Works on alpha"}]}`
	if out != want {
		t.Fatalf("answer\n got %s\nwant %s", out, want)
	}
	wantCalls(t, "host", r.host.calls, "OwnerMachine",
		`ListEntries {"limit":3,"tag":"deploy","project":" Alpha ","type":"decision"} true`,
		"RecallMemory conv-main [e1 e2 e3]",
		`RecallExtensionMemory box conv-main " Alpha " "deploy"`,
		`JournalMemory conv-main "" recall [memory_ext:m1/notes memory_ext:m2/notes]`)
	wantCalls(t, "ledger", r.store.asked)
}

func TestDecisionsQueryLeavesTheMemoryExtensionOutWhereItHasNoPlace(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, machine, args string
		recalled            []proto.AssistantEntry
		omitted             string
		calls               []string
	}{
		{name: "another machine reads no personal entries and no memory", machine: "laptop", args: `{}`,
			calls: []string{"OwnerMachine", `ListEntries {"limit":50,"type":"decision"} false`, "RecallMemory conv-main []"}},
		{name: "no machine", machine: "", args: `{}`,
			calls: []string{`ListEntries {"limit":50,"type":"decision"} false`, "RecallMemory conv-main []"}},
		{name: "a later page", machine: "box", args: `{"after":"eyJhdCI6IjIwMjYtMDEtMDJUMDM6MDQ6MDVaIiwiaWQiOiJlMSJ9"}`,
			calls: []string{"OwnerMachine", `ListEntries {"after":"eyJhdCI6IjIwMjYtMDEtMDJUMDM6MDQ6MDVaIiwiaWQiOiJlMSJ9","limit":50,"type":"decision"} true`, "RecallMemory conv-main []"}},
		{name: "who wrote it", machine: "box", args: `{"by":"user"}`, omitted: "ledger_filters",
			calls: []string{"OwnerMachine", `ListEntries {"limit":50,"by":"user","type":"decision"} true`, "RecallMemory conv-main []"}},
		{name: "how far it is trusted", machine: "box", args: `{"trust":"inferred"}`, omitted: "ledger_filters",
			calls: []string{"OwnerMachine", `ListEntries {"limit":50,"trust":"inferred","type":"decision"} true`, "RecallMemory conv-main []"}},
		{name: "a status but active", machine: "box", args: `{"status":"wrong"}`, omitted: "ledger_filters",
			calls: []string{"OwnerMachine", `ListEntries {"limit":50,"status":"wrong","type":"decision"} true`, "RecallMemory conv-main []"}},
		// The active status is what the extension's entries are, so it recalls them; an empty recall is no memory.
		{name: "active", machine: "box", args: `{"status":"active"}`,
			calls: []string{"OwnerMachine", `ListEntries {"limit":50,"status":"active","type":"decision"} true`, "RecallMemory conv-main []",
				`RecallExtensionMemory box conv-main "" ""`}},
		{name: "nothing recalled", machine: "box", args: `{}`, recalled: []proto.AssistantEntry{},
			calls: []string{"OwnerMachine", `ListEntries {"limit":50,"type":"decision"} true`, "RecallMemory conv-main []",
				`RecallExtensionMemory box conv-main "" ""`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig()
			r.host.extension = tc.recalled
			out, err := r.c.Tool(ctx, tc.machine, "conv-main", "decisions_query", json.RawMessage(tc.args))
			if err != nil {
				t.Fatal(err)
			}
			want := `{"entries":[],"after":"","has_more":false}`
			if tc.omitted != "" {
				want = `{"entries":[],"after":"","has_more":false,"memory_omitted":"` + tc.omitted + `"}`
			}
			if out != want {
				t.Fatalf("answer %s, want %s", out, want)
			}
			wantCalls(t, "host", r.host.calls, tc.calls...)
		})
	}
}

func TestDecisionsQueryRefusesWhatTheLedgerRefuses(t *testing.T) {
	ctx := context.Background()
	r := newRig()
	_, err := r.c.Tool(ctx, "box", "conv-main", "decisions_query", json.RawMessage(`{"tags":"deploy"}`))
	invalidParams(t, err, "decisions_query")
	wantCalls(t, "host", r.host.calls)

	r = newRig()
	r.host.listErr = errors.New("entries require the manager database")
	if out, err := r.c.Tool(ctx, "box", "conv-main", "decisions_query", nil); out != "" || err != r.host.listErr {
		t.Fatalf("got %q, %v", out, err)
	}
	wantCalls(t, "host", r.host.calls, "OwnerMachine",
		`ListEntries {"limit":50,"type":"decision"} true`)
}

func decisionArgs(extra string) json.RawMessage {
	return json.RawMessage(`{"entry":{"text":"Stage the example release.","decision":{"options":["Stage","Release"],` +
		`"selected":["Stage"],"rejected":["Release"],"reason":"Keep a way back."}` + extra + `}}`)
}

func TestDecisionRecordWritesTheModelsDecisionAndTheQuotesItCites(t *testing.T) {
	ctx := context.Background()
	r := newRig()
	r.host.sessions = map[[2]string]proto.Session{
		{"box", "conv-main"}: {SessionID: "conv-main"},
		{"box", "conv-src"}:  {SessionID: "conv-src", Space: "health"},
	}
	args := json.RawMessage(`{"entry":{"id":"from-the-model","by":"user","trust":"user_verbatim","status":"wrong","ext_id":"x",` +
		`"text":"Stage the example release.","decision":{"options":["Stage","Release"],"selected":["Stage"],"rejected":["Release"]},` +
		`"origin_space":"general"},` +
		`"user_quotes":[{"quote":"Use the example workflow.","source":{"machine":"box","session":"conv-main","msg_uuid":"message-1"},` +
		`"trust":"user_verbatim","by":"agent","status":"wrong","supersedes":"entry_x","ext_id":"y","origin_space":"general"},` +
		`{"type":"preference","text":"Short replies.","quote":"keep it short","source":{"machine":"box","session":"conv-src","msg_uuid":"message-2"},` +
		`"scope":{"executor":"any","personal":true}}]}`)
	out, err := r.c.Tool(ctx, "box", "conv-main", "decision_record", args)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.store.appended) != 3 {
		t.Fatalf("appended %+v", r.store.appended)
	}
	decision := r.store.appended[0]
	// The server decides who wrote it, how far it is trusted, its state and its space; the model does not. Its id is
	// the hash of the machine, the conversation and the whole normalized request.
	wantDecision := proto.AssistantEntry{ID: "entry_069afb927967edab8c408d31248e1e0c", Type: "decision", Text: "Stage the example release.", By: "agent",
		Trust: "agent", Status: "active", Category: []string{}, RelayedVia: []string{}, Tag: []string{},
		Source: proto.AssistantEntrySource{Machine: "box", Session: "conv-main"},
		Scope:  proto.AssistantEntryScope{Executor: "assistant", Machine: []string{}, Project: []string{}},
		Decision: &proto.AssistantEntryDecision{Options: []string{"Stage", "Release"}, Selected: []string{"Stage"},
			Rejected: []string{"Release"}}}
	if !reflect.DeepEqual(decision, wantDecision) {
		t.Fatalf("decision\n got %+v\nwant %+v", decision, wantDecision)
	}
	wantQuotes := []proto.AssistantEntry{
		// A quote the model cites is the user's words, inferred until its message verifies it, a fact by default.
		{ID: "entry_0f67f30817d0828e876adcc1c0824998", Type: "fact", Text: "Use the example workflow.", Quote: "Use the example workflow.",
			Source: proto.AssistantEntrySource{Machine: "box", Session: "conv-main", Message: "message-1"},
			Scope:  proto.AssistantEntryScope{Executor: "assistant"}, By: "user", Trust: "inferred", Status: "active"},
		// A quote from another conversation takes that conversation's space; the owner's machine may write a personal one.
		{ID: proto.AssistantEntryID(entrySourceID("quote", "box", "conv-src", "message-2", "keep it short")), Type: "preference",
			Text: "Short replies.", Quote: "keep it short", OriginSpace: "health",
			Source: proto.AssistantEntrySource{Machine: "box", Session: "conv-src", Message: "message-2"},
			Scope:  proto.AssistantEntryScope{Executor: "any", Personal: true}, By: "user", Trust: "inferred", Status: "active"},
	}
	if !reflect.DeepEqual(r.store.appended[1:], wantQuotes) {
		t.Fatalf("quotes\n got %+v\nwant %+v", r.store.appended[1:], wantQuotes)
	}
	stamped := decision
	stamped.At = appendedAt
	raw, _ := json.Marshal(map[string]any{"entry": stamped})
	if out != string(raw) {
		t.Fatalf("answer %s, want %s", out, raw)
	}
	// The second quote is personal, so the owner's machine is asked for it alone; each space is read when it is needed.
	wantCalls(t, "host", r.host.calls, "Session box conv-main", "OwnerMachine",
		"Session box conv-main", "Session box conv-src", "Session box conv-main")
	wantCalls(t, "ledger", r.store.asked)

	// The same request again is the same decision, so the ledger's idempotent append keeps one.
	again := newRig()
	again.host.sessions = r.host.sessions
	if _, err := again.c.Tool(ctx, "box", "conv-main", "decision_record", args); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.store.appended, r.store.appended) {
		t.Fatalf("replay appended %+v, first %+v", again.store.appended, r.store.appended)
	}
	other := newRig()
	if _, err := other.c.Tool(ctx, "box", "conv-other", "decision_record", decisionArgs("")); err != nil {
		t.Fatal(err)
	}
	if other.store.appended[0].ID == decision.ID {
		t.Fatal("two requests share a decision id")
	}
}

func TestDecisionRecordTakesTheConversationsOwnSpaceFirst(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		sessions map[[2]string]proto.Session
		source   string
		space    string
		calls    []string
	}{
		{"the recording conversation's space", map[[2]string]proto.Session{
			{"box", "conv-space"}: {Space: "finance"}, {"box", "conv-src"}: {Space: "health"}},
			`,"source":{"machine":"box","session":"conv-src"}`, "finance", []string{"Session box conv-space"}},
		{"the source conversation's space", map[[2]string]proto.Session{{"box", "conv-src"}: {Space: "health"}},
			`,"source":{"machine":"box","session":"conv-src"}`, "health", []string{"Session box conv-space", "Session box conv-src"}},
		{"the conversation itself, in no space", map[[2]string]proto.Session{{"box", "conv-space"}: {}},
			``, "", []string{"Session box conv-space"}},
		{"a source not found", nil,
			`,"source":{"machine":"laptop","session":"conv-src"}`, "", []string{"Session box conv-space", "Session laptop conv-src"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig()
			r.host.sessions = tc.sessions
			if _, err := r.c.Tool(ctx, "box", "conv-space", "decision_record", decisionArgs(tc.source)); err != nil {
				t.Fatal(err)
			}
			if got := r.store.appended[0].OriginSpace; got != tc.space {
				t.Fatalf("space %q, want %q", got, tc.space)
			}
			wantCalls(t, "host", r.host.calls, tc.calls...)
		})
	}
}

func TestDecisionRecordRefusesBeforeItWrites(t *testing.T) {
	ctx := context.Background()
	quotes := make([]string, 21)
	for i := range quotes {
		quotes[i] = fmt.Sprintf(`{"quote":"q%d","source":{"machine":"box","session":"conv-main","msg_uuid":"m%d"}}`, i, i)
	}
	for _, tc := range []struct {
		name, machine, args, err string
		invalid                  bool
		edit                     func(r *rig)
	}{
		{name: "an unknown field", machine: "box", args: `{"entry":{},"note":"x"}`, invalid: true},
		{name: "an unknown field in the entry", machine: "box", args: `{"entry":{"text":"x","note":"x"}}`, invalid: true},
		{name: "an unknown field in a quote", machine: "box", args: `{"entry":{},"user_quotes":[{"quote":"x","note":"x"}]}`, invalid: true},
		{name: "no ledger", machine: "box", args: string(decisionArgs("")), err: "entries require the manager database",
			edit: func(r *rig) { r.host.store = nil }},
		{name: "a personal entry off the owner's machine", machine: "laptop",
			args: string(decisionArgs(`,"scope":{"executor":"assistant","personal":true}`)), err: "personal entries require the owner's machine"},
		{name: "a personal quote off the owner's machine", machine: "laptop",
			args: `{"entry":` + strings.TrimPrefix(strings.TrimSuffix(string(decisionArgs("")), "}"), `{"entry":`) +
				`,"user_quotes":[{"quote":"q","source":{"machine":"box","session":"conv-main","msg_uuid":"m"},"scope":{"executor":"any","personal":true}}]}`,
			err: "personal quotes require the owner's machine"},
		{name: "too many quotes", machine: "box",
			args: `{"entry":` + strings.TrimPrefix(strings.TrimSuffix(string(decisionArgs("")), "}"), `{"entry":`) +
				`,"user_quotes":[` + strings.Join(quotes, ",") + `]}`, err: "at most 20 user_quotes"},
		{name: "a quote without its message", machine: "box",
			args: `{"entry":` + strings.TrimPrefix(strings.TrimSuffix(string(decisionArgs("")), "}"), `{"entry":`) +
				`,"user_quotes":[{"quote":"q","source":{"machine":"box","session":"conv-main"}}]}`, err: "user entries require a quote and source"},
		{name: "a decision without a choice", machine: "box", args: `{"entry":{"text":"x","decision":{"options":["a"]}}}`,
			err: "decisions require structured choices"},
		{name: "superseding a user's entry", machine: "box", args: string(decisionArgs(`,"supersedes":"entry_user"`)),
			err: "a model cannot supersede user or verified entries"},
		{name: "superseding an inferred entry", machine: "box", args: string(decisionArgs(`,"supersedes":"entry_inferred"`)),
			err: "a model cannot supersede user or verified entries"},
		{name: "superseding the user's words, however far trusted", machine: "box",
			args: string(decisionArgs(`,"supersedes":"entry_user_agent"`)), err: "a model cannot supersede user or verified entries"},
		{name: "superseding what the ledger cannot read", machine: "box", args: string(decisionArgs(`,"supersedes":"entry_agent"`)),
			err: "ledger down", edit: func(r *rig) { r.store.getErr = errors.New("ledger down") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig()
			r.store.kept = map[string]proto.AssistantEntry{
				"entry_user":       {ID: "entry_user", By: "user", Trust: "user_verbatim"},
				"entry_inferred":   {ID: "entry_inferred", By: "agent", Trust: "inferred"},
				"entry_user_agent": {ID: "entry_user_agent", By: "user", Trust: "agent"},
				"entry_agent":      {ID: "entry_agent", By: "agent", Trust: "agent"},
			}
			if tc.edit != nil {
				tc.edit(r)
			}
			out, err := r.c.Tool(ctx, tc.machine, "conv-main", "decision_record", json.RawMessage(tc.args))
			if tc.invalid {
				invalidParams(t, err, "decision_record")
			} else if err == nil || err.Error() != tc.err {
				t.Fatalf("err = %v, want %q", err, tc.err)
			}
			if out != "" || len(r.store.appended) != 0 {
				t.Fatalf("got %q, appended %+v", out, r.store.appended)
			}
		})
	}
}

func TestDecisionRecordSupersedesTheModelsOwnEntry(t *testing.T) {
	r := newRig()
	r.store.kept = map[string]proto.AssistantEntry{"entry_agent": {ID: "entry_agent", By: "agent", Trust: "agent"}}
	if _, err := r.c.Tool(context.Background(), "box", "conv-main", "decision_record",
		decisionArgs(`,"supersedes":"entry_agent","quote":"Stage it","source":{"msg_uuid":"message-1"}`)); err != nil {
		t.Fatal(err)
	}
	wantCalls(t, "ledger", r.store.asked, "get entry_agent")
	// A decision with the user's words is theirs, inferred until the message verifies it.
	if got := r.store.appended; len(got) != 1 || got[0].Supersedes != "entry_agent" || got[0].By != "user" || got[0].Trust != "inferred" {
		t.Fatalf("appended %+v", got)
	}
}

func TestDecisionRecordAnswersTheLedgersRefusal(t *testing.T) {
	for _, at := range []int{1, 2} {
		r := newRig()
		r.store.appendErrAt = at
		args := `{"entry":` + strings.TrimPrefix(strings.TrimSuffix(string(decisionArgs("")), "}"), `{"entry":`) +
			`,"user_quotes":[{"quote":"q","source":{"machine":"box","session":"conv-main","msg_uuid":"m"}},` +
			`{"quote":"r","source":{"machine":"box","session":"conv-main","msg_uuid":"n"}}]}`
		out, err := r.c.Tool(context.Background(), "box", "conv-main", "decision_record", json.RawMessage(args))
		if out != "" || err == nil || err.Error() != "append failed" || len(r.store.appended) != at {
			t.Fatalf("refusal at %d: %q, %v, appended %d", at, out, err, len(r.store.appended))
		}
	}
}

func TestDecisionsQueryWireAndToolSchema(t *testing.T) {
	// Wire struct JSON round-trip and omitempty semantics.
	emptyJSON, err := json.Marshal(proto.AssistantEntriesParams{Tag: "deploy"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(emptyJSON), `"project"`) {
		t.Fatalf("empty Project was not omitted: %s", emptyJSON)
	}
	withProjectJSON, err := json.Marshal(proto.AssistantEntriesParams{Tag: "deploy", Project: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	var decoded proto.AssistantEntriesParams
	if err := json.Unmarshal(withProjectJSON, &decoded); err != nil || decoded.Project != "alpha" || decoded.Tag != "deploy" {
		t.Fatalf("round-trip = %+v (%v) from %s", decoded, err, withProjectJSON)
	}
	// MCP tool definition exposes optional project: string and usage note.
	tool := prompts.Tool("decisions_query")
	if !strings.Contains(strings.ToLower(tool.Description), "project") {
		t.Fatalf("decisions_query description does not explain project: %q", tool.Description)
	}
	var schema struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Properties["project"].Type != "string" || slices.Contains(schema.Required, "project") {
		t.Fatalf("decisions_query input_schema project = %+v, required = %v", schema.Properties["project"], schema.Required)
	}
	if schema.Properties["channel"].Type != "string" || slices.Contains(schema.Required, "channel") {
		t.Fatal("channel must be optional")
	}
}

func TestQueryChannels(t *testing.T) {
	entries := []memrecall.RecallEntry{}
	for _, id := range []string{"portrait:overview", "fact", "person:example", "work"} {
		tags := map[string][]string{"fact": {"track:life"}, "person:example": {"track:life"}, "work": {"track:work"}}[id]
		entries = append(entries, memrecall.NewRecallEntry(id, id, id, "world", tags, nil, "example", 800, len(entries)))
	}
	for _, tc := range []struct {
		args, project, first string
		resolve              bool
	}{
		{`{"scope":{"personal":true}}`, "", "portrait:overview", true},
		{`{"channel":"auto","scope":{"personal":true,"project":["","global"]}}`, "", "portrait:overview", true},
		{`{"channel":"work"}`, "", "work", true},
		{`{"channel":"portrait"}`, "", "portrait:overview", false},
		{`{"channel":"life"}`, "", "fact", false},
		{`{"channel":"people"}`, "", "person:example", false},
		{`{"channel":"all"}`, "", "portrait:overview", false},
		{`{"channel":"all","project":"demo"}`, "demo", "portrait:overview", true},
		{`{"scope":{"personal":true,"project":["","global"," Project:ALPHA ","beta"]}}`, "alpha", "work", true},
	} {
		r := newRig()
		_, err := r.c.Tool(t.Context(), "box", "conv-main", "decisions_query", json.RawMessage(tc.args))
		if err != nil || r.host.project != tc.project {
			t.Fatalf("%s: %q %v", tc.args, r.host.project, err)
		}
		called := false
		slug, name := ResolveRecallProject(t.Context(), "box", "conv-main", r.host.project, r.host.query, func(_ context.Context, _, _, project, _ string) (string, string) { called = true; return project, "" })
		got := r.host.query.Select(false, entries, slug, name, nil, "", 3072, nil)
		if called != tc.resolve || len(got) == 0 || got[0].ID() != tc.first {
			t.Fatalf("%s resolved=%v got=%v", tc.args, called, got)
		}
	}
	for _, args := range []string{`{"channel":"invalid"}`, `{"channel":"life","project":"alpha"}`, `{"channel":"people","scope":{"project":["alpha"]}}`, `{"channel":"portrait","project":"alpha"}`} {
		r := newRig()
		if _, err := r.c.Tool(t.Context(), "box", "conv-main", "decisions_query", json.RawMessage(args)); err == nil || strings.Contains(strings.Join(r.host.calls, " "), "ListEntries") {
			t.Fatalf("did not reject before reading: %s", args)
		}
	}
}

func TestDecisionsQuerySceneFilters(t *testing.T) {
	r := newRig()
	call := func(raw string) error {
		_, err := r.c.Tool(t.Context(), "box", "session", "decisions_query", json.RawMessage(raw))
		return err
	}
	if err := call(`{"domain":"work","project":"demo","layers":["stance","domain_principle"]}`); err != nil || r.host.query.Domain() != "work" || r.host.project != "demo" || !slices.Equal(r.host.query.Layers(), []string{"stance", "domain_principle"}) {
		t.Fatal(err, r.host.query)
	}
	for _, raw := range []string{`{"domain":"unknown"}`, `{"layers":["unknown"]}`, `{"space":"another"}`} {
		if call(raw) == nil {
			t.Fatal(raw)
		}
	}
}

func TestDecisionEntriesPreserveQuoteAndBudget(t *testing.T) {
	entries := []proto.AssistantEntry{
		{ID: "first", Text: "Keep both"},
		{ID: "repeat", Text: "keep both"},
		{ID: "large", Text: strings.Repeat("x", 100)},
		{ID: "latest", Text: "Approve", Quote: "Green only", At: appendedAt, Source: proto.AssistantEntrySource{Session: "main", Machine: "server"}},
	}
	const latest = `Approve (quote: "Green only")`
	want := []prompts.RecoveryEntry{
		{Text: latest, Source: "entry/latest trust= server/main at=2026-01-02T03:04:05Z"},
		{Text: "keep both", Source: "entry/repeat trust="},
	}
	for _, tc := range []struct {
		budget, limit int
		expected      []prompts.RecoveryEntry
	}{
		{len(latest) + len("keep both"), 3, want},
		{len(latest) + len("keep both") - 1, 3, want[:1]},
		{200, 1, want[:1]},
		{200, 4, []prompts.RecoveryEntry{want[0], {Text: entries[2].Text, Source: "entry/large trust="}, want[1]}},
	} {
		if got := DecisionEntries(entries, tc.budget, tc.limit, strings.ToLower); !reflect.DeepEqual(got, tc.expected) {
			t.Errorf("budget=%d limit=%d: got %+v, want %+v", tc.budget, tc.limit, got, tc.expected)
		}
	}
}
