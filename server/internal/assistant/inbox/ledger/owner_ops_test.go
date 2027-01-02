package ledger

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Policy twin-first items start ahead of the rest, then newest first.
func TestSortQueuedByPolicyTwin(t *testing.T) {
	now := time.Now().UTC()
	fyi := &item{ID: "lark:f2:2", Source: "lark", Kind: "group", Tier: record.TierFYI, UpdatedAt: now,
		Lark: &assistantwire.InboxLark{FeedID: "f2", IsGroup: true, SenderID: "u2"}}
	plain := &item{ID: "lark:f3:12", Source: "lark", Kind: "dm", Tier: record.TierAction, UpdatedAt: now.Add(time.Minute),
		Lark: &assistantwire.InboxLark{FeedID: "f3"}}
	b, _, _ := loaded(t, fyi, plain)
	b.mu.Lock()
	b.policies = []InboxPolicy{
		{Source: "lark", Tag: "chat", Value: "f2", Twin: TwinFirst},
		{Source: "lark", Tag: "chat", Value: "f3", Twin: TwinNever},
	}
	queued := []*record.InboxItem{plain, fyi}
	b.sortQueuedLocked(queued)
	b.mu.Unlock()
	if queued[0].ID != fyi.ID {
		t.Fatalf("queue first = %q, want %q", queued[0].ID, fyi.ID)
	}
}

// A conversation finishing to the point its close is held still occupies a start slot, as a running Agent does.
func TestRunningLockedCountsCloseHeldPlaceholder(t *testing.T) {
	closing := &item{ID: "close", Source: "chat", Last: "1"}
	b, _, _ := loaded(t, closing)
	b.mu.Lock()
	if n := b.runningLocked(); n != 0 {
		t.Fatalf("running count before close = %d, want 0", n)
	}
	// An unfinished close still holds a start slot even though no Agent is running.
	b.closing.Begin(closing, true)
	if n := b.runningLocked(); n != 1 {
		t.Fatalf("running count with an unfinished close placeholder = %d, want 1", n)
	}
	b.mu.Unlock()
}

// Staged keeps the round's unpublished items as identity credentials, and Step.Of resolves the same objects the
// stage held; a same-id replacement is not handed back as the staged one.
func TestRoundStagedAreRefs(t *testing.T) {
	a := &item{ID: "a", Source: "chat", Title: "a", UpdatedAt: time.Now()}
	b, _, _ := loaded(t, a)
	b.mu.Lock()
	r := b.BeginRound(false)
	r.Stage(a, "")
	got := r.Staged()
	if len(got) != 1 || got[0].ID() != "a" || b.original(got[0]) != a {
		b.mu.Unlock()
		t.Fatalf("staged ref did not name the staged object: %+v", got)
	}
	b.mu.Unlock()

	// Replace under the same id; the staged credential still names the original.
	replacement := &item{ID: "a", Source: "chat", Title: "replaced", UpdatedAt: time.Now().Add(time.Minute)}
	b.mu.Lock()
	b.Publish("a", replacement)
	if b.original(got[0]) != a {
		b.mu.Unlock()
		t.Fatal("staged ref followed the same-id replacement")
	}
	if b.current(got[0]) {
		b.mu.Unlock()
		t.Fatal("replaced object reported current")
	}
	b.mu.Unlock()

	if len(r.Staged()) != 1 {
		t.Fatal("Staged must keep length and order")
	}
}

// A chain is at most maxParentDepth parents long, the todo or session on top counted.
func TestInboxParentDepth(t *testing.T) {
	var ids []string
	for i := 0; i <= MaxParentDepth+1; i++ {
		ids = append(ids, fmt.Sprint("i", i))
	}
	var nodes []*item
	for _, id := range ids {
		nodes = append(nodes, &item{ID: id, Source: "mail", Kind: record.KindMail, Title: id, UpdatedAt: time.Now()})
	}
	b, _, _ := loaded(t, nodes...)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.items["i0"].Parent = &record.InboxParent{Kind: record.ParentTodo, ID: "t1", By: ParentByUser}
	for i := 1; i < MaxParentDepth; i++ { // i1 … i7 under i0: i7 has 8 levels above it (i6 … i0, t1)
		if err := b.ParentFits(ids[i], ids[i-1]); err != nil {
			t.Fatalf("%s under %s: %v", ids[i], ids[i-1], err)
		}
		b.items[ids[i]].Parent = &record.InboxParent{Kind: ParentInbox, ID: ids[i-1], By: ParentByUser}
	}
	if err := b.ParentFits(ids[MaxParentDepth], ids[MaxParentDepth-1]); err != ErrParentDeep {
		t.Fatalf("9 levels: %v", err)
	}
}

