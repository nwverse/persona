package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// memUtterances is owner_utterances in memory, answering as the SQL does (db/owner_utterances.go), beside the test
// service's other in-memory tables.
type memUtterances struct {
	*memStore
	mu   sync.Mutex
	rows []db.OwnerUtteranceRow
	next int64
}

func (m *memUtterances) PutOwnerUtterance(_ context.Context, r db.OwnerUtteranceRow) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, x := range m.rows {
		if x.MachineID == r.MachineID && x.SessionID == r.SessionID && x.ItemID == r.ItemID {
			return false, nil
		}
	}
	m.next++
	r.ID, r.TriageState = m.next, db.UtteranceStatePending
	m.rows = append(m.rows, r)
	return true, nil
}

func (m *memUtterances) OwnerUtterances(_ context.Context, q db.OwnerUtteranceQuery) ([]db.OwnerUtteranceRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.OwnerUtteranceRow
	for _, r := range m.rows {
		after := q.AfterID == 0 || r.At.After(q.AfterAt) || r.At.Equal(q.AfterAt) && r.ID > q.AfterID
		if !r.At.Before(q.Since) && r.At.Before(q.Until) && after &&
			(len(q.Sources) == 0 || slices.Contains(q.Sources, r.Source)) && (len(q.States) == 0 || slices.Contains(q.States, r.TriageState)) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b db.OwnerUtteranceRow) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID)) })
	return out[:min(len(out), q.Limit)], nil
}

func (m *memUtterances) SortOwnerUtterance(_ context.Context, t db.OwnerUtteranceTriage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, r := range m.rows {
		if r.ID != t.ID {
			continue
		}
		if r.Corrected != "" {
			return db.ErrUtteranceCorrected
		}
		m.rows[i].TriageState, m.rows[i].Triage, m.rows[i].TriageReason, m.rows[i].TriageModel = t.State, t.Triage, t.Reason, t.Model
		m.rows[i].TriagePromptVersion, m.rows[i].TriagedAt = t.PromptVersion, t.At
		return nil
	}
	return db.ErrUtteranceMissing
}

func (m *memUtterances) PruneOwnerUtterances(_ context.Context, before time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = slices.DeleteFunc(m.rows, func(r db.OwnerUtteranceRow) bool { return r.At.Before(before) })
	return nil
}

func (m *memUtterances) all() []db.OwnerUtteranceRow {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.rows)
}

// newUtteranceService is a test service whose database keeps the queue in memory.
func newUtteranceService(t *testing.T, f *fakeHub) (*Service, *memUtterances) {
	t.Helper()
	st := &memUtterances{memStore: &memStore{}}
	return withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})), st
}

