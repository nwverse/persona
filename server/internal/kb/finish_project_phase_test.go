package kb

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb/heavydisk"
)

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
