//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/post"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInboxPostDoesNotRepublishDeletedConversation(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		name := "direct post"
		if automatic {
			name = "scheduled completion"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			h := newSpawnHarness(t)
			id := "run-delete"
			h.f.known[id] = true
			h.f.setSessions("server", h.parent, proto.Session{MachineID: "server", SessionID: id, Assistant: true, Status: proto.StatusIdle, LastText: "private-late-report"})
			postedID, _, err := h.s.inbox.posts.Post(ctx, "server", id, post.NewArgs("Saved result", "already saved record", "", "owner asked", ""), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			sc := h.s.schedule().LoadSchedule(ctx)
			sc.Mu.Lock()
			sc.Tasks = append(sc.Tasks, schedule.Task{ID: "scheduled-source", Title: "Latest result", Inbox: schedule.InboxEvery, RunSessionID: id, RunMachineID: "server"})
			sc.Mu.Unlock()
			if err := h.s.deleteConversation(ctx, "server", id); err != nil {
				t.Fatal(err)
			}
			if automatic {
				h.s.inbox.posts.Every(ctx, "server", id)
			} else {
				_, _, err := h.s.inbox.posts.Post(ctx, "server", id, post.NewArgs("Private later title", "private-late-report", "", "late callback", ""), time.Now())
				if convCode(err) != "conversation_deleted" {
					t.Errorf("deleted source accepted another post: %v", err)
				}
			}
			h.s.inbox.Hold()
			saved := h.s.inbox.look().Items()[postedID]
			unchanged := saved != nil && saved.Title == "Saved result" && saved.Summary == "already saved record"
			h.s.inbox.Release()
			if !unchanged {
				t.Fatal("deleted transcript replaced an already saved Inbox result")
			}
			if _, _, err := h.s.inbox.posts.Post(ctx, "server", h.parent.SessionID, post.NewArgs("Live control", "control", "", "owner asked", ""), time.Now()); err != nil {
				t.Fatalf("ordinary conversation blocked: %v", err)
			}
		})
	}
}
