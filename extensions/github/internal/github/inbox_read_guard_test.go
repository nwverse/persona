package github

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The two-round read inference restored from the built-in connector: a thing is read on GitHub only after two
// consecutive list reads that would have had its notification, and a CI follow-up moving the thing past its
// notification protects it (#2149).

const readGuardThread = "example-org/example-repo#7"

const issue7JSON = `{"title":"Example bug","state":"open","user":{"login":"bob"},"body":"出错了","html_url":"https://github.com/example-org/example-repo/issues/7","comments":0}`

func issue7Notification(at time.Time) string {
	return note("7", "assign", "Issue", "https://api.github.com"+api7, at.Format(time.RFC3339))
}

func mustMark(t *testing.T, c *Connector, thread string) *readMark {
	t.Helper()
	c.inbox.mu.Lock()
	defer c.inbox.mu.Unlock()
	m := c.inbox.marks[thread]
	if m == nil {
		t.Fatalf("no read mark for %s: %+v", thread, c.inbox.things)
	}
	return m
}

func pollFull(t *testing.T, c *Connector) {
	t.Helper()
	c.inbox.fullAt = time.Time{} // the timer is not due: force the whole list, as a 10-minute scan does
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// A CI item the follow-up check moved to a later failed run (GitHub sent no notification of it) stays unread
// through repeated complete scans that no longer return its notification (#2149).
func TestReadGuardCIFollowUpKeepsItemUnread(t *testing.T) {
	oldRecheck := ciRecheck
	ciRecheck = 0
	t.Cleanup(func() { ciRecheck = oldRecheck })
	now := time.Now().UTC().Truncate(time.Second)
	notified, later := now.Add(-3*time.Hour), now.Add(-time.Hour)
	const thread = "ci:example-org/example-repo@main"

	f := &fakeCI{branches: map[string]bool{"main": true}}
	f.noteAt("31", "CI workflow run failed for main branch", "example-org/example-repo", notified)
	c := f.server(t)
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	th := things(t, c)[thread]
	if th.At != notified || th.Read {
		t.Fatalf("first poll: at %v read %v", th.At, th.Read)
	}

	f.mu.Lock()
	f.runs = map[string]string{"main": "[" + runJSON("CI", "completed", "failure", later) + "]"}
	f.mu.Unlock()
	if !c.followUpCI(context.Background()) {
		t.Fatal("follow-up did not fold in the later run")
	}
	th = things(t, c)[thread]
	if th.Read || !th.At.Equal(later) {
		t.Fatalf("follow-up: read %v at %v", th.Read, th.At)
	}
	ciRecheck = oldRecheck

	// The notification is gone from GitHub's unread list; every scan is complete but the thing's At is past the
	// notification's updated_at, so the miss never counts.
	f.mu.Lock()
	f.notifications = nil
	f.mu.Unlock()
	for i := range 3 {
		pollFull(t, c)
		th = things(t, c)[thread]
		if th.Read || !th.At.Equal(later) {
			t.Fatalf("scan %d marked the later-run item read: %+v", i+1, th)
		}
		if m := mustMark(t, c, thread); m.missing != 0 || !m.notified.Equal(notified) {
			t.Fatalf("scan %d mark: %+v", i+1, m)
		}
	}
}

// The first complete scan missing a thing counts once and forces the next poll to read without the window and
// validator; a thing that reappears resets the count, while two consecutive misses mark it read.
func TestReadGuardTwoRoundsUnsureAndReappear(t *testing.T) {
	now, _ := time.Parse(time.RFC3339, t2)
	for _, tc := range []struct {
		name     string
		reappear bool
	}{
		{"two misses mark read", false},
		{"reappear resets the count", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeNotifications{prs: map[string]string{api7: issue7JSON}}
			f.notifications = "[" + issue7Notification(now.Add(-2*time.Hour)) + "]"
			c := f.server(t)
			clock := now
			c.now = func() time.Time { return clock }
			pollInbox(t, c)

			f.mu.Lock()
			f.notifications = "[]"
			f.mu.Unlock()
			clock = clock.Add(fullEvery + time.Minute)
			pollInbox(t, c) // the timer's full scan: first miss
			if th := things(t, c)[readGuardThread]; th.Read {
				t.Fatal("first missing scan marked the thing read")
			}
			if m := mustMark(t, c, readGuardThread); m.missing != 1 {
				t.Fatalf("missing count = %d, want 1", m.missing)
			}
			if !c.inbox.unsure() {
				t.Fatal("unsure should be true after the first miss")
			}

			if tc.reappear {
				f.mu.Lock()
				f.notifications = "[" + issue7Notification(now.Add(-2*time.Hour)) + "]"
				f.mu.Unlock()
			}
			f.mu.Lock()
			f.queries, f.sinceSeen = nil, nil
			f.mu.Unlock()
			pollInbox(t, c) // same clock: unsure, so no since/If-Modified-Since
			f.mu.Lock()
			queries, validators := append([]string{}, f.queries...), append([]string{}, f.sinceSeen...)
			f.mu.Unlock()
			if strings.Contains(strings.Join(queries, " "), "since=") || strings.Join(validators, "") != "" {
				t.Fatalf("unsure poll sent a conditional request: queries=%v headers=%v", queries, validators)
			}
			if tc.reappear {
				if th := things(t, c)[readGuardThread]; th.Read {
					t.Fatal("a reappeared notification must keep the thing unread")
				}
				if m := mustMark(t, c, readGuardThread); m.missing != 0 || c.inbox.unsure() {
					t.Fatalf("reappear did not reset the miss: %+v unsure=%v", m, c.inbox.unsure())
				}
				return
			}
			if th := things(t, c)[readGuardThread]; !th.Read {
				t.Fatal("second consecutive miss did not mark the thing read")
			}
		})
	}
}

