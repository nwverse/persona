package kb

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPersonNoopWritePreservesMtimeAndMutationVersion(t *testing.T) {
	e := testEngine(t, nil)
	st := e.Store
	var mu sync.Mutex
	var changes []Change
	e.Changed = func(ch Change) {
		mu.Lock()
		changes = append(changes, ch)
		mu.Unlock()
	}
	e.ObserveChanges()

	pid := "example-noop-person"
	baseAt := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	if err := st.PutPerson(&Person{
		ID:       pid,
		Source:   "chatapp",
		SourceID: "u-noop",
		Name:     "Example Contact",
		Note:     "Coordinates release checklists",
		LastSeen: baseAt,
		Tagging: Tagging{
			Importance: "P2",
			Relevance:  45,
			Tags:       []string{"release"},
			TaggedAt:   baseAt,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.putProfile(pid, "ext:profile-sync", sampleProfile("Maintains deployment calendar"), baseAt); err != nil {
		t.Fatal(err)
	}
	e.WritePersonSummary(pid)
	if err := ageFiles(st.Dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	if stats := updateIndex(t, e); stats.Read == 0 {
		t.Fatalf("initial index read 0 files: %+v", stats)
	}

	metaPath := st.path(KindPerson, pid, "meta.json")
	sumPath := st.path(KindPerson, pid, "summary.md")
	profPath := st.path(KindPerson, pid, profilesFile)
	metaBefore := statFile(metaPath)
	sumBefore := statFile(sumPath)
	profBefore := statFile(profPath)
	verBefore := st.MutationVersion()
	mu.Lock()
	changes = nil
	mu.Unlock()

	// Exact same person metadata, summary, and profile must not rewrite files or advance MutationVersion.
	existing, ok := st.Person(pid)
	if !ok {
		t.Fatal("person missing")
	}
	if err := st.PutPerson(existing); err != nil {
		t.Fatal(err)
	}
	e.WritePersonSummary(pid)
	if _, err := st.putProfile(pid, "ext:profile-sync", sampleProfile("Maintains deployment calendar"), baseAt.Add(6*time.Hour)); err != nil {
		t.Fatal(err)
	}

	if got := statFile(metaPath); got != metaBefore {
		t.Errorf("unchanged PutPerson rewrote meta.json: before=%+v after=%+v", metaBefore, got)
	}
	if got := statFile(sumPath); got != sumBefore {
		t.Errorf("unchanged WritePersonSummary rewrote summary.md: before=%+v after=%+v", sumBefore, got)
	}
	if got := statFile(profPath); got != profBefore {
		t.Errorf("unchanged putProfile rewrote profiles.json: before=%+v after=%+v", profBefore, got)
	}
	if got := st.MutationVersion(); got != verBefore {
		t.Errorf("no-op person writes bumped MutationVersion: before=%d after=%d", verBefore, got)
	}
	mu.Lock()
	gotChanges := append([]Change(nil), changes...)
	mu.Unlock()
	if len(gotChanges) != 0 {
		t.Errorf("no-op person writes emitted changes: %+v", gotChanges)
	}
	if stats := updateIndex(t, e); stats.Read != 0 || stats.Waiting != 0 {
		t.Errorf("no-op person writes created index work: %+v", stats)
	}

	// A real profile change must write, advance MutationVersion, and update summary.md.
	if _, err := st.putProfile(pid, "ext:profile-sync", sampleProfile("Owns quarterly release calendar"), baseAt.Add(7*time.Hour)); err != nil {
		t.Fatal(err)
	}
	e.WritePersonSummary(pid)
	if st.MutationVersion() <= verBefore {
		t.Errorf("real profile update did not advance MutationVersion: before=%d after=%d", verBefore, st.MutationVersion())
	}
	if !strings.Contains(st.Summary(KindPerson, pid), "Owns quarterly release calendar") {
		t.Fatalf("summary.md did not reflect real profile update: %s", st.Summary(KindPerson, pid))
	}
}

func TestPersonTimestampOnlyRefreshDecoupled(t *testing.T) {
	e := testEngine(t, nil)
	st := e.Store
	var mu sync.Mutex
	var changes []Change
	e.Changed = func(ch Change) {
		mu.Lock()
		changes = append(changes, ch)
		mu.Unlock()
	}
	e.ObserveChanges()

	pid := PersonID("chatapp", "u-ts")
	baseAt := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	chat := &Chat{
		ID:       ChatID("chatapp", "grp-ts"),
		Source:   "chatapp",
		SourceID: "grp-ts",
		Kind:     "group",
		Name:     "Operations Group",
		Created:  baseAt,
		LastAt:   baseAt,
	}
	if err := st.PutChat(chat); err != nil {
		t.Fatal(err)
	}
	if err := st.PutPerson(&Person{
		ID:       pid,
		Source:   "chatapp",
		SourceID: "u-ts",
		Name:     "Example Operator",
		Chats:    []string{chat.ID},
		LastSeen: baseAt,
		Tagging: Tagging{
			Importance: "P2",
			Relevance:  42,
			TaggedAt:   baseAt,
		},
	}); err != nil {
		t.Fatal(err)
	}
	e.WritePersonSummary(pid)
	if err := ageFiles(st.Dir, time.Hour); err != nil {
		t.Fatal(err)
	}

	metaPath := st.path(KindPerson, pid, "meta.json")
	sumPath := st.path(KindPerson, pid, "summary.md")
	metaBefore := statFile(metaPath)
	sumBefore := statFile(sumPath)
	verBefore := st.MutationVersion()
	mu.Lock()
	changes = nil
	mu.Unlock()

	// Storage-layer timestamp-only refresh (newer TaggedAt and sub-24h LastSeen) must not rewrite meta.json.
	_, written, err := st.updatePerson(pid, false, nil, func(p *Person) bool {
		p.TaggedAt = baseAt.Add(3 * time.Hour)
		p.LastSeen = baseAt.Add(12 * time.Hour)
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	if written {
		t.Fatal("timestamp-only updatePerson reported written=true")
	}
	if got := statFile(metaPath); got != metaBefore {
		t.Errorf("timestamp-only refresh rewrote meta.json: before=%+v after=%+v", metaBefore, got)
	}
	if got := st.MutationVersion(); got != verBefore {
		t.Errorf("timestamp-only refresh bumped MutationVersion: before=%d after=%d", verBefore, got)
	}

	// notePerson within 24h with unchanged name and chat must not rewrite meta.json or summary.md.
	e.notePerson(chat, "chatapp", SourceMessage{
		ID:         "m-2",
		At:         baseAt.Add(2 * time.Hour),
		SenderID:   "u-ts",
		SenderName: "Example Operator",
		Text:       "Status update",
	})
	if got := statFile(metaPath); got != metaBefore {
		t.Errorf("sub-24h notePerson rewrote meta.json: before=%+v after=%+v", metaBefore, got)
	}
	if got := statFile(sumPath); got != sumBefore {
		t.Errorf("sub-24h notePerson rewrote summary.md: before=%+v after=%+v", sumBefore, got)
	}
	if got := st.MutationVersion(); got != verBefore {
		t.Errorf("sub-24h notePerson bumped MutationVersion: before=%d after=%d", verBefore, got)
	}
	mu.Lock()
	if len(changes) != 0 {
		t.Errorf("sub-24h timestamp churn emitted changes: %+v", changes)
	}
	mu.Unlock()

	// Real content update with newer timestamps must write, carry fresh timestamps, bump MutationVersion, and invalidate caches.
	realAt := baseAt.Add(4 * time.Hour)
	_, written, err = st.updatePerson(pid, false, nil, func(p *Person) bool {
		p.Note = "Leads incident triage"
		p.TaggedAt = realAt
		p.LastSeen = realAt
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	if !written {
		t.Fatal("real content update reported written=false")
	}
	if st.MutationVersion() <= verBefore {
		t.Errorf("real content update did not bump MutationVersion: before=%d after=%d", verBefore, st.MutationVersion())
	}
	gotPerson, ok := st.Person(pid)
	if !ok || gotPerson.Note != "Leads incident triage" || !gotPerson.TaggedAt.Equal(realAt) || !gotPerson.LastSeen.Equal(realAt) {
		t.Fatalf("real content update did not persist note and fresh timestamps: %+v", gotPerson)
	}

	// Once LastSeen crosses the 24h threshold, notePerson persists the refreshed LastSeen.
	verAfterNote := st.MutationVersion()
	nextDay := realAt.Add(personLastSeenRefreshInterval + time.Minute)
	e.notePerson(chat, "chatapp", SourceMessage{
		ID:         "m-3",
		At:         nextDay,
		SenderID:   "u-ts",
		SenderName: "Example Operator",
		Text:       "Next day update",
	})
	if st.MutationVersion() <= verAfterNote {
		t.Errorf("24h LastSeen refresh did not bump MutationVersion: before=%d after=%d", verAfterNote, st.MutationVersion())
	}
	gotPerson, _ = st.Person(pid)
	if !gotPerson.LastSeen.Equal(nextDay) {
		t.Fatalf("24h LastSeen refresh was not persisted: got=%v want=%v", gotPerson.LastSeen, nextDay)
	}

	// A real name change via notePerson refreshes summary.md immediately.
	e.notePerson(chat, "chatapp", SourceMessage{
		ID:         "m-4",
		At:         nextDay.Add(10 * time.Minute),
		SenderID:   "u-ts",
		SenderName: "Example Operator Renamed",
		Text:       "Renamed sender",
	})
	if !strings.Contains(st.Summary(KindPerson, pid), "# Example Operator Renamed") {
		t.Fatalf("summary.md did not reflect renamed sender: %s", st.Summary(KindPerson, pid))
	}
}

func TestCompressGroupDerivedScoreDeadbandAndRealUpdates(t *testing.T) {
	model := &scriptModel{replies: []string{
		`{"summary":"Release sync","one_line":"Kickoff","importance":"P2","relevance":60,"tags":["release"]}`,
		`{"summary":"Release sync day 2","one_line":"Minor follow-up","importance":"P2","relevance":64,"tags":["release"]}`,
		`{"summary":"Release sync day 3","one_line":"Low-priority chatter","importance":"P3","relevance":15,"tags":["archive"]}`,
		`{"summary":"Release sync day 4","one_line":"New note","importance":"P3","relevance":15,"tags":["archive"],"people":[{"name":"Steady Member","note":"Coordinates QA signoff"}]}`,
		`{"summary":"Release sync day 5","one_line":"Same note repeated","importance":"P3","relevance":15,"tags":["archive"],"people":[{"name":"Steady Member","note":"Coordinates QA signoff"}]}`,
	}}
	e := testEngine(t, model)
	st := e.Store
	var mu sync.Mutex
	var personChanges []Change
	e.Changed = func(ch Change) {
		if ch.Kind == KindPerson {
			mu.Lock()
			personChanges = append(personChanges, ch)
			mu.Unlock()
		}
	}
	e.ObserveChanges()

	at := time.Now().UTC().Add(-2 * time.Hour)
	pid := "chatapp-u-steady"
	group := &Chat{
		ID:       "chatapp-grp-steady",
		Source:   "chatapp",
		SourceID: "grp-steady",
		Kind:     "group",
		Name:     "Release Group",
		Mine:     true,
		People:   []string{pid},
		Created:  at,
		LastAt:   at,
		Pending:  1,
	}
	if err := st.PutChat(group); err != nil {
		t.Fatal(err)
	}
	if err := st.PutPerson(&Person{ID: pid, Source: "chatapp", SourceID: "u-steady", Name: "Steady Member", Chats: []string{group.ID}, LastSeen: at}); err != nil {
		t.Fatal(err)
	}

	appendMsg := func(offset time.Duration, text string) {
		t.Helper()
		ts := at.Add(offset)
		if err := st.AppendMessages(group, []Line{{At: ts, Sender: "Steady Member", Text: text}}); err != nil {
			t.Fatal(err)
		}
		cur, _ := st.Chat(group.ID)
		cur.Pending++
		cur.LastAt = ts
		if err := st.PutChat(cur); err != nil {
			t.Fatal(err)
		}
		*group = *cur
	}

	// Pass 1: initial compression derives score (P2 / 47) and creates summary.md.
	appendMsg(time.Minute, "Initial release planning")
	if err := e.Compress(context.Background(), group); err != nil {
		t.Fatal(err)
	}
	p1, ok := st.Person(pid)
	if !ok || p1.Importance != "P2" || p1.Relevance != 47 || p1.TaggedAt.IsZero() {
		t.Fatalf("pass 1 unexpected derived person: %+v", p1)
	}
	if err := ageFiles(st.Dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	_ = updateIndex(t, e)

	metaPath := st.path(KindPerson, pid, "meta.json")
	sumPath := st.path(KindPerson, pid, "summary.md")
	metaBefore := statFile(metaPath)
	sumBefore := statFile(sumPath)
	mu.Lock()
	personChanges = nil
	mu.Unlock()

	// Pass 2: small same-tier relevance jitter (60 -> 64 => derived 47 -> 50, delta 3 < 10) must not rewrite person files.
	appendMsg(2*time.Minute, "Small status note")
	if err := e.Compress(context.Background(), group); err != nil {
		t.Fatal(err)
	}
	if got := statFile(metaPath); got != metaBefore {
		t.Errorf("small jitter rewrote person meta.json: before=%+v after=%+v", metaBefore, got)
	}
	if got := statFile(sumPath); got != sumBefore {
		t.Errorf("small jitter rewrote person summary.md: before=%+v after=%+v", sumBefore, got)
	}
	mu.Lock()
	if len(personChanges) != 0 {
		t.Errorf("small jitter emitted person changes: %+v", personChanges)
	}
	mu.Unlock()

	// Pass 3: material tier and relevance drop (P2/47 -> P3/18) must rewrite both meta.json and summary.md.
	appendMsg(3*time.Minute, "Group archived to low priority")
	if err := e.Compress(context.Background(), group); err != nil {
		t.Fatal(err)
	}
	p3, _ := st.Person(pid)
	if p3.Importance != "P3" || p3.Relevance != 18 {
		t.Fatalf("material drop did not update derived score: %+v", p3)
	}
	if !strings.Contains(st.Summary(KindPerson, pid), "P3") || !strings.Contains(st.Summary(KindPerson, pid), "18") {
		t.Fatalf("summary.md did not reflect material score drop: %s", st.Summary(KindPerson, pid))
	}

	// Pass 4: new person note writes meta.json and summary.md.
	appendMsg(4*time.Minute, "QA signoff ownership confirmed")
	if err := e.Compress(context.Background(), group); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.Summary(KindPerson, pid), "Coordinates QA signoff") {
		t.Fatalf("summary.md missing extracted person note: %s", st.Summary(KindPerson, pid))
	}

	// Pass 5: repeating the exact same note and score must not rewrite meta.json or summary.md.
	if err := ageFiles(st.Dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	metaBefore = statFile(metaPath)
	sumBefore = statFile(sumPath)
	mu.Lock()
	personChanges = nil
	mu.Unlock()

	appendMsg(5*time.Minute, "Routine repeat check-in")
	if err := e.Compress(context.Background(), group); err != nil {
		t.Fatal(err)
	}
	if got := statFile(metaPath); got != metaBefore {
		t.Errorf("unchanged repeat compression rewrote person meta.json: before=%+v after=%+v", metaBefore, got)
	}
	if got := statFile(sumPath); got != sumBefore {
		t.Errorf("unchanged repeat compression rewrote person summary.md: before=%+v after=%+v", sumBefore, got)
	}
	mu.Lock()
	if len(personChanges) != 0 {
		t.Errorf("unchanged repeat compression emitted person changes: %+v", personChanges)
	}
	mu.Unlock()

	// A new member joining the already-scored group gets an initial derived score via notePerson without rewriting
	// existing unchanged members.
	newPID := PersonID("chatapp", "u-newcomer")
	e.notePerson(group, "chatapp", SourceMessage{
		ID:         "m-newcomer",
		At:         at.Add(6 * time.Minute),
		SenderID:   "u-newcomer",
		SenderName: "New Member",
		Text:       "Joining the release group",
	})
	newcomer, ok := st.Person(newPID)
	if !ok || newcomer.Importance != "P3" || newcomer.Relevance != 18 || newcomer.TaggedAt.IsZero() {
		t.Fatalf("new member in already-scored group did not receive initial derived score: %+v", newcomer)
	}
	if got := statFile(metaPath); got != metaBefore {
		t.Errorf("adding new member rewrote existing member meta.json: before=%+v after=%+v", metaBefore, got)
	}
}

func TestCompressDMUnchangedSkipsPersonMetaRewrite(t *testing.T) {
	model := &scriptModel{replies: []string{
		`{"summary":"Direct sync v1","one_line":"Weekly check-in","importance":"P1","relevance":82,"tags":["partner"]}`,
		`{"summary":"Direct sync v2","one_line":"Weekly check-in","importance":"P1","relevance":82,"tags":["partner"]}`,
		`{"summary":"Direct sync v3","one_line":"Roadmap alignment","importance":"P0","relevance":95,"tags":["partner","priority"]}`,
	}}
	e := testEngine(t, model)
	st := e.Store
	at := time.Now().UTC().Add(-2 * time.Hour)
	pid := "chatapp-u-direct"
	dm := &Chat{
		ID:       "chatapp-dm-1",
		Source:   "chatapp",
		SourceID: "dm-1",
		Kind:     "dm",
		Name:     "Direct Contact",
		Mine:     true,
		People:   []string{pid},
		Created:  at,
		LastAt:   at,
		Pending:  1,
	}
	if err := st.PutChat(dm); err != nil {
		t.Fatal(err)
	}
	if err := st.PutPerson(&Person{ID: pid, Source: "chatapp", SourceID: "u-direct", Name: "Direct Contact", Chats: []string{dm.ID}, LastSeen: at}); err != nil {
		t.Fatal(err)
	}

	appendDM := func(offset time.Duration, text string) {
		t.Helper()
		ts := at.Add(offset)
		if err := st.AppendMessages(dm, []Line{{At: ts, Sender: "Direct Contact", Text: text}}); err != nil {
			t.Fatal(err)
		}
		cur, _ := st.Chat(dm.ID)
		cur.Pending++
		cur.LastAt = ts
		if err := st.PutChat(cur); err != nil {
			t.Fatal(err)
		}
		*dm = *cur
	}

	appendDM(time.Minute, "Hello")
	if err := e.Compress(context.Background(), dm); err != nil {
		t.Fatal(err)
	}
	p1, _ := st.Person(pid)
	if p1.Importance != "P1" || p1.Relevance != 82 || p1.TaggedAt.IsZero() {
		t.Fatalf("initial DM tagging failed: %+v", p1)
	}
	if err := ageFiles(st.Dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	metaPath := st.path(KindPerson, pid, "meta.json")
	metaBefore := statFile(metaPath)
	taggedBefore := p1.TaggedAt

	// Second DM compression with identical score/tags must not rewrite person meta.json.
	appendDM(2*time.Minute, "Follow-up")
	if err := e.Compress(context.Background(), dm); err != nil {
		t.Fatal(err)
	}
	if got := statFile(metaPath); got != metaBefore {
		t.Errorf("unchanged DM tags rewrote person meta.json: before=%+v after=%+v", metaBefore, got)
	}
	p2, _ := st.Person(pid)
	if !p2.TaggedAt.Equal(taggedBefore) {
		t.Errorf("unchanged DM tags moved TaggedAt: before=%v after=%v", taggedBefore, p2.TaggedAt)
	}
	// DM summary.md still updates with the new direct conversation summary.
	if !strings.Contains(st.Summary(KindPerson, pid), "Direct sync v2") {
		t.Fatalf("DM person summary did not pick up updated DM summary: %s", st.Summary(KindPerson, pid))
	}

	// Third DM compression with changed importance/tags must rewrite person meta.json.
	appendDM(3*time.Minute, "Escalated priority")
	if err := e.Compress(context.Background(), dm); err != nil {
		t.Fatal(err)
	}
	p3, _ := st.Person(pid)
	if p3.Importance != "P0" || p3.Relevance != 95 {
		t.Fatalf("changed DM tags did not update person meta.json: %+v", p3)
	}
}

func TestPersonNoopAndRealWritesConcurrentRace(t *testing.T) {
	e := testEngine(t, nil)
	st := e.Store
	baseAt := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	pid := "chatapp-u-race"
	group := &Chat{
		ID:       "chatapp-grp-race",
		Source:   "chatapp",
		SourceID: "grp-race",
		Kind:     "group",
		Name:     "Concurrent Group",
		Mine:     true,
		People:   []string{pid},
		Created:  baseAt,
		LastAt:   baseAt,
		Tagging:  Tagging{Importance: "P2", Relevance: 60, TaggedAt: baseAt},
	}
	if err := st.PutChat(group); err != nil {
		t.Fatal(err)
	}
	if err := st.PutPerson(&Person{
		ID:       pid,
		Source:   "chatapp",
		SourceID: "u-race",
		Name:     "Concurrent Contact",
		Chats:    []string{group.ID},
		LastSeen: baseAt,
		Tagging:  Tagging{Importance: "P2", Relevance: 47, TaggedAt: baseAt},
	}); err != nil {
		t.Fatal(err)
	}
	e.WritePersonSummary(pid)

	const workers = 12
	const iters = 25
	var wg sync.WaitGroup
	errs := make(chan error, workers*iters)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				ts := baseAt.Add(time.Duration(i+1) * time.Minute)
				switch id % 6 {
				case 0:
					if _, _, err := st.updatePerson(pid, false, nil, func(p *Person) bool {
						p.TaggedAt = ts
						p.LastSeen = ts
						return true
					}); err != nil {
						errs <- err
					}
				case 1:
					e.syncDerivedPersonScore(t.Context(), pid, ts)
					e.WritePersonSummary(pid)
				case 2:
					if _, err := st.putProfile(pid, "ext:race", sampleProfile("Stable fact"), ts); err != nil {
						errs <- err
					}
				case 3:
					_ = st.MutationVersion()
					if _, _, err := st.updatePerson(pid, false, nil, func(p *Person) bool {
						p.Note = fmt.Sprintf("concurrent-note-%d-%d", id, i)
						return true
					}); err != nil {
						errs <- err
					}
				case 4:
					chatCopy := *group
					chatCopy.People = append([]string(nil), group.People...)
					e.notePerson(&chatCopy, "chatapp", SourceMessage{
						ID:         fmt.Sprintf("race-m-%d-%d", id, i),
						At:         ts,
						SenderID:   "u-race",
						SenderName: "Concurrent Contact",
						Text:       "Concurrent group message",
					})
				case 5:
					chatCopy := *group
					chatCopy.People = append([]string(nil), group.People...)
					if i%2 == 0 {
						chatCopy.Name = "Concurrent Group A"
					} else {
						chatCopy.Name = "Concurrent Group B"
					}
					if err := e.saveArchived(&chatCopy, fmt.Sprintf("cur-%d-%d", id, i), 1, ts); err != nil {
						errs <- err
					}
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent person write failed: %v", err)
	}

	// A final real update after concurrent churn must land cleanly.
	verBefore := st.MutationVersion()
	if _, written, err := st.updatePerson(pid, false, nil, func(p *Person) bool {
		p.Note = "final-verified-note"
		return true
	}); err != nil || !written {
		t.Fatalf("final update failed: written=%v err=%v", written, err)
	}
	if st.MutationVersion() <= verBefore {
		t.Fatalf("final update did not advance MutationVersion: before=%d after=%d", verBefore, st.MutationVersion())
	}
	got, ok := st.Person(pid)
	if !ok || got.Note != "final-verified-note" {
		t.Fatalf("final note lost: %+v", got)
	}
}

func TestNotePersonUpgradesExistingDerivedMemberJoiningHighPriorityGroup(t *testing.T) {
	e := testEngine(t, nil)
	st := e.Store
	baseAt := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	pid := PersonID("chatapp", "u-existing")

	lowGroup := &Chat{
		ID:       ChatID("chatapp", "grp-low"),
		Source:   "chatapp",
		SourceID: "grp-low",
		Kind:     "group",
		Name:     "Low Priority Group",
		People:   []string{pid},
		Created:  baseAt,
		LastAt:   baseAt,
		Tagging:  Tagging{Importance: "P3", Relevance: 28, TaggedAt: baseAt},
	}
	highGroup := &Chat{
		ID:       ChatID("chatapp", "grp-high"),
		Source:   "chatapp",
		SourceID: "grp-high",
		Kind:     "group",
		Name:     "Executive Launch Group",
		Mine:     true,
		Created:  baseAt,
		LastAt:   baseAt,
		Tagging:  Tagging{Importance: "P1", Relevance: 80, TaggedAt: baseAt},
	}
	if err := st.PutChat(lowGroup); err != nil {
		t.Fatal(err)
	}
	if err := st.PutChat(highGroup); err != nil {
		t.Fatal(err)
	}
	if err := st.PutPerson(&Person{
		ID:       pid,
		Source:   "chatapp",
		SourceID: "u-existing",
		Name:     "Existing Member",
		Chats:    []string{lowGroup.ID},
		LastSeen: baseAt,
		Tagging:  Tagging{Importance: "P3", Relevance: 18, TaggedAt: baseAt},
	}); err != nil {
		t.Fatal(err)
	}
	e.WritePersonSummary(pid)

	// Existing P3 member joins an already-scored P1 group: derived score must upgrade to P1 (64) and refresh summary.md.
	e.notePerson(highGroup, "chatapp", SourceMessage{
		ID:         "m-join-high",
		At:         baseAt.Add(15 * time.Minute),
		SenderID:   "u-existing",
		SenderName: "Existing Member",
		Text:       "Joining the launch group",
	})
	upgraded, ok := st.Person(pid)
	if !ok {
		t.Fatal("existing member missing")
	}
	if upgraded.Importance != "P1" || upgraded.Relevance != 64 || !upgraded.TaggedAt.After(baseAt) {
		t.Fatalf("existing member joining P1 group did not upgrade derived score: %+v", upgraded)
	}
	sum := st.Summary(KindPerson, pid)
	if !strings.Contains(sum, "P1") || !strings.Contains(sum, "64") || !strings.Contains(sum, "Executive Launch Group") {
		t.Fatalf("summary.md did not reflect upgraded tier and new group: %s", sum)
	}

	// A Locked: true member joining the same high-priority scored group links the chat and refreshes summary.md
	// without overwriting their locked importance, relevance, or TaggedAt.
	lockedPID := PersonID("chatapp", "u-locked-existing")
	if err := st.PutPerson(&Person{
		ID:       lockedPID,
		Source:   "chatapp",
		SourceID: "u-locked-existing",
		Name:     "Locked Member",
		Chats:    []string{lowGroup.ID},
		LastSeen: baseAt,
		Tagging:  Tagging{Importance: "P3", Relevance: 12, TaggedAt: baseAt, Locked: true},
	}); err != nil {
		t.Fatal(err)
	}
	e.WritePersonSummary(lockedPID)
	e.notePerson(highGroup, "chatapp", SourceMessage{
		ID:         "m-join-high-locked",
		At:         baseAt.Add(20 * time.Minute),
		SenderID:   "u-locked-existing",
		SenderName: "Locked Member",
		Text:       "Locked member joining launch group",
	})
	lockedAfter, ok := st.Person(lockedPID)
	if !ok {
		t.Fatal("locked member missing")
	}
	if lockedAfter.Importance != "P3" || lockedAfter.Relevance != 12 || !lockedAfter.TaggedAt.Equal(baseAt) || !lockedAfter.Locked {
		t.Fatalf("notePerson overwrote locked member's derived score: %+v", lockedAfter)
	}
	if !strings.Contains(st.Summary(KindPerson, lockedPID), "Executive Launch Group") {
		t.Fatalf("locked member summary.md missing newly joined group: %s", st.Summary(KindPerson, lockedPID))
	}
}

func TestPersonZeroTaggedAtFirstTagPersists(t *testing.T) {
	e := testEngine(t, nil)
	st := e.Store
	baseAt := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	pid := "chatapp-u-zero-tag"

	// PutPerson with zero TaggedAt serializes "tagged_at":"0001-01-01T00:00:00Z" on disk.
	if err := st.PutPerson(&Person{
		ID:       pid,
		Source:   "chatapp",
		SourceID: "u-zero-tag",
		Name:     "Zero Tagged Contact",
		LastSeen: baseAt,
		Tagging:  Tagging{Importance: "P2", Relevance: 45},
	}); err != nil {
		t.Fatal(err)
	}
	rawMeta, err := os.ReadFile(st.path(KindPerson, pid, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawMeta), "0001-01-01T00:00:00Z") {
		t.Fatalf("expected serialized zero tagged_at in meta.json, got: %s", string(rawMeta))
	}

	// First non-manual tagging must not be swallowed by decouplePersonTimestamps.
	firstTagAt := baseAt.Add(time.Hour)
	verBefore := st.MutationVersion()
	_, written, err := st.updatePerson(pid, false, nil, func(p *Person) bool {
		p.TaggedAt = firstTagAt
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	if !written {
		t.Fatal("first non-zero TaggedAt on zero-valued person was skipped")
	}
	if st.MutationVersion() <= verBefore {
		t.Fatalf("first non-zero TaggedAt did not bump MutationVersion: before=%d after=%d", verBefore, st.MutationVersion())
	}
	got, ok := st.Person(pid)
	if !ok || !got.TaggedAt.Equal(firstTagAt) {
		t.Fatalf("first non-zero TaggedAt not persisted: %+v", got)
	}

	// A subsequent timestamp-only TaggedAt refresh (once non-zero on disk) must be decoupled and skipped.
	verAfterFirst := st.MutationVersion()
	_, written, err = st.updatePerson(pid, false, nil, func(p *Person) bool {
		p.TaggedAt = firstTagAt.Add(2 * time.Hour)
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	if written || st.MutationVersion() != verAfterFirst {
		t.Fatalf("subsequent TaggedAt-only refresh was not decoupled: written=%v ver=%d->%d", written, verAfterFirst, st.MutationVersion())
	}

	// Missing tagged_at key on disk must not be decoupled: a real TaggedAt must persist.
	metaPath := st.path(KindPerson, pid, "meta.json")
	var rawMap map[string]json.RawMessage
	rawBytes, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawBytes, &rawMap); err != nil {
		t.Fatal(err)
	}
	delete(rawMap, "tagged_at")
	withoutKey, err := json.MarshalIndent(rawMap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metaPath, withoutKey, 0o600); err != nil {
		t.Fatal(err)
	}
	missingTagAt := firstTagAt.Add(3 * time.Hour)
	verMissing := st.MutationVersion()
	_, written, err = st.updatePerson(pid, false, nil, func(p *Person) bool {
		p.TaggedAt = missingTagAt
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	if !written || st.MutationVersion() <= verMissing {
		t.Fatalf("missing tagged_at key was swallowed: written=%v ver=%d->%d", written, verMissing, st.MutationVersion())
	}
	if got, _ := st.Person(pid); !got.TaggedAt.Equal(missingTagAt) {
		t.Fatalf("missing tagged_at key did not persist new timestamp: %+v", got)
	}

	// Malformed tagged_at string on disk must fail JSON time parse safely without decoupling and persist a valid time.
	rawMap["tagged_at"] = json.RawMessage(`"not-a-timestamp"`)
	badTimeBytes, err := json.MarshalIndent(rawMap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metaPath, badTimeBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	repairedTagAt := firstTagAt.Add(4 * time.Hour)
	verBad := st.MutationVersion()
	repairedPerson := &Person{
		ID:       pid,
		Source:   "chatapp",
		SourceID: "u-zero-tag",
		Name:     "Zero Tagged Contact",
		LastSeen: baseAt,
		Tagging:  Tagging{Importance: "P2", Relevance: 45, TaggedAt: repairedTagAt},
	}
	if written, err := st.putEntityWritten(KindPerson, pid, repairedPerson, &repairedPerson.Tagging, false); err != nil || !written {
		t.Fatalf("invalid tagged_at string did not self-heal: written=%v err=%v", written, err)
	}
	if st.MutationVersion() <= verBad {
		t.Fatalf("invalid tagged_at repair did not advance MutationVersion: before=%d after=%d", verBad, st.MutationVersion())
	}
	if got, _ := st.Person(pid); !got.TaggedAt.Equal(repairedTagAt) {
		t.Fatalf("invalid tagged_at string did not persist repaired timestamp: %+v", got)
	}
}

func TestDerivedPersonScoreDeadbandAndTierBoundaries(t *testing.T) {
	e := testEngine(t, nil)
	st := e.Store
	baseAt := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	pid := "chatapp-u-boundary"
	cid := "chatapp-grp-boundary"

	setChatRel := func(imp string, rel int) {
		t.Helper()
		if err := st.PutChat(&Chat{
			ID:       cid,
			Source:   "chatapp",
			SourceID: "grp-boundary",
			Kind:     "group",
			Name:     "Boundary Group",
			People:   []string{pid},
			Created:  baseAt,
			LastAt:   baseAt,
			Tagging:  Tagging{Importance: imp, Relevance: rel, TaggedAt: baseAt},
		}); err != nil {
			t.Fatal(err)
		}
	}
	setPerson := func(imp string, rel int) {
		t.Helper()
		if err := st.PutPerson(&Person{
			ID:       pid,
			Source:   "chatapp",
			SourceID: "u-boundary",
			Name:     "Boundary Contact",
			Chats:    []string{cid},
			LastSeen: baseAt,
			Tagging:  Tagging{Importance: imp, Relevance: rel, TaggedAt: baseAt},
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Same-tier +9 (45 -> 54) and -9 (45 -> 36) must be skipped.
	setPerson("P2", 45)
	setChatRel("P2", 83) // round(83 * 0.65) = 54 (+9)
	if written := e.syncDerivedPersonScore(t.Context(), pid, baseAt.Add(time.Minute)); written {
		t.Fatal("same-tier +9 delta should be skipped")
	}
	setChatRel("P2", 55) // round(55 * 0.65) = 36 (-9)
	if written := e.syncDerivedPersonScore(t.Context(), pid, baseAt.Add(2*time.Minute)); written {
		t.Fatal("same-tier -9 delta should be skipped")
	}

	// Same-tier +10 (45 -> 55) must persist.
	setChatRel("P2", 85) // round(85 * 0.65) = 55 (+10)
	if written := e.syncDerivedPersonScore(t.Context(), pid, baseAt.Add(3*time.Minute)); !written {
		t.Fatal("same-tier +10 delta should persist")
	}
	if p, _ := st.Person(pid); p.Importance != "P2" || p.Relevance != 55 {
		t.Fatalf("same-tier +10 unexpected person: %+v", p)
	}

	// Same-tier -10 (45 -> 35) must persist.
	setPerson("P2", 45)
	setChatRel("P2", 54) // round(54 * 0.65) = 35 (-10)
	if written := e.syncDerivedPersonScore(t.Context(), pid, baseAt.Add(4*time.Minute)); !written {
		t.Fatal("same-tier -10 delta should persist")
	}
	if p, _ := st.Person(pid); p.Importance != "P2" || p.Relevance != 35 {
		t.Fatalf("same-tier -10 unexpected person: %+v", p)
	}

	// Cross-tier P3/29 -> P2/30 (delta 1) must persist.
	setPerson("P3", 29)
	setChatRel("P2", 46) // round(46 * 0.65) = 30 (P2)
	if written := e.syncDerivedPersonScore(t.Context(), pid, baseAt.Add(5*time.Minute)); !written {
		t.Fatal("cross-tier 29->30 (P3->P2) should persist")
	}
	if p, _ := st.Person(pid); p.Importance != "P2" || p.Relevance != 30 {
		t.Fatalf("cross-tier 29->30 unexpected person: %+v", p)
	}

	// Cross-tier P2/59 -> P1/60 (delta 1) must persist.
	setPerson("P2", 59)
	setChatRel("P1", 92) // round(92 * 0.65) = 60 (P1)
	if written := e.syncDerivedPersonScore(t.Context(), pid, baseAt.Add(6*time.Minute)); !written {
		t.Fatal("cross-tier 59->60 (P2->P1) should persist")
	}
	if p, _ := st.Person(pid); p.Importance != "P1" || p.Relevance != 60 {
		t.Fatalf("cross-tier 59->60 unexpected person: %+v", p)
	}
}

func TestSaveArchivedGroupRenameManualOverrideAndProfileEdgeCases(t *testing.T) {
	e := testEngine(t, nil)
	st := e.Store
	baseAt := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	pid := "chatapp-u-edge"
	cid := "chatapp-grp-edge"

	// Start with an empty group name on disk and an existing member summary.md.
	group := &Chat{
		ID:       cid,
		Source:   "chatapp",
		SourceID: "grp-edge",
		Kind:     "group",
		Name:     "",
		People:   []string{pid},
		Created:  baseAt,
		LastAt:   baseAt,
	}
	if err := st.PutChat(group); err != nil {
		t.Fatal(err)
	}
	if err := st.PutPerson(&Person{
		ID:       pid,
		Source:   "chatapp",
		SourceID: "u-edge",
		Name:     "Edge Contact",
		Chats:    []string{cid},
		LastSeen: baseAt,
		Tagging:  Tagging{Importance: "P2", Relevance: 45, TaggedAt: baseAt},
	}); err != nil {
		t.Fatal(err)
	}
	e.WritePersonSummary(pid)

	// Filling an initially empty group name via saveArchived must refresh member summary.md.
	group.Name = "Initial Named Group"
	if err := e.saveArchived(group, "cur-1", 1, baseAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.Summary(KindPerson, pid), "Initial Named Group") {
		t.Fatalf("summary.md did not reflect initial group name fill: %s", st.Summary(KindPerson, pid))
	}

	// Renaming the group via saveArchived must refresh member summary.md again.
	group.Name = "Renamed Operations Group"
	if err := e.saveArchived(group, "cur-2", 1, baseAt.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.Summary(KindPerson, pid), "Renamed Operations Group") {
		t.Fatalf("summary.md did not reflect renamed group: %s", st.Summary(KindPerson, pid))
	}

	// manual=true bypasses decouplePersonTimestamps and persists timestamp-only changes.
	manualAt := baseAt.Add(30 * time.Minute)
	verBefore := st.MutationVersion()
	_, written, err := st.updatePerson(pid, true, nil, func(p *Person) bool {
		p.TaggedAt = manualAt
		p.LastSeen = manualAt
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	if !written || st.MutationVersion() <= verBefore {
		t.Fatalf("manual=true did not bypass timestamp decoupling: written=%v ver=%d->%d", written, verBefore, st.MutationVersion())
	}
	if got, _ := st.Person(pid); !got.TaggedAt.Equal(manualAt) || !got.LastSeen.Equal(manualAt) {
		t.Fatalf("manual=true timestamps not persisted: %+v", got)
	}

	// Dirty raw profiles.json on disk (extra whitespace/newlines) must self-heal rather than skip as equal.
	dirtyRaw, err := json.Marshal(map[string]storedProfile{
		"ext:clean": {
			Profile: PersonProfile{
				Facts: []ProfileItem{{Text: "Owns   release\nnotes", Sources: []string{"chats/dm-a"}}},
			},
			At: baseAt,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	profPath := st.path(KindPerson, pid, profilesFile)
	if err := os.WriteFile(profPath, dirtyRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	verDirty := st.MutationVersion()
	if _, err := st.putProfile(pid, "ext:clean", &PersonProfile{
		Facts: []ProfileItem{{Text: "Owns release notes", Sources: []string{"chats/dm-a"}}},
	}, baseAt.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if st.MutationVersion() <= verDirty {
		t.Fatalf("dirty raw profile did not self-heal on putProfile: ver=%d->%d", verDirty, st.MutationVersion())
	}
	healed := st.profiles(pid)
	if got := healed["ext:clean"].Profile.Facts[0].Text; got != "Owns release notes" {
		t.Fatalf("dirty raw profile text was not normalized: %q", got)
	}

	// Passing an empty profile clears the writer entry and advances MutationVersion.
	verClear := st.MutationVersion()
	if _, err := st.putProfile(pid, "ext:clean", &PersonProfile{}, baseAt.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if st.MutationVersion() <= verClear {
		t.Fatalf("empty putProfile did not clear writer or bump MutationVersion: ver=%d->%d", verClear, st.MutationVersion())
	}
	if _, exists := st.profiles(pid)["ext:clean"]; exists {
		t.Fatal("empty putProfile left writer profile behind")
	}
}

func TestExistingContactsJoiningNewUnpersistedGroupAppearInSummary(t *testing.T) {
	model := &scriptModel{replies: []string{
		`{"summary":"Archive group v1","one_line":"Kickoff","importance":"P2","relevance":55,"tags":["ops"]}`,
		`{"summary":"Archive group v2","one_line":"Status check","importance":"P2","relevance":55,"tags":["ops"]}`,
		`{"summary":"Ingest group v1","one_line":"Kickoff","importance":"P2","relevance":55,"tags":["ops"]}`,
		`{"summary":"Ingest group v2","one_line":"Status check","importance":"P2","relevance":55,"tags":["ops"]}`,
	}}
	e := testEngine(t, model)
	st := e.Store
	baseAt := time.Now().UTC().Add(-2 * time.Hour)

	dmPID := PersonID("lark", "u-dm-existing")
	lockedPID := PersonID("lark", "u-locked-existing")
	p1PID := PersonID("lark", "u-p1-existing")
	allPIDs := []string{dmPID, lockedPID, p1PID}

	// Seed existing DM and high-priority group so all three contacts already have summary.md on disk.
	dmChat := &Chat{
		ID:       ChatID("lark", "dm-existing"),
		Source:   "lark",
		SourceID: "dm-existing",
		Kind:     "dm",
		Name:     "Direct Partner",
		Mine:     true,
		People:   []string{dmPID},
		Created:  baseAt,
		LastAt:   baseAt,
		Tagging:  Tagging{Importance: "P0", Relevance: 92, TaggedAt: baseAt},
	}
	highGroup := &Chat{
		ID:       ChatID("lark", "grp-p1-existing"),
		Source:   "lark",
		SourceID: "grp-p1-existing",
		Kind:     "group",
		Name:     "Existing Core Group",
		Mine:     true,
		People:   []string{p1PID},
		Created:  baseAt,
		LastAt:   baseAt,
		Tagging:  Tagging{Importance: "P1", Relevance: 85, TaggedAt: baseAt},
	}
	if err := st.PutChat(dmChat); err != nil {
		t.Fatal(err)
	}
	if err := st.PutChat(highGroup); err != nil {
		t.Fatal(err)
	}
	if err := st.PutPerson(&Person{
		ID:       dmPID,
		Source:   "lark",
		SourceID: "u-dm-existing",
		Name:     "Direct Partner",
		Chats:    []string{dmChat.ID},
		LastSeen: baseAt,
		Tagging:  Tagging{Importance: "P0", Relevance: 92, TaggedAt: baseAt},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutPerson(&Person{
		ID:       lockedPID,
		Source:   "lark",
		SourceID: "u-locked-existing",
		Name:     "Locked Contact",
		LastSeen: baseAt,
		Tagging:  Tagging{Importance: "P3", Relevance: 10, TaggedAt: baseAt, Locked: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutPerson(&Person{
		ID:       p1PID,
		Source:   "lark",
		SourceID: "u-p1-existing",
		Name:     "Core Lead",
		Chats:    []string{highGroup.ID},
		LastSeen: baseAt,
		Tagging:  Tagging{Importance: "P1", Relevance: 63, TaggedAt: baseAt},
	}); err != nil {
		t.Fatal(err)
	}
	for _, pid := range allPIDs {
		e.WritePersonSummary(pid)
	}

	// Path A: brand-new unpersisted group created via archiveChat + first Compress + second unchanged Compress.
	archSC := SourceChat{
		ID:        "grp-new-archive",
		Kind:      "group",
		Name:      "Brand New Archive Group",
		UpdatedAt: baseAt.Add(10 * time.Minute),
	}
	archSrc := &fakeSource{
		chats: []SourceChat{archSC},
		msgs: map[string][]SourceMessage{
			archSC.ID: {
				{ID: "a-1", Position: "1", At: baseAt.Add(8 * time.Minute), SenderID: "u-dm-existing", SenderName: "Direct Partner", Text: "Hello archive group"},
				{ID: "a-2", Position: "2", At: baseAt.Add(9 * time.Minute), SenderID: "u-locked-existing", SenderName: "Locked Contact", Text: "Checking in"},
				{ID: "a-3", Position: "3", At: baseAt.Add(10 * time.Minute), SenderID: "u-p1-existing", SenderName: "Core Lead", Text: "Ready to track"},
			},
		},
	}
	if _, err := e.archiveChat(context.Background(), archSrc, archSC); err != nil {
		t.Fatal(err)
	}
	archCID := ChatID("lark", archSC.ID)
	for _, pid := range allPIDs {
		if !strings.Contains(st.Summary(KindPerson, pid), "Brand New Archive Group") {
			t.Fatalf("after archiveChat, %s summary.md missing new group: %s", pid, st.Summary(KindPerson, pid))
		}
	}
	archChat, ok := st.Chat(archCID)
	if !ok {
		t.Fatal("archived new group missing")
	}
	// Simulate stale summary.md before first Compress to verify prevTaggedAt.IsZero() safety net as well.
	if err := st.PutSummary(KindPerson, lockedPID, "# Locked Contact\n\nStale before first compress\n"); err != nil {
		t.Fatal(err)
	}
	if err := e.Compress(context.Background(), archChat); err != nil {
		t.Fatal(err)
	}
	for _, pid := range allPIDs {
		if !strings.Contains(st.Summary(KindPerson, pid), "Brand New Archive Group") {
			t.Fatalf("after first Compress, %s summary.md missing new group: %s", pid, st.Summary(KindPerson, pid))
		}
	}
	if err := ageFiles(st.Dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	_ = updateIndex(t, e)
	metaBefore := map[string]fileTime{}
	sumBefore := map[string]fileTime{}
	for _, pid := range allPIDs {
		metaBefore[pid] = statFile(st.path(KindPerson, pid, "meta.json"))
		sumBefore[pid] = statFile(st.path(KindPerson, pid, "summary.md"))
	}
	// Second unchanged compression must perform zero rewrites on all three contacts.
	if err := st.AppendMessages(archChat, []Line{{At: baseAt.Add(20 * time.Minute), Sender: "Core Lead", Text: "Routine update"}}); err != nil {
		t.Fatal(err)
	}
	archChat, _ = st.Chat(archCID)
	archChat.Pending++
	archChat.LastAt = baseAt.Add(20 * time.Minute)
	if err := st.PutChat(archChat); err != nil {
		t.Fatal(err)
	}
	if err := e.Compress(context.Background(), archChat); err != nil {
		t.Fatal(err)
	}
	for _, pid := range allPIDs {
		if got := statFile(st.path(KindPerson, pid, "meta.json")); got != metaBefore[pid] {
			t.Errorf("second unchanged archive group Compress rewrote %s meta.json: before=%+v after=%+v", pid, metaBefore[pid], got)
		}
		if got := statFile(st.path(KindPerson, pid, "summary.md")); got != sumBefore[pid] {
			t.Errorf("second unchanged archive group Compress rewrote %s summary.md: before=%+v after=%+v", pid, sumBefore[pid], got)
		}
	}

	// Path B: brand-new unpersisted group created via Ingest + first Compress + second unchanged Compress.
	ingSC := SourceChat{
		ID:        "grp-new-ingest",
		Kind:      "group",
		Name:      "Brand New Ingest Group",
		UpdatedAt: baseAt.Add(30 * time.Minute),
	}
	ingSrc := &fakeSource{}
	ingMsgs := []SourceMessage{
		{ID: "i-1", At: baseAt.Add(28 * time.Minute), SenderID: "u-dm-existing", SenderName: "Direct Partner", Text: "Hello ingest group"},
		{ID: "i-2", At: baseAt.Add(29 * time.Minute), SenderID: "u-locked-existing", SenderName: "Locked Contact", Text: "Ingest check-in"},
		{ID: "i-3", At: baseAt.Add(30 * time.Minute), SenderID: "u-p1-existing", SenderName: "Core Lead", Text: "Tracking via ingest"},
	}
	if n, err := e.Ingest(context.Background(), ingSrc, ingSC, ingMsgs); err != nil || n != 3 {
		t.Fatalf("Ingest failed: n=%d err=%v", n, err)
	}
	ingCID := ChatID("lark", ingSC.ID)
	for _, pid := range allPIDs {
		if !strings.Contains(st.Summary(KindPerson, pid), "Brand New Ingest Group") {
			t.Fatalf("after Ingest, %s summary.md missing new group: %s", pid, st.Summary(KindPerson, pid))
		}
	}
	ingChat, ok := st.Chat(ingCID)
	if !ok {
		t.Fatal("ingested new group missing")
	}
	if err := e.Compress(context.Background(), ingChat); err != nil {
		t.Fatal(err)
	}
	if err := ageFiles(st.Dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	for _, pid := range allPIDs {
		metaBefore[pid] = statFile(st.path(KindPerson, pid, "meta.json"))
		sumBefore[pid] = statFile(st.path(KindPerson, pid, "summary.md"))
	}
	if err := st.AppendMessages(ingChat, []Line{{At: baseAt.Add(40 * time.Minute), Sender: "Core Lead", Text: "Routine ingest follow-up"}}); err != nil {
		t.Fatal(err)
	}
	ingChat, _ = st.Chat(ingCID)
	ingChat.Pending++
	ingChat.LastAt = baseAt.Add(40 * time.Minute)
	if err := st.PutChat(ingChat); err != nil {
		t.Fatal(err)
	}
	if err := e.Compress(context.Background(), ingChat); err != nil {
		t.Fatal(err)
	}
	for _, pid := range allPIDs {
		if got := statFile(st.path(KindPerson, pid, "meta.json")); got != metaBefore[pid] {
			t.Errorf("second unchanged ingest group Compress rewrote %s meta.json: before=%+v after=%+v", pid, metaBefore[pid], got)
		}
		if got := statFile(st.path(KindPerson, pid, "summary.md")); got != sumBefore[pid] {
			t.Errorf("second unchanged ingest group Compress rewrote %s summary.md: before=%+v after=%+v", pid, sumBefore[pid], got)
		}
	}
}

func TestNonArchiveGroupNameChangesRefreshMemberSummaries(t *testing.T) {
	e := testEngine(t, nil)
	st := e.Store
	baseAt := time.Now().UTC().Add(-time.Hour)
	pid := PersonID("lark", "u-rename-member")
	cid := ChatID("lark", "grp-unnamed-sync")

	// Start with an unnamed group chat and an existing member summary.md on disk.
	if err := st.PutChat(&Chat{
		ID:       cid,
		Source:   "lark",
		SourceID: "grp-unnamed-sync",
		Kind:     "group",
		Name:     "",
		People:   []string{pid},
		Created:  baseAt,
		LastAt:   baseAt,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutPerson(&Person{
		ID:       pid,
		Source:   "lark",
		SourceID: "u-rename-member",
		Name:     "Rename Member",
		Chats:    []string{cid},
		LastSeen: baseAt,
		Tagging:  Tagging{Importance: "P2", Relevance: 45, TaggedAt: baseAt},
	}); err != nil {
		t.Fatal(err)
	}
	e.WritePersonSummary(pid)

	// Path 1: align_gateway repairLarkSyncSenders (nameFilled / Ingest needChatNameFill) refreshes member summary.md.
	if err := e.repairLarkSyncSenders(&fakeSource{}, SourceChat{
		ID:   "grp-unnamed-sync",
		Kind: "group",
		Name: "Gateway Filled Group",
	}, baseAt.Add(-24*time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.Summary(KindPerson, pid), "Gateway Filled Group") {
		t.Fatalf("repairLarkSyncSenders nameFilled did not refresh member summary.md: %s", st.Summary(KindPerson, pid))
	}

	// Path 2: manual Update(KindChat) renaming the group refreshes member summary.md.
	if _, err := e.Apply(KindChat, cid, Update{Name: "Manually Renamed Group"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.Summary(KindPerson, pid), "Manually Renamed Group") {
		t.Fatalf("manual Update(KindChat) rename did not refresh member summary.md: %s", st.Summary(KindPerson, pid))
	}
}
