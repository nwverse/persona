//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
)

// Admit without starting the queue goroutine: the test controls exactly when the worker retries.
func admitDefaultTurn(t *testing.T, s *Service, id, thread string, tags ...string) *channelDelivery {
	t.Helper()
	a, err := s.admitChannelMessage(t.Context(), "examplechat", channel.Message{ID: id, Thread: thread, Text: "Request " + id, DefaultTags: tags}, "")
	if err != nil || a == nil {
		t.Fatalf("admit %q: %v", id, err)
	}
	return &channelDelivery{store: a.store, sequence: a.seq, key: a.reservation.key}
}

func TestChannelSettlementPostgresLostCommitAndRead(t *testing.T) {
	for _, kind := range []string{"first-turn", "folded-live-run"} {
		t.Run(kind, func(t *testing.T) {
			worker, _, c := defaultsPostgres(t)
			s, f, node := admissionChannelService(t, true, worker)
			t.Cleanup(func() { _ = s.forgetChannelTurns("examplechat") })
			close(node.release)
			fold := kind == "folded-live-run"
			if fold {
				// Both continuations carry distinct client message IDs. The first one is actually being watched
				// when the second one's transaction transfers ownership of that reply and message ID.
				registerAssistantSession(f, "s1")
				if !s.seedThreadBinding("examplechat", "topic", "server", "s1") {
					t.Fatal("could not seed the bound conversation")
				}
				older := admitDefaultTurn(t, s, "older", "topic")
				if err := s.deliverChannelAdmission(t.Context(), older); err != nil {
					t.Fatal(err)
				}
				waitUntil(t, func() bool { _, live := s.channelRunByID("examplechat_older"); return live != nil })
			}
			d := admitDefaultTurn(t, s, "lost", "topic", "ordinary")
			var dropped bool
			worker.afterSet = func() { dropped = true; worker.loseRead.Store(d.sequence) }
			worker.loseReply = true
			err := s.deliverChannelAdmission(t.Context(), d)
			if !dropped || worker.loseRead.Load() != 0 {
				t.Fatalf("did not lose both the committed write response and its immediate receipt read: %v", err)
			}
			snapshot := func() defaultRows { return observedDefaults(t, c, d.sequence) }
			checkOwner := func(r *channel.Run) {
				t.Helper()
				if r == nil || r.ID != "examplechat_lost" || r.MachineID != "server" || r.SessionID != "s1" || r.ReplyTo != "lost" {
					t.Fatalf("wrong owner of the committed reply: %+v", r)
				}
				if fold && (len(r.Folded) != 1 || r.Folded[0].ReplyTo != "older" || !slices.Equal(r.MsgIDs, []string{"examplechat-older", "examplechat-lost"})) {
					t.Fatalf("committed fold lost its earlier reply or message identity: %+v", r)
				}
			}
			checkDurable := func(row defaultRows) {
				t.Helper()
				row.checkThread(t, "topic", "server", "s1")
				state := row.channelState(t)
				anchor, found := state.ChannelAnchor.Lookup("server", "s1")
				if !found || anchor.Contribution != "examplechat" || anchor.ReplyTo != "lost" || anchor.Sequence != d.sequence {
					t.Fatalf("wrong durable reply anchor: found=%t anchor=%+v", found, anchor)
				}
				runs := state.Runs
				if row.state != assistantwire.ChannelDelivered || row.payload != "" || row.checkpoint != "" || len(runs) != 1 {
					t.Fatalf("delivered receipt has state %q, payload=%t checkpoint=%t and %d durable reply owners, want one", row.state, row.payload != "", row.checkpoint != "", len(runs))
				}
				checkOwner(runs[0])
			}
			committed := snapshot()
			checkDurable(committed)

			// This admission writes both whole settings rows before the original worker gets another turn.
			other := admitDefaultTurn(t, s, "fresh", "independent")
			after := snapshot()
			observedDefaults(t, c, other.sequence).checkThread(t, "independent", "", "")
			if after.receipt != committed.receipt || after.prefsRevision <= committed.prefsRevision || after.stateRevision <= committed.stateRevision || !slices.Contains(after.channelState(t).Seen["examplechat"], "fresh") {
				t.Fatal("the independent admission did not advance both settings rows alongside its seen ID")
			}
			checkDurable(after)
			replay := snapshot()
			if err := s.deliverChannelAdmission(t.Context(), d); err != nil {
				t.Fatalf("terminal receipt replay: %v", err)
			}
			if replay != snapshot() {
				t.Fatal("terminal replay changed a durable receipt, setting, or revision")
			}
			if runs := s.channelRuns("examplechat"); len(runs) != 1 {
				t.Fatalf("retry left %d reply owners in memory, want one", len(runs))
			} else {
				checkOwner(&runs[0])
			}
			if got := boundThread(s, "topic"); got != "s1" {
				t.Errorf("in-memory binding = %q, want s1", got)
			}
			if fold {
				waitUntil(t, func() bool {
					s.chans.mu.Lock()
					defer s.chans.mu.Unlock()
					return s.chans.live["examplechat_older"] == nil
				})
			}
			waitUntil(t, func() bool {
				_, live := s.channelRunByID("examplechat_lost")
				return live != nil
			})
			checkDurable(snapshot())
			f.mu.Lock()
			defer f.mu.Unlock()
			var ids []string
			for _, call := range f.sentOnce {
				id, _ := call["client_msg_id"].(string)
				ids = append(ids, id)
			}
			if fold && (node.starts.Load() != 0 || !slices.Equal(ids, []string{"examplechat-older", "examplechat-lost"})) || !fold && (node.starts.Load() != 1 || len(ids) != 0) {
				t.Fatalf("duplicate or missing node dispatch: starts=%d continuation IDs=%v", node.starts.Load(), ids)
			}
		})
	}
}

