package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/boundthread"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const firstWorkspaceOp = "293aabae-a0cc-4a80-8097-cb2b5bbedbd0"
const otherWorkspaceOp = "3a92eb31-a963-40e7-a4fa-79b981927193"

func workspaceTurnFixture(t *testing.T) (*Manager, context.Context, WorkspaceIntent, *db.DB) {
	t.Helper()
	manager, ctx, source := workspaceFixture(t)
	store, managerID := tokenRecordOn(t)
	if err := store.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	manager.store, manager.opts.ManagerID = store, managerID
	installed := manager.extensions.reg.GetExact(source.Record.ID)
	installed.Record.UpdatedAt = installed.Record.InstalledAt
	installed.Record.Manifest = json.RawMessage(`{}`)
	if err := store.PutExtension(ctx, installed.Record); err != nil {
		t.Fatal(err)
	}
	target, err := manager.ValidateWorkspaceIntent(ctx, manager.extensions.reg.SnapshotExact(source.Record.ID), "lists", json.RawMessage(listIntent))
	if err != nil {
		t.Fatal(err)
	}
	manager.opts.WorkspaceTurns = workspaceTurnHost(store, proto.Launcher{Name: "local", Agent: "claude", Source: "path"})
	return manager, ctx, target, store
}

func workspaceTurnHost(store *db.DB, launcher proto.Launcher) func() WorkspaceTurns {
	return func() WorkspaceTurns {
		return startops.NewWorkspaceTurns(store, func(context.Context) (string, string) { return "machine", launcher.Name },
			func(context.Context, string) ([]assistantwire.ConfiguredLauncher, error) {
				return []assistantwire.ConfiguredLauncher{{Launcher: launcher}}, nil
			}, func() string { return "root-" + randomHex(12) }, nil)
	}
}

func TestWorkspaceFirstTurnConcurrent(t *testing.T) {
	for _, test := range []struct {
		name, id, text string
		want           error
	}{
		{"replay", firstWorkspaceOp, "Compare", nil},
		{"changed", firstWorkspaceOp, "Different", startops.ErrWorkspaceOperationReused},
		{"competing", otherWorkspaceOp, "Compare", db.ErrExtensionBindingConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			manager, ctx, target, store := workspaceTurnFixture(t)
			other := withPrincipal(ctx, principal{Hub: "owner-hub", ID: "second-device", Role: roleFull})
			type result struct {
				row *db.AssistantTurn
				ref *assistantwire.SessionRef
				err error
			}
			results := make(chan result, 2)
			start := make(chan struct{})
			send := func(ctx context.Context, id, text string) {
				<-start
				row, ref, err := manager.SendWorkspaceFirstTurn(ctx, target, id, text)
				results <- result{row, ref, err}
			}
			go send(ctx, firstWorkspaceOp, "Compare")
			go send(other, test.id, test.text)
			close(start)
			winner, second := <-results, <-results
			if winner.err != nil {
				winner, second = second, winner
			}
			if winner.err != nil || winner.row == nil || winner.row.State != "queued" || !errors.Is(second.err, test.want) {
				t.Fatalf("admissions: %+v, %+v", winner, second)
			}
			if test.want == nil && (second.row == nil || second.row.ID != winner.row.ID || second.row.DeviceID != winner.row.DeviceID || string(second.row.Input) != string(winner.row.Input)) {
				t.Fatal("replay did not return the original receipt")
			}
			status, root, _, err := manager.ResolveWorkspaceConversation(other, target)
			if err != nil || status != boundthread.StatusActive() || root == nil {
				t.Fatalf("first tool lookup: %v, %v, %v", status, root, err)
			}
			if test.want == db.ErrExtensionBindingConflict && (second.row != nil || second.ref == nil || *second.ref != *root) {
				t.Fatalf("loser lost its conflict target: %+v", second)
			}
			if err := store.Transaction(ctx, func(tx pgx.Tx) error {
				for _, table := range []string{"assistant_turn_queue", "logical_conversations", "conversation_segments", "extension_conversation_bindings"} {
					var count int
					if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&count); err != nil || count != 1 {
						t.Errorf("%s has %d rows, %v", table, count, err)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			claim, err := store.ClaimAssistantTurn(ctx)
			if err != nil || claim == nil || claim.ID != winner.row.ID {
				t.Fatalf("claim: %v, %v", claim, err)
			}
			var input struct{ Workspace db.ExtensionTurnInput }
			if err := json.Unmarshal(claim.Input, &input); err != nil {
				t.Fatal(err)
			}
			params, err := manager.opts.WorkspaceTurns().(startops.WorkspaceTurns).Prepare(ctx, input.Workspace, claim.ID)
			if err != nil || params.Main || params.NewSessionID != root.SessionID || params.MachineID != root.MachineID || params.ClientMsgID != claim.ID || !params.RequireLauncher {
				t.Fatalf("reserved start: %+v, %v", params, err)
			}
			if err := store.SettleAssistantTurn(ctx, *claim, "done", json.RawMessage(`{"session":{}}`), 0); err != nil {
				t.Fatal(err)
			}
			replay, _, err := manager.SendWorkspaceFirstTurn(other, target, claim.ID, params.Text)
			if err != nil || replay == nil || replay.State != "done" || replay.Input != nil {
				t.Fatalf("settled replay: %v, %v", replay, err)
			}
			if extra, err := store.ClaimAssistantTurn(ctx); err != nil || extra != nil {
				t.Fatalf("extra dispatch: %v, %v", extra, err)
			}
		})
	}
}

func TestWorkspaceFirstTurnRequiresAuthorityAndStableIdentity(t *testing.T) {
	manager, ctx, target, store := workspaceTurnFixture(t)
	if !manager.WorkspaceStartAvailable(ctx, target) {
		t.Fatal("native launcher unavailable")
	}
	for _, other := range []context.Context{t.Context(), withPrincipal(ctx, principal{Hub: "other", Role: roleFull, ID: "device"})} {
		if _, _, err := manager.SendWorkspaceFirstTurn(other, target, firstWorkspaceOp, "Compare"); !errors.Is(err, errWorkspaceUnavailable) {
			t.Fatalf("untrusted send: %v", err)
		}
	}
	for _, launcher := range []proto.Launcher{{Name: "codex", Agent: "codex"}, {Name: "remote", Agent: "claude", Assistant: true}, {Name: "other", Source: "runtime"}} {
		manager.opts.WorkspaceTurns = workspaceTurnHost(store, launcher)
		if manager.WorkspaceStartAvailable(ctx, target) {
			t.Fatalf("advertised %s", launcher.Name)
		}
		if _, _, err := manager.SendWorkspaceFirstTurn(ctx, target, firstWorkspaceOp, "Compare"); !errors.Is(err, startops.ErrWorkspaceStartUnavailable) {
			t.Fatalf("unsupported start: %v", err)
		}
	}
	manager.opts.WorkspaceTurns = workspaceTurnHost(store, proto.Launcher{Name: "local", Agent: "claude"})
	changed := target.installed.Record
	changed.UpdatedAt = changed.UpdatedAt.Add(time.Second)
	if err := store.PutExtension(ctx, changed); err != nil {
		t.Fatal(err)
	}
	if _, _, err := manager.SendWorkspaceFirstTurn(ctx, target, firstWorkspaceOp, "Compare"); !errors.Is(err, db.ErrExtensionBindingConflict) {
		t.Fatalf("stale installation: %v", err)
	}
	if row, err := store.AssistantTurn(ctx, firstWorkspaceOp); err != nil || row != nil {
		t.Fatalf("unauthorized receipt: %v, %v", row, err)
	}
}
