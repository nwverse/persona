//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

// These helpers derive every reference again, as a pass did before the cache.
func uncachedInboxClosesIndex(items map[string]*InboxItem, excluded func(*InboxItem) bool) map[string][]uint64 {
	out := map[string][]uint64{}
	for _, it := range items {
		pr := inboxItemNumber(it)
		if pr == 0 || excluded != nil && excluded(it) || !strings.Contains(connectorURL(it), "/pull/") {
			continue
		}
		for _, ref := range taskapp.ExtractClosingIssues(inboxScopeOf(it).repo, pr, it.Title+"\n"+it.Preview+"\n"+it.Context) {
			if !slices.Contains(out[ref], pr) {
				out[ref] = append(out[ref], pr)
			}
		}
	}
	return out
}

func uncachedInboxMatchItem(it *InboxItem) taskapp.MatchItem {
	url, own, repo := connectorURL(it), inboxItemNumber(it), ""
	if own != 0 {
		repo = inboxScopeOf(it).repo
	}
	return taskapp.NewMatchItem(it.Title+" "+it.Preview+" "+it.Context+" "+url, repo, own, url)
}

func TestInboxTaskLinkCacheMatchesUncached(t *testing.T) {
	const base = "https://github.com/example/project"
	long := strings.Repeat("Background for the report. ", 160)
	pr := githubItem("pull", "pull", "40")
	pr.Title, pr.Preview = "Closes", "#7"
	pr.Context = long + "Fixes #8. Fixes #7. Closes #40. Closes example/other#9. See example/project#12."
	duplicate := githubItem("duplicate", "pull", "40")
	duplicate.Context = "Fixes #7."
	excluded := githubItem("excluded", "pull", "41")
	excluded.Context, excluded.VisibilityExcluded = "Fixes #9.", true
	issue := githubItem("issue", "issues", "7")
	issue.Context = "Closes #11."
	unmatched := githubItem("unmatched", "issues", "9")
	mail := &InboxItem{ID: "mail", Source: "mail", Context: long + "See " + base + "/issues/12."}
	cases := []struct {
		item *InboxItem
		want string
	}{
		{pr, "closing-pr"}, {duplicate, "closing-pr"}, {excluded, "excluded-pr"},
		{issue, "closing-pr"}, {unmatched, ""}, {mail, "prose"},
	}
	b := inboxBook{items: map[string]*InboxItem{}}
	for _, tc := range cases {
		b.items[tc.item.ID] = tc.item
	}
	idx := taskapp.NewInboxTaskIndex()
	idx.Add(taskapp.NewMatchTask("closing-pr", base+"/pull/40", nil, "", "", nil), nil)
	idx.Add(taskapp.NewMatchTask("excluded-pr", base+"/pull/41", nil, "", "", nil), nil)
	idx.Add(taskapp.NewMatchTask("prose", "", nil, "", "Follow example/project#12", nil), nil)
	isExcluded := func(it *InboxItem) bool { return it.VisibilityExcluded }
	wantCloses := map[string][]uint64{"github.com/example/project#7": {40}, "github.com/example/project#8": {40}}
	uncachedCloses := uncachedInboxClosesIndex(b.items, isExcluded)
	if !reflect.DeepEqual(uncachedCloses, wantCloses) {
		t.Fatalf("uncached closes = %v, want %v", uncachedCloses, wantCloses)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for round := range 2 {
		closes := b.inboxClosesIndexLocked(isExcluded)
		if !reflect.DeepEqual(closes, uncachedCloses) {
			t.Fatalf("round %d closes = %v, want %v", round, closes, uncachedCloses)
		}
		for _, tc := range cases {
			if uncached := idx.Match(uncachedInboxMatchItem(tc.item), uncachedCloses); uncached != tc.want {
				t.Fatalf("uncached match for %s = %q, want %q", tc.item.ID, uncached, tc.want)
			}
			entry := b.taskLinkEntryLocked(tc.item)
			if got := idx.Match(entry.matchItem(), closes); got != tc.want {
				t.Errorf("round %d match for %s = %q, want %q", round, tc.item.ID, got, tc.want)
			}
		}
	}
	cached := b.taskLinkCache[mail.ID]
	mail.Context = strings.Clone(mail.Context)
	if got := b.taskLinkEntryLocked(mail); got != cached {
		t.Error("equal text in a new string should reuse the cached entry")
	}
	excluded.VisibilityExcluded = false
	closes := b.inboxClosesIndexLocked(isExcluded)
	if got := idx.Match(b.taskLinkEntryLocked(unmatched).matchItem(), closes); got != "excluded-pr" {
		t.Errorf("newly visible closing PR routed to %q, want excluded-pr", got)
	}
}

func TestInboxTaskLinkCacheInvalidatesText(t *testing.T) {
	const base = "https://github.com/example/project"
	idx := taskapp.NewInboxTaskIndex()
	idx.Add(taskapp.NewMatchTask("first", "", nil, "", "Follow example/project#7", nil), nil)
	idx.Add(taskapp.NewMatchTask("second", "", nil, "", "Follow example/project#8", nil), nil)
	for _, field := range []struct {
		name string
		get  func(*InboxItem) *string
	}{
		{"Title", func(it *InboxItem) *string { return &it.Title }},
		{"Preview", func(it *InboxItem) *string { return &it.Preview }},
		{"Context", func(it *InboxItem) *string { return &it.Context }},
	} {
		t.Run(field.name, func(t *testing.T) {
			pr := githubItem("pull", "pull", "40")
			mail := &InboxItem{ID: "mail", Source: "mail"}
			b := inboxBook{items: map[string]*InboxItem{pr.ID: pr, mail.ID: mail}}
			b.mu.Lock()
			defer b.mu.Unlock()
			padding := strings.Repeat("Background. ", 160)
			for _, tc := range []struct{ number, want string }{{"7", "first"}, {"8", "second"}} {
				content := padding + "Fixes " + base + "/issues/" + tc.number
				*field.get(pr), *field.get(mail) = content, content
				closes := b.inboxClosesIndexLocked(nil)
				want := map[string][]uint64{"github.com/example/project#" + tc.number: {40}}
				if !reflect.DeepEqual(closes, want) {
					t.Errorf("closes = %v, want %v", closes, want)
				}
				if got := idx.Match(b.taskLinkEntryLocked(mail).matchItem(), closes); got != tc.want {
					t.Errorf("match = %q, want %q", got, tc.want)
				}
			}
		})
	}
}

func TestInboxTaskLinkCacheInvalidatesConnector(t *testing.T) {
	const base = "https://github.com/example/project"
	pr := githubItem("pull", "pull", "40")
	pr.Context = "Fixes #7. Fixes #40."
	issue := githubItem("issue", "issues", "7")
	issue.Connector.URL = ""
	b := inboxBook{items: map[string]*InboxItem{pr.ID: pr, issue.ID: issue}}
	idx := taskapp.NewInboxTaskIndex()
	idx.Add(taskapp.NewMatchTask("project", base+"/pull/40", nil, "", "", nil), nil)
	idx.Add(taskapp.NewMatchTask("other", "https://github.com/example/other/pull/40", nil, "", "", nil), nil)
	idx.Add(taskapp.NewMatchTask("issue", "", nil, "", base+"/issues/8", nil), nil)
	b.mu.Lock()
	defer b.mu.Unlock()
	check := func(wantCloses map[string][]uint64, wantIssue, wantPR string) {
		t.Helper()
		closes := b.inboxClosesIndexLocked(nil)
		if !reflect.DeepEqual(closes, wantCloses) {
			t.Errorf("closes = %v, want %v", closes, wantCloses)
		}
		if got := idx.Match(b.taskLinkEntryLocked(issue).matchItem(), closes); got != wantIssue {
			t.Errorf("issue match = %q, want %q", got, wantIssue)
		}
		if got := idx.Match(b.taskLinkEntryLocked(pr).matchItem(), closes); got != wantPR {
			t.Errorf("PR item match = %q, want %q", got, wantPR)
		}
	}
	check(map[string][]uint64{"github.com/example/project#7": {40}}, "project", "project")
	pr.Connector.Tags[0].Value, issue.Connector.Tags[0].Value = "example/other", "example/other"
	check(map[string][]uint64{"github.com/example/other#7": {40}}, "other", "project")
	pr.Connector.Thread = "example/project#7"
	check(map[string][]uint64{"github.com/example/other#40": {7}}, "", "project")
	pr.Connector.URL = base + "/issues/8"
	check(map[string][]uint64{}, "", "issue")
}

func TestInboxTaskLinkCachePrunesDeletedItems(t *testing.T) {
	s, f := newQuietService(t)
	in := newFakeInbox()
	f.inbox, in.svc = in, s
	ctx := t.Context()
	if err := s.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	removed, kept := githubItem("removed", "pull", "40"), githubItem("kept", "issues", "7")
	putItems(s, removed, kept)
	s.linkInboxTaskURLs(ctx)

	b := &s.inbox
	b.mu.Lock()
	oldRemoved, oldKept := b.taskLinkCache[removed.ID], b.taskLinkCache[kept.ID]
	b.drop(removed.ID)
	b.mu.Unlock()
	if oldRemoved == nil || oldKept == nil {
		t.Fatal("the first pass did not cache both items")
	}
	s.linkInboxTaskURLs(ctx)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.taskLinkCache[removed.ID] != nil || b.taskLinkCache[kept.ID] != oldKept {
		t.Error("the second pass should evict the deleted item and reuse the surviving entry")
	}
}

func BenchmarkInboxTaskLinkPass(b *testing.B) {
	const taskCount, itemCount = 200, 2000
	const base = "https://github.com/example/project"
	padding := strings.Repeat("Background for the report. ", 160)
	items := make(map[string]*InboxItem, itemCount)
	for i := range itemCount {
		num := strconv.Itoa(i + 1)
		id := "item-" + num
		issue := strconv.Itoa(itemCount + i + 1)
		if i%4 == 0 {
			pr := githubItem(id, "pull", num)
			pr.Context = padding + "Fixes #" + issue + "."
			items[id] = pr
		} else {
			items[id] = &InboxItem{ID: id, Source: "mail",
				Context: padding + "See " + base + "/issues/" + issue + "."}
		}
	}
	tasks := make([]taskapp.MatchTask, taskCount)
	for i := range tasks {
		num := strconv.Itoa(i + 1)
		tasks[i] = taskapp.NewMatchTask("task-"+num, base+"/pull/"+num, nil, "",
			"Follow "+base+"/issues/"+strconv.Itoa(itemCount+i+1), nil)
	}
	for _, cached := range []bool{false, true} {
		name := "uncached"
		if cached {
			name = "warm_cache"
		}
		b.Run(name, func(b *testing.B) {
			book := inboxBook{items: items}
			pass := func() int {
				idx := taskapp.NewInboxTaskIndex()
				for _, task := range tasks {
					idx.Add(task, nil)
				}
				book.mu.Lock()
				defer book.mu.Unlock()
				matches := 0
				if cached {
					book.pruneTaskLinkCacheLocked()
					closes := book.inboxClosesIndexLocked(nil)
					for _, it := range items {
						if idx.Match(book.taskLinkEntryLocked(it).matchItem(), closes) != "" {
							matches++
						}
					}
				} else {
					closes := uncachedInboxClosesIndex(items, nil)
					for _, it := range items {
						if idx.Match(uncachedInboxMatchItem(it), closes) != "" {
							matches++
						}
					}
				}
				return matches
			}
			if got := pass(); got != taskCount {
				b.Fatalf("got %d matches, want %d", got, taskCount)
			}
			b.ReportAllocs()
			for b.Loop() {
				if got := pass(); got != taskCount {
					b.Fatalf("got %d matches, want %d", got, taskCount)
				}
			}
		})
	}
}
