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
					e.syncDerivedPersonScore(pid, ts)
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
	if written := e.syncDerivedPersonScore(pid, baseAt.Add(time.Minute)); written {
		t.Fatal("same-tier +9 delta should be skipped")
	}
	setChatRel("P2", 55) // round(55 * 0.65) = 36 (-9)
	if written := e.syncDerivedPersonScore(pid, baseAt.Add(2*time.Minute)); written {
		t.Fatal("same-tier -9 delta should be skipped")
	}

	// Same-tier +10 (45 -> 55) must persist.
	setChatRel("P2", 85) // round(85 * 0.65) = 55 (+10)
	if written := e.syncDerivedPersonScore(pid, baseAt.Add(3*time.Minute)); !written {
		t.Fatal("same-tier +10 delta should persist")
	}
	if p, _ := st.Person(pid); p.Importance != "P2" || p.Relevance != 55 {
		t.Fatalf("same-tier +10 unexpected person: %+v", p)
	}

	// Same-tier -10 (45 -> 35) must persist.
	setPerson("P2", 45)
	setChatRel("P2", 54) // round(54 * 0.65) = 35 (-10)
	if written := e.syncDerivedPersonScore(pid, baseAt.Add(4*time.Minute)); !written {
		t.Fatal("same-tier -10 delta should persist")
	}
	if p, _ := st.Person(pid); p.Importance != "P2" || p.Relevance != 35 {
		t.Fatalf("same-tier -10 unexpected person: %+v", p)
	}

	// Cross-tier P3/29 -> P2/30 (delta 1) must persist.
	setPerson("P3", 29)
	setChatRel("P2", 46) // round(46 * 0.65) = 30 (P2)
	if written := e.syncDerivedPersonScore(pid, baseAt.Add(5*time.Minute)); !written {
		t.Fatal("cross-tier 29->30 (P3->P2) should persist")
	}
	if p, _ := st.Person(pid); p.Importance != "P2" || p.Relevance != 30 {
		t.Fatalf("cross-tier 29->30 unexpected person: %+v", p)
	}

	// Cross-tier P2/59 -> P1/60 (delta 1) must persist.
	setPerson("P2", 59)
	setChatRel("P1", 92) // round(92 * 0.65) = 60 (P1)
	if written := e.syncDerivedPersonScore(pid, baseAt.Add(6*time.Minute)); !written {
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