// The owner's lines of a Persona conversation join the queue as the chat search index reads them, by the index's own
// rule and the weekly review's: never a relay, a notice, a message Persona injected, a command, a reply, an old line,
// a health conversation or an Agent's session; once each, whatever reads them again; secrets masked.
func TestOwnerConversationLinesJoinTheQueue(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	f := newFakeHub().withMachine()
	f.settings = &Settings{MachineID: "server", Main: "main"}
	f.setSessions("server",
		proto.Session{SessionID: "main", Title: "Main", Assistant: true, Rev: 1, UpdatedAt: now},
		proto.Session{SessionID: "body", Title: "Sleep", Assistant: true, Space: SpaceHealth, Rev: 1, UpdatedAt: now},
		proto.Session{SessionID: "agent", Title: "An agent's session", Rev: 1, UpdatedAt: now})
	line := func(seq int, role, text string, extra ...func(*proto.Item)) proto.Item {
		it := proto.Item{ID: "i" + string(rune('0'+seq)), Seq: seq, Role: role, Kind: proto.KindText, Text: text,
			TS: now.Add(time.Duration(seq-20) * time.Minute)}
		for _, e := range extra {
			e(&it)
		}
		return it
	}
	notice := prompts.MessageSourceText("The task is done.", &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"})
	relay := prompts.RenderRelay(prompts.Relay{FromID: "c1", FromTitle: "Research", Tool: "conversation_send", Hop: 1, MaxHops: 4, Text: "Read the result."})
	feed := &chatFeed{items: map[string][]proto.Item{
		"main": {
			line(1, "user", "Book the dentist for Friday.", func(it *proto.Item) { it.ClientMsgID = "c-1" }),
			line(2, "assistant", "Booked for Friday at nine."),
			line(3, "user", notice),
			line(4, "user", relay),
			line(5, "user", "Supervise it", func(it *proto.Item) {
				it.Injected = &proto.Injected{Kind: proto.InjectedSystem, State: "supervise", Line: "check"}
			}),
			line(6, "user", "/compact"),
			line(7, "user", "Old words.", func(it *proto.Item) { it.TS = now.Add(-40 * 24 * time.Hour) }),
			line(8, "user", "The deploy key is token=abcd1234efgh5678, use it."),
		},
		"body":  {line(1, "user", "I slept badly.")},
		"agent": {line(1, "user", "An agent's own line.")},
	}, history: map[string]string{}}
	s, st := newUtteranceService(t, f)
	s.search.fetch, s.search.store = feed.fetch, newMemSearch()

	s.searchSweep(context.Background())
	s.waitWorkEvents()
	rows := st.all()
	slices.SortFunc(rows, func(a, b db.OwnerUtteranceRow) int { return strings.Compare(a.ItemID, b.ItemID) })
	if len(rows) != 2 {
		t.Fatalf("the queue holds %d lines, want the owner's two: %+v", len(rows), rows)
	}
	book, key := rows[0], rows[1]
	if book.ItemID != "i1" || book.MachineID != "server" || book.SessionID != "main" || book.Text != "Book the dentist for Friday." ||
		book.Channel != db.UtteranceChannelPersona || book.Source != db.UtteranceSourceOwnerApp || !book.At.Equal(now.Add(-19*time.Minute)) ||
		book.ConversationTitle != conversationName(proto.Session{SessionID: "main"}, "main") {
		t.Fatalf("the owner's line: %+v", book)
	}
	var evidence map[string]any
	if err := json.Unmarshal(book.Evidence, &evidence); err != nil || evidence["rule"] != "chat_search_index" || evidence["client_msg_id"] != "c-1" {
		t.Fatalf("its evidence: %s", book.Evidence)
	}
	if key.ItemID != "i8" || strings.Contains(key.Text, "abcd1234efgh5678") || !strings.Contains(key.Text, "[REDACTED]") {
		t.Fatalf("a line with a secret was kept as %q", key.Text)
	}

	// Read again from the start (a reindex, a rewritten transcript): no line twice.
	s.noteOwnerConversationLines(context.Background(), proto.Session{MachineID: "server", SessionID: "main"},
		mustSearchRows(feed.items["main"]), feed.items["main"], now)
	s.waitWorkEvents()
	if got := st.all(); len(got) != 2 {
		t.Fatalf("read again, the queue holds %d lines", len(got))
	}
}

func mustSearchRows(items []proto.Item) []db.SearchItemRow {
	rows, _ := searchRows(items)
	return rows
}

// A message the owner's app sent an Agent joins the queue as noteOwnerAgentInput records it, named by its client
// message id (else the hub's time), with the Agent's tab, directory and title; another route's, a command, or a send
// to a health-space session does not.
func TestOwnerAppSendsJoinTheQueue(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setSessions("mbp",
		proto.Session{MachineID: "mbp", SessionID: "a-1", Title: "Fix the login", Cwd: "/work/app", SpaceKind: "herdr", TabID: "t1", SlotID: "t1", SlotName: "fix-login"},
		proto.Session{MachineID: "mbp", SessionID: "a-health", Title: "Sleep notes", Space: SpaceHealth})
	s, st := newUtteranceService(t, f)
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	ref := SessionRef{MachineID: "mbp", SessionID: "a-1"}

	s.noteOwnerAgentInput(ref, "Make the sign-in button obvious.", assistantwire.OwnerInputApp, "c-9", at)
	s.noteOwnerAgentInput(ref, "Make the sign-in button obvious.", assistantwire.OwnerInputApp, "c-9", at) // the same send again
	s.noteOwnerAgentInput(ref, "No id on this one.", assistantwire.OwnerInputApp, "", at.Add(time.Minute))
	s.noteOwnerAgentInput(ref, "Another Agent wrote this.", assistantwire.InputAgentMessage, "c-10", at)
	s.noteOwnerAgentInput(ref, "/compact", assistantwire.OwnerInputApp, "c-11", at)
	s.noteOwnerAgentInput(SessionRef{MachineID: "mbp", SessionID: "a-health"}, "Note my sleep.", assistantwire.OwnerInputApp, "c-12", at)
	s.waitWorkEvents()

	rows := st.all()
	slices.SortFunc(rows, func(a, b db.OwnerUtteranceRow) int { return a.At.Compare(b.At) })
	if len(rows) != 2 {
		t.Fatalf("the queue holds %d lines, want 2: %+v", len(rows), rows)
	}
	first, second := rows[0], rows[1]
	if first.ItemID != "c-9" || first.SessionID != "a-1" || first.TabTitle != "fix-login" || first.Directory != "/work/app" ||
		first.ConversationTitle != "Fix the login" || !first.At.Equal(at) || first.Source != db.UtteranceSourceOwnerApp {
		t.Fatalf("the app send: %+v", first)
	}
	var evidence map[string]any
	if err := json.Unmarshal(first.Evidence, &evidence); err != nil || evidence["rule"] != "owner_input" || evidence["route"] != "app" ||
		evidence["principal"] != "full_device" || evidence["client_msg_id"] != "c-9" {
		t.Fatalf("its evidence: %s", first.Evidence)
	}
	if second.ItemID != "at:"+at.Add(time.Minute).Format(time.RFC3339Nano) || second.Text != "No id on this one." {
		t.Fatalf("a send without a client message id: %+v", second)
	}

	// The work event keeps the client message id, so the backfill names the send the same way.
	var ids []string
	for _, e := range ownerInputEvents(s) {
		ids = append(ids, ownerAgentInputClientMsgIDOf(e.Detail))
	}
	if !slices.Contains(ids, "c-9") || !slices.Contains(ids, "") {
		t.Fatalf("the events' client message ids: %q", ids)
	}
}

// What looks like a secret is masked; a line with nothing to mask is kept exactly as written (full-width punctuation
// included), and a long one is clipped.
func TestOwnerUtteranceTextMasksSecrets(t *testing.T) {
	for _, c := range []struct{ in, gone string }{
		{"Use sk-abcdefghijklmnopqrstuvwxyz123456 for the call", "sk-abcdefghijklmnopqrstuvwxyz123456"},
		{"Authorization: Bearer abc.def.ghi please", "abc.def.ghi"},
		{"password=hunter2hunter2 on the box", "hunter2hunter2"},
	} {
		got, ok := ownerUtteranceText(c.in)
		if !ok || strings.Contains(got, c.gone) || !strings.Contains(got, "REDACTED") {
			t.Errorf("%q kept as %q", c.in, got)
		}
	}
	plain := "订一下周五的牙医（上午），好吗？"
	if got, ok := ownerUtteranceText(plain); !ok || got != plain {
		t.Fatalf("a plain line came back as %q", got)
	}
	if got, ok := ownerUtteranceText(strings.Repeat("字", ownerUtteranceTextMax+50)); !ok || len([]rune(got)) != ownerUtteranceTextMax {
		t.Fatalf("a long line kept %d characters", len([]rune(got)))
	}
	if _, ok := ownerUtteranceText(" \n "); ok {
		t.Fatal("a blank line was kept")
	}
}

// The port reads a fixed window page by page, filters it, and records a triage, refusing one over the owner's
// correction and one for a line it does not have.
func TestOwnerUtterancePortPagesAndSorts(t *testing.T) {
	s, st := newUtteranceService(t, newFakeHub().withMachine())
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for i, src := range []string{db.UtteranceSourceOwnerApp, db.UtteranceSourceOwnerApp, db.UtteranceSourceOwnerTyped} {
		if _, err := st.PutOwnerUtterance(context.Background(), db.OwnerUtteranceRow{At: at.Add(time.Duration(i) * time.Minute),
			Channel: db.UtteranceChannelPersona, MachineID: "hub", SessionID: "main", ItemID: string(rune('a' + i)), Text: "words",
			Source: src, Evidence: json.RawMessage(`{"rule":"chat_search_index"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	port := s.modulePorts().OwnerUtterances
	ctx := context.Background()
	window := modapi.OwnerUtteranceQuery{Since: at, Until: at.Add(time.Hour), Limit: 2}
	first, err := port.OwnerUtterances(ctx, window)
	if err != nil || len(first.Utterances) != 2 || first.Next == "" || first.Utterances[0].Item != "a" ||
		first.Utterances[0].Evidence.Rule != modapi.OwnerUtteranceRuleChatSearch {
		t.Fatalf("the first page: %+v, %v", first, err)
	}
	window.After = first.Next
	second, err := port.OwnerUtterances(ctx, window)
	if err != nil || len(second.Utterances) != 1 || second.Next != "" || second.Utterances[0].Item != "c" {
		t.Fatalf("the second page: %+v, %v", second, err)
	}
	typed, err := port.OwnerUtterances(ctx, modapi.OwnerUtteranceQuery{Since: at, Until: at.Add(time.Hour),
		Sources: []modapi.OwnerUtteranceSource{modapi.OwnerUtteranceSourceOwnerTyped}})
	if err != nil || len(typed.Utterances) != 1 || typed.Utterances[0].Item != "c" {
		t.Fatalf("the typed lines: %+v, %v", typed, err)
	}
	for name, q := range map[string]modapi.OwnerUtteranceQuery{
		"no window":   {},
		"a bad page":  {Since: at, Until: at.Add(time.Hour), After: "nonsense"},
		"a big limit": {Since: at, Until: at.Add(time.Hour), Limit: 1000},
	} {
		if _, err := port.OwnerUtterances(ctx, q); !errors.Is(err, modapi.ErrOwnerUtteranceInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}

	id := first.Utterances[0].ID
	if err := port.SortOwnerUtterance(ctx, modapi.OwnerUtteranceSort{ID: id, Verdict: modapi.OwnerUtteranceVerdictTask, Task: "t1",
		Reason: "the dentist task", Model: "triage-model", PromptVersion: 1}); err != nil {
		t.Fatal(err)
	}
	sorted, err := port.OwnerUtterances(ctx, modapi.OwnerUtteranceQuery{Since: at, Until: at.Add(time.Hour),
		States: []modapi.OwnerUtteranceState{modapi.OwnerUtteranceStateSorted}})
	if err != nil || len(sorted.Utterances) != 1 || sorted.Utterances[0].Verdict != modapi.OwnerUtteranceVerdictTask ||
		sorted.Utterances[0].Task != "t1" || sorted.Utterances[0].TriagedAt.IsZero() {
		t.Fatalf("the sorted line: %+v, %v", sorted, err)
	}
	if err := port.SortOwnerUtterance(ctx, modapi.OwnerUtteranceSort{ID: "999", Verdict: modapi.OwnerUtteranceVerdictUnsure,
		Reason: "x", Model: "m", PromptVersion: 1}); !errors.Is(err, modapi.ErrOwnerUtteranceMissing) {
		t.Fatalf("sorting an unknown line: %v", err)
	}
	st.mu.Lock()
	st.rows[0].Corrected = "not_task"
	st.mu.Unlock()
	if err := port.SortOwnerUtterance(ctx, modapi.OwnerUtteranceSort{ID: id, Verdict: modapi.OwnerUtteranceVerdictUnsure,
		Reason: "x", Model: "m", PromptVersion: 1}); !errors.Is(err, modapi.ErrOwnerUtteranceCorrected) {
		t.Fatalf("sorting over the owner's correction: %v", err)
	}
}

// backfillMem is what the backfill reads and writes, in memory.
type backfillMem struct {
	memUtterances
	lines  []db.SearchHitRow
	events []db.WorkEvent
}

func (b *backfillMem) SearchUserItemsBetween(_ context.Context, from, to time.Time, limit int) ([]db.SearchHitRow, error) {
	var out []db.SearchHitRow
	for _, l := range b.lines {
		if !l.TS.Before(from) && l.TS.Before(to) && len(out) < limit {
			out = append(out, l)
		}
	}
	return out, nil
}

func (b *backfillMem) OwnerInputEventsBetween(_ context.Context, kind string, from, to time.Time) ([]db.WorkEvent, error) {
	var out []db.WorkEvent
	for _, e := range b.events {
		if e.Kind == kind && !e.At.Before(from) && e.At.Before(to) {
			out = append(out, e)
		}
	}
	return out, nil
}

// The backfill keeps a window's lines as the writers at arrival would, from the search index and the owner-input
// record; a dry run writes nothing and only counts, and a second run finds every line already there.
func TestOwnerUtterancesBackfill(t *testing.T) {
	since := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	in := since.Add(48 * time.Hour)
	st := &backfillMem{
		lines: []db.SearchHitRow{
			{MachineID: "hub", SessionID: "main", ItemID: "i1", Role: "user", TS: in, Body: "Book the dentist."},
			{MachineID: "hub", SessionID: "main", ItemID: "i2", Role: "user", TS: in.Add(time.Minute), Body: "/compact"},
			{MachineID: "hub", SessionID: "main", ItemID: "i3", Role: "user", Body: "No time on this one."},
			{MachineID: "hub", SessionID: "main", ItemID: "i4", Role: "user", TS: until, Body: "After the window."},
		},
		events: []db.WorkEvent{
			{At: in, MachineID: "mbp", SessionID: "a-1", Kind: ownerAgentInputEvent, Detail: map[string]any{"text": "Ship it.", "client_msg_id": "c-1"}},
			{At: in.Add(time.Hour), MachineID: "mbp", SessionID: "a-1", Kind: ownerAgentInputEvent, Detail: map[string]any{"text": "Before the queue."}},
			{At: in, MachineID: "mbp", SessionID: "a-1", Kind: "triaged", Detail: map[string]any{"line": "done"}},
		},
	}
	st.memStore = &memStore{}
	ctx := context.Background()

	var out bytes.Buffer
	if err := ownerUtterancesBackfill(ctx, st, since, until, true, 2, &out); err != nil {
		t.Fatal(err)
	}
	if len(st.all()) != 0 {
		t.Fatal("a dry run wrote lines")
	}
	text := out.String()
	// read, kept, left out, same place, stored, already there
	if got := reportRow(text, "chat_search_index"); !slices.Equal(got, []string{"3", "1", "2", "0", "-", "-"}) {
		t.Fatalf("the index's row %q:\n%s", got, text)
	}
	if got := reportRow(text, "owner_input"); !slices.Equal(got, []string{"2", "2", "0", "0", "-", "-"}) {
		t.Fatalf("the record's row %q:\n%s", got, text)
	}
	for _, want := range []string{"dry run", "sample: 2 of 3", "Book the dentist.", "item c-1"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the dry run's report lacks %q:\n%s", want, text)
		}
	}

	out.Reset()
	if err := ownerUtterancesBackfill(ctx, st, since, until, false, 0, &out); err != nil {
		t.Fatal(err)
	}
	rows := st.all()
	if len(rows) != 3 {
		t.Fatalf("the backfill stored %d lines, want 3:\n%s", len(rows), out.String())
	}
	for _, r := range rows {
		var evidence map[string]any
		if err := json.Unmarshal(r.Evidence, &evidence); err != nil || evidence["backfill"] != true {
			t.Fatalf("a backfilled line's evidence: %s", r.Evidence)
		}
	}
	if !slices.ContainsFunc(rows, func(r db.OwnerUtteranceRow) bool { return r.ItemID == "c-1" }) ||
		!slices.ContainsFunc(rows, func(r db.OwnerUtteranceRow) bool { return r.ItemID == "at:"+in.Add(time.Hour).Format(time.RFC3339Nano) }) {
		t.Fatalf("the sends were not named as the writer at arrival names them: %+v", rows)
	}
	out.Reset()
	if err := ownerUtterancesBackfill(ctx, st, since, until, false, 0, &out); err != nil {
		t.Fatal(err)
	}
	if got := reportRow(out.String(), "total"); len(st.all()) != 3 || !slices.Equal(got, []string{"5", "3", "2", "0", "0", "3"}) {
		t.Fatalf("a second run (%q):\n%s", got, out.String())
	}
}

// reportRow is the counts of the backfill report's row for rule (or "total").
func reportRow(report, rule string) []string {
	for _, line := range strings.Split(report, "\n") {
		f := strings.Fields(line)
		if len(f) >= 7 && f[0] == "total" && rule == "total" {
			return f[1:]
		}
		if len(f) >= 9 && f[2] == rule {
			return f[3:]
		}
	}
	return nil
}
