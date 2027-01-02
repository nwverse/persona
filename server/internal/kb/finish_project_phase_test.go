package kb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb/heavydisk"
)

func TestProjectFinishingReadsSettledTimelineWithoutLockReentry(t *testing.T) {
	for _, tc := range []struct {
		name     string
		age      time.Duration
		archived bool
		rezone   bool
		finish   bool
	}{
		{name: "recent active timeline", age: 24 * time.Hour},
		{name: "recent archived timeline", age: 24 * time.Hour, archived: true},
		{name: "recent timeline in another zone", age: 70 * time.Hour, rezone: true},
		{name: "quiet timeline", age: 5 * 24 * time.Hour, finish: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := testEngine(t, nil)
			now := time.Date(2027, time.January, 1, 12, 0, 0, 0, time.UTC)
			old := now.Add(-6 * 24 * time.Hour)
			chat := prChat(t, e, "source", "garden", old)
			chat.State, chat.StateAt = "merged", old
			if err := e.Store.PutChat(chat); err != nil {
				t.Fatal(err)
			}
			zone := time.UTC
			if tc.rezone {
				var err error
				zone, err = time.LoadLocation("Etc/GMT+7")
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := e.Store.Rezone(zone); err != nil {
				t.Fatal(err)
			}
			path := e.Store.path(KindProject, "garden", "log.md")
			if tc.archived {
				path = e.Store.path(KindProject, "garden", "logs", "history.md")
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
			}
			body := logHeader(time.UTC) + fmt.Sprintf("- %s \u00b7 example \u00b7 Synthetic activity\n", now.Add(-tc.age).Format("2006-01-02 15:04"))
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			lock := heavydisk.New(filepath.Join(e.Store.Dir, heavydisk.FileName))
			admission, err := lock.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer admission.End()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ctx = heavydisk.WithPhases(ctx, admission)
			type result struct {
				done []string
				err  error
			}
			completed := make(chan result, 1)
			go func() {
				done, err := e.FinishProjectsWithError(ctx, now, nil)
				completed <- result{done, err}
			}()
			select {
			case got := <-completed:
				if got.err != nil || (len(got.done) == 1) != tc.finish {
					t.Fatalf("finishing result=%v error=%v want finished=%v", got.done, got.err, tc.finish)
				}
			case <-ctx.Done():
				t.Fatal("project finishing did not complete; possible archive lock reentry")
			}
			p, _ := e.Store.Project("garden")
			if (p.Status == "done") != tc.finish {
				t.Fatalf("status=%q want finished=%v", p.Status, tc.finish)
			}
			host, err := heavydisk.New(lock.Path()).Begin(t.Context())
			if err != nil {
				t.Fatalf("finishing retained the disk claim: %v", err)
			}
			host.End()
			for name, mu := range map[string]*sync.Mutex{"metadata": &e.Store.metaMu, "archive": &e.Store.mu} {
				if !mu.TryLock() {
					t.Fatalf("finishing retained the %s mutex", name)
				}
				mu.Unlock()
			}
		})
	}
}

func TestProjectFinishingReacquiresDiskBeforePublication(t *testing.T) {
	e := testEngine(t, nil)
	now := time.Now()
	old := now.Add(-5 * 24 * time.Hour)
	chat := prChat(t, e, "source", "garden", old)
	chat.State, chat.StateAt = "merged", old
	if err := e.Store.PutChat(chat); err != nil {
		t.Fatal(err)
	}
	lock := heavydisk.New(filepath.Join(e.Store.Dir, heavydisk.FileName))
	admission, err := lock.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx := heavydisk.WithPhases(t.Context(), admission)
	var host *heavydisk.Session
	defer func() { host.End() }()
	done, err := e.FinishProjectsWithError(ctx, now, func(string) bool {
		var err error
		host, err = heavydisk.New(lock.Path()).Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return false
	})
	if len(done) != 0 || !errors.Is(err, heavydisk.ErrBusy) || !errors.Is(err, heavydisk.ErrPhase) {
		t.Fatalf("finishing bypassed host exclusion: %v %v", done, err)
	}
	p, _ := e.Store.Project("garden")
	if p.Status != "active" {
		t.Fatalf("host-held project changed: %s", p.Status)
	}
	host.End()
	done, err = e.FinishProjectsWithError(ctx, now, nil)
	if err != nil || len(done) != 1 || done[0] != "garden" {
		t.Fatalf("deferred finishing did not recover: %v %v", done, err)
	}
}