// GitHub pages by offset, not from a snapshot: the user reads the newest notification between page 1 and page 2,
// shifting the target out of every page served. One miss does not mark it read; the unsure full scan finds it.
func TestReadGuardOffsetShiftMissThenReappears(t *testing.T) {
	targetAt := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	newer := noise(50) // 2026-11-02T10:00:00Z, newer than the target
	f := &fakeNotifications{prs: map[string]string{api7: issue7JSON}}
	list := append(newer, issue7Notification(targetAt))
	f.notifications = "[" + strings.Join(list, ",") + "]"
	c := f.server(t)
	clock := targetAt.Add(3 * time.Hour)
	c.now = func() time.Time { return clock }
	pollInbox(t, c)

	list = append(newer, issue7Notification(targetAt))
	f.notifications = "[" + strings.Join(list, ",") + "]"
	f.afterPage1 = func() {
		list = list[1:] // the newest notification was read while the poll was between pages
		f.notifications = "[" + strings.Join(list, ",") + "]"
	}
	pollFull(t, c)
	f.afterPage1 = nil
	if th := things(t, c)[readGuardThread]; th.Read {
		t.Fatal("the offset-shifted thing was marked read from one incomplete paging round")
	}
	if m := mustMark(t, c, readGuardThread); m.missing != 1 {
		t.Fatalf("missing count = %d, want 1", m.missing)
	}
	if !c.inbox.unsure() {
		t.Fatal("the offset miss should force an unconditional full scan")
	}

	pollInbox(t, c) // unsure reads the whole list: the target is back on page 1
	if th := things(t, c)[readGuardThread]; th.Read {
		t.Fatal("the reappeared thing was marked read")
	}
	if m := mustMark(t, c, readGuardThread); m.missing != 0 {
		t.Fatalf("reappear did not reset the miss: %+v", m)
	}
}