// The most specific policy wins: a sender's over its chat's; a policy of another source or value does not apply.
func TestPolicyOfPrecedence(t *testing.T) {
	b, _, _ := loaded(t)
	setPolicy := func(p InboxPolicy) {
		t.Helper()
		if _, _, kept, err := b.SetPolicy(t.Context(), p); err != nil || !kept {
			t.Fatalf("policy was not saved: %v", err)
		}
	}
	groupItem := func(id, feed, sender, tier string) *record.InboxItem {
		return &record.InboxItem{ID: id, Source: "lark", Kind: "group", Tier: tier, Lark: &assistantwire.InboxLark{FeedID: feed, IsGroup: true, SenderID: sender}}
	}
	it := groupItem("lark:f1:2", "f1", "u1", record.TierFYI)
	setPolicy(InboxPolicy{Source: "lark", Tag: "chat", Value: "f1", Name: "示例项目群", Tier: record.TierNoise})
	setPolicy(InboxPolicy{Source: "mail", Tag: "sender", Value: "u1", Tier: record.TierAction})

	b.mu.Lock()
	if p := b.policyOfLocked(it); p == nil || p.Tag != "chat" {
		t.Fatalf("chat policy: %+v", p)
	}
	b.mu.Unlock()
	setPolicy(InboxPolicy{Source: "lark", Tag: "sender", Value: "u1", Name: "示例同事", Tier: record.TierAction, Twin: TwinFirst})
	b.mu.Lock()
	defer b.mu.Unlock()
	if p := b.policyOfLocked(it); p == nil || p.Tag != "sender" || b.policyTwinLocked(it) != TwinFirst {
		t.Fatalf("sender policy: %+v", p)
	}
	if p := b.policyOfLocked(groupItem("x", "f2", "u2", record.TierFYI)); p != nil {
		t.Fatalf("another chat got %+v", p)
	}
}

func cappedItems(now time.Time) []*record.InboxItem {
	items := []*record.InboxItem{
		{ID: "mail:open-1", Source: "mail", Kind: record.KindMail, Title: "open", Last: "o1"},
		{ID: "mail:open-2", Source: "mail", Kind: record.KindMail, Title: "open", Last: "o2"},
	}
	gh := now.Add(-time.Second)
	items = append(items, &record.InboxItem{ID: "github:done", Source: "github", Kind: "pr", Title: "pr", Last: "g", DoneAt: &gh,
		Connector: &assistantwire.InboxConnector{Thread: "t"}})
	for i := range ListDone + 20 {
		at := now.Add(-time.Minute - time.Duration(i)*time.Second)
		switch i {
		case 5, ListDone: // done at the same moment as the one before it (the second pair across the cut)
			at = now.Add(-time.Minute - time.Duration(i-1)*time.Second)
		}
		items = append(items, &record.InboxItem{ID: fmt.Sprintf("mail:d%03d", i), Source: "mail", Kind: record.KindMail, Title: "filed",
			Last: "d", DoneAt: &at, DoneBy: "user"})
	}
	aged := now.Add(-KeepDone - time.Minute)
	return append(items, &record.InboxItem{ID: "mail:aged", Source: "mail", Kind: record.KindMail, Title: "filed long ago", Last: "a",
		DoneAt: &aged, DoneBy: "user"})
}

// Folders count the list's window, not the list: a folder also counts its done items past the cut (GET
// /api/v1/inbox/folders and the inbox_folders tool say how many items a folder has, not how many rows are listed).
func TestInboxFoldersCountTheWindow(t *testing.T) {
	now := time.Now()
	items := cappedItems(now)
	for _, it := range items {
		if it.Connector == nil {
			it.Folder = "work"
		}
	}
	b, _, _ := loaded(t, items...)
	listed := 0
	for _, it := range b.List(NewListQuery(false)).Items() {
		if it.Folder == "work" {
			listed++
		}
	}
	_, folders := b.PathState(false, nil, nil, false)
	// two open items and ListDone+20 done within the window (mail:aged is past it); the list has the newest
	// ListDone of the done ones
	if len(folders) != 1 || folders[0].Count() != 2+ListDone+20 || folders[0].Open() != 2 || listed != 2+ListDone {
		t.Fatalf("folders %+v, %d listed in the folder", folders, listed)
	}
}