func TestChannelDefaultsPostgresDeletionWins(t *testing.T) {
	for _, tc := range []struct {
		name, machine    string
		during, existing bool
	}{
		{"before-settlement-alias", "old-server", false, false},
		{"during-settlement-absent-alias", "old-server", true, false},
		{"during-settlement-existing-ledger", "server", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker, deleter, c := defaultsPostgres(t)
			ctx := t.Context()
			f, node := newThreadAdmissionHub(true)
			close(node.release)
			fleet := grouptest.Inventory("server", "m1").Fleet("server", "old-server")
			s := withSettings(t, f, New(Options{Hub: node, Devices: fleet, Store: func() Store { return worker }, Logf: testLogf(t)}))
			t.Cleanup(func() { _ = s.forgetChannelTurns("examplechat") })
			d := admitDefaultTurn(t, s, "deleted", "topic", "ordinary")
			// Pause after the real node dispatch and durable checkpoint, but before opening the default-tag
			// proposal. Retain the execution result just as the worker does while retrying settlement.
			d.row = channelReceipt(t, worker, d.sequence)
			run, err := s.executeChannelAdmission(ctx, s.storedThreadBindingForTest("examplechat", "topic"), d)
			if err != nil || run == nil || run.MachineID != "server" || run.SessionID != "s1" || node.starts.Load() != 1 {
				t.Fatalf("first turn did not reach the node once: run=%+v err=%v starts=%d", run, err, node.starts.Load())
			}
			d.result = &channelDeliveryResult{state: assistantwire.ChannelDelivered, run: run}
			snapshot := func() defaultRows { return observedDefaults(t, c, d.sequence) }
			before := snapshot()
			before.checkThread(t, "topic", "", "")
			if before.state != assistantwire.ChannelAccepted || before.payload == "" || before.checkpoint == "" || len(before.channelState(t).Runs) != 0 {
				t.Fatal("expected a checkpointed first turn with no assigned run")
			}
			putDeletion := func(machine, id string) {
				t.Helper()
				raw, err := json.Marshal(deletedConversation{Machine: machine, ID: id, At: time.Now().UTC()})
				if err != nil {
					t.Fatal(err)
				}
				if err := deleter.PutConversationDeletion(ctx, machine, id, raw); err != nil {
					t.Fatal(err)
				}
			}
			if tc.existing {
				putDeletion("server", "another-session")
			} else if _, err := c.Exec(ctx, `DELETE FROM settings WHERE key=$1 AND value='{}'::jsonb`, db.ConversationDeletionsKey); err != nil {
				t.Fatal(err)
			}
			rev, found, err := deleter.SettingWithRevision(ctx, db.ConversationDeletionsKey, new(json.RawMessage))
			if err != nil || found != tc.existing || (rev > 0) != tc.existing {
				t.Fatalf("wrong initial deletion ledger: revision=%d found=%t err=%v", rev, found, err)
			}
			deleteTarget := func() { putDeletion(tc.machine, "s1") }
			if tc.during {
				// A separate transaction commits only the deletion. The profile and tag book have not changed,
				// so comparing just those inputs cannot protect this settlement, even when both are present.
				worker.beforeSet = sync.OnceFunc(deleteTarget)
			} else {
				deleteTarget()
			}
			err = s.deliverChannelAdmission(ctx, d)
			if errors.Is(err, errChannelAdmissionChanged) {
				if mid := snapshot(); mid != before {
					t.Fatal("refused stale settlement changed its receipt, tags, binding or runs")
				}
				err = s.deliverChannelAdmission(ctx, d)
			}
			final := snapshot()
			final.checkThread(t, "topic", "", "")
			if err != nil || final.state != assistantwire.ChannelFailed || final.payload != "" || final.checkpoint != "" || len(final.channelState(t).Runs) != 0 || final.bookJSON != before.bookJSON {
				t.Fatalf("deleted conversation must fail terminally without restoring defaults or a run: state=%q runs=%d tags=%s err=%v", final.state, len(final.channelState(t).Runs), final.bookJSON, err)
			}
			if _, found, err := deleter.ConversationDeletion(ctx, tc.machine, "s1"); err != nil || !found {
				t.Fatalf("target tombstone did not commit: found=%t err=%v", found, err)
			}
			if tc.machine != "server" {
				if _, found, err := deleter.ConversationDeletion(ctx, "server", "s1"); err != nil || found {
					t.Fatalf("expected an alias-only tombstone: canonical found=%t err=%v", found, err)
				}
			}
			if err := s.deliverChannelAdmission(ctx, d); err != nil || snapshot() != final || node.starts.Load() != 1 {
				t.Fatalf("terminal deletion replay wrote or dispatched again: starts=%d err=%v", node.starts.Load(), err)
			}
		})
	}
}
