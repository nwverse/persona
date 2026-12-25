package memrecall_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
)

func TestExecuteToolErrorRecallCapsDedupAndFailOpen(t *testing.T) {
	t.Run("disabled switch makes zero calls", func(t *testing.T) {
		caller := &fakeRecallCaller{}
		reply := memrecall.ExecuteToolErrorRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.ToolErrorInput{
			Enabled:   false,
			SessionID: "sess-1",
			ToolScope: "cli:git",
			ErrorSig:  "fatal_not_a_git_repository",
			Ownership: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true},
		})
		if reply.Antidote != "" || len(caller.snapshot()) != 0 {
			t.Fatalf("disabled switch produced reply=%+v calls=%d", reply, len(caller.snapshot()))
		}
	})

	t.Run("single <=256B antidote deduplicated per session and item", func(t *testing.T) {
		longHint := "Pass -C <repo-root> before git status. " + strings.Repeat("detail ", 50)
		caller := &fakeRecallCaller{
			handle: func(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				if p.Trigger != wire.MemoryRecallTriggerToolError || p.MaxBytes != memrecall.ToolErrorAntidoteMaxBytes {
					t.Fatalf("unexpected tool_error params: %+v", p)
				}
				return wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: "pitfall-git-1", Text: "ignored when do_instead present", DoInstead: longHint, Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork, Kind: wire.MemoryRecallKindToolPitfall},
						{ID: "pitfall-git-2", Text: "second item must not be attached", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork, Kind: wire.MemoryRecallKindToolPitfall},
					},
					TotalBytes: 256,
				}, nil
			},
		}
		ledger := memrecall.NewTurnRecallLedger(8)
		in := memrecall.ToolErrorInput{
			Enabled:   true,
			SessionID: "sess-err",
			ToolScope: "cli:git",
			ErrorSig:  "fatal_not_a_git_repository",
			Ownership: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true, Space: "team-a", Domain: "work"},
		}
		first := memrecall.ExecuteToolErrorRecall(t.Context(), caller, ledger, in)
		if first.ItemID != "pitfall-git-1" || first.Antidote == "" || len(first.Antidote) > memrecall.ToolErrorAntidoteMaxBytes {
			t.Fatalf("first reply invalid: id=%q len=%d text=%q", first.ItemID, len(first.Antidote), first.Antidote)
		}
		// Second identical error in the same session deduplicates pitfall-git-1; pitfall-git-2 could be returned only if caller returns it,
		// so test single-item repeat directly.
		caller.handle = func(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			if len(p.ExcludeIds) != 1 || p.ExcludeIds[0] != "pitfall-git-1" {
				t.Fatalf("exclude_ids missing prior item: %+v", p.ExcludeIds)
			}
			return wire.MemoryRecallResult{
				Items: []wire.MemoryRecallItem{
					{ID: "pitfall-git-1", DoInstead: "Pass -C <repo-root>.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork, Kind: wire.MemoryRecallKindToolPitfall},
				},
				TotalBytes: 32,
			}, nil
		}
		second := memrecall.ExecuteToolErrorRecall(t.Context(), caller, ledger, in)
		if second.Antidote != "" {
			t.Fatalf("duplicate (session, item) was not suppressed: %+v", second)
		}

		// A fresh session still receives the antidote once.
		in.SessionID = "sess-other"
		other := memrecall.ExecuteToolErrorRecall(t.Context(), caller, ledger, in)
		if other.ItemID != "pitfall-git-1" || other.Antidote == "" {
			t.Fatalf("other session should still receive antidote: %+v", other)
		}
	})

	t.Run("timeout fails open with empty reply", func(t *testing.T) {
		caller := &fakeRecallCaller{
			handle: func(ctx context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				<-ctx.Done()
				return wire.MemoryRecallResult{}, ctx.Err()
			},
		}
		start := time.Now()
		reply := memrecall.ExecuteToolErrorRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.ToolErrorInput{
			Enabled:   true,
			SessionID: "sess-slow",
			ToolScope: "cli:go",
			ErrorSig:  "exit_status_1",
			Ownership: memrecall.SpaceOwnership{OwnerPersonal: true, SpaceKnown: true},
			Timeout:   20 * time.Millisecond,
		})
		if reply.Antidote != "" || time.Since(start) > 500*time.Millisecond {
			t.Fatalf("slow tool_error did not fail open promptly: reply=%+v elapsed=%s", reply, time.Since(start))
		}
	})
}