// On an incomplete list (page cap or a failed page), only a notification newer than the oldest read is counted
// missing; an older one is never counted, because it could simply be past the pages read.
func TestReadGuardIncompleteListOldestWatermark(t *testing.T) {
	targetAt := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)

	t.Run("older than the page cap is not counted", func(t *testing.T) {
		f := &fakeNotifications{prs: map[string]string{api7: issue7JSON}}
		f.notifications = "[" + issue7Notification(targetAt) + "]"
		c := f.server(t)
		pollInbox(t, c)
		f.notifications = "[" + strings.Join(noise(600), ",") + "]"
		pollFull(t, c)
		if th := things(t, c)[readGuardThread]; th.Read {
			t.Fatal("older notification beyond the page cap marked read")
		}
		if m := mustMark(t, c, readGuardThread); m.missing != 0 {
			t.Fatalf("older notification counted missing: %+v", m)
		}
	})

	t.Run("older than the oldest read after a failed page is not counted", func(t *testing.T) {
		f := &fakeNotifications{prs: map[string]string{api7: issue7JSON}}
		f.notifications = "[" + issue7Notification(targetAt) + "]"
		c := f.server(t)
		pollInbox(t, c)
		f.failPage = 2
		f.notifications = "[" + strings.Join(noise(120), ",") + "]"
		pollFull(t, c)
		if m := mustMark(t, c, readGuardThread); m.missing != 0 {
			t.Fatalf("older notification counted after page failure: %+v", m)
		}
	})

	t.Run("newer than oldest read counts despite the cap", func(t *testing.T) {
		defer func(n int) { notificationPages = n }(notificationPages)
		notificationPages = 2
		f := &fakeNotifications{prs: map[string]string{api7: issue7JSON}}
		f.notifications = "[" + issue7Notification(targetAt) + "]"
		c := f.server(t)
		pollInbox(t, c)

		olderAt := targetAt.Add(-time.Hour)
		older := make([]string, 200)
		for i := range older {
			older[i] = note("o"+strconv.Itoa(i), "subscribed", "Issue",
				"https://api.github.com/repos/example-org/example-repo/issues/"+strconv.Itoa(200+i),
				olderAt.Format(time.RFC3339))
		}
		list := append(noise(50), issue7Notification(targetAt))
		list = append(list, older...)
		f.notifications = "[" + strings.Join(list, ",") + "]"
		f.afterPage1 = func() {
			list = list[1:] // shift the target out of the page already served
			f.notifications = "[" + strings.Join(list, ",") + "]"
		}
		pollFull(t, c)
		f.afterPage1 = nil
		if th := things(t, c)[readGuardThread]; th.Read {
			t.Fatal("the watermark-listed miss must not mark read in one round")
		}
		if m := mustMark(t, c, readGuardThread); m.missing != 1 {
			t.Fatalf("missing count = %d, want 1 (notification newer than the oldest read)", m.missing)
		}
	})
}

// A thing restored from disk has no in-memory mark: even complete scans that omit its notification must not infer
// it read. The marks map is never serialized.
func TestReadGuardRestoredThingHasNoMark(t *testing.T) {
	dir := t.TempDir()
	clock := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	f := &fakeNotifications{prs: map[string]string{api7: issue7JSON}}
	f.notifications = "[" + issue7Notification(time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)) + "]"
	c := f.server(t).WithDataDir(dir)
	c.now = func() time.Time { return clock }
	pollInbox(t, c)
	mustMark(t, c, readGuardThread)

	raw, err := os.ReadFile(filepath.Join(dir, inboxFile))
	if err != nil {
		t.Fatal(err)
	}
	var snapshot map[string]json.RawMessage
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	if _, ok := snapshot["marks"]; ok {
		t.Fatalf("read marks were serialized: %s", raw)
	}

	f.mu.Lock()
	f.notifications = "[]"
	f.mu.Unlock()
	restarted := f.server(t).WithDataDir(dir)
	restarted.now = func() time.Time { return clock }
	for i := range 2 {
		restarted.inbox.fullAt = time.Time{}
		if _, _, err := restarted.poll(context.Background()); err != nil {
			t.Fatal(err)
		}
		th, ok := things(t, restarted)[readGuardThread]
		if !ok || th.Read {
			t.Fatalf("scan %d: restored thing inferred read or dropped: %+v ok=%v", i+1, th, ok)
		}
	}
	restarted.inbox.mu.Lock()
	marks := len(restarted.inbox.marks)
	restarted.inbox.mu.Unlock()
	if marks != 0 {
		t.Fatalf("restored connector must not invent marks without a fresh notification: %d", marks)
	}
}
