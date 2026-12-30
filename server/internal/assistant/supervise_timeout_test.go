//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/orphans/orphantest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func queuedSideOrphan(t *testing.T) (*Service, *fakeHub, Todo) { return queuedSideOrphanOn(t, nil) }

func queuedSideOrphanOn(t *testing.T, st Store) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f := newQuietServiceOn(t, st)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	ctx := context.Background()
	f.mu.Lock()
	f.known["conv2"] = true
	f.mu.Unlock()
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	task, err := s.createTodo(ctx, "Worker disappeared", "Verify supervisor escalation", "conv2", "")
	requireSupervisionOK(t, err)
	requireSupervisionOK(t, s.superviseTodo(ctx, task.ID, "conv2", []string{"Verified"}, 0))
	orphantest.Look(&s.orphans).SetObservation(task.ID, orphanClosed, time.Time{}, time.Time{}, "worker-gone")
	g := superviseSignal{Todo: task.ID, Kind: sigOrphaned, Key: "worker-gone", Orphan: orphanClosed, Detail: "worker closed", At: time.Now()}
	s.updateSupervisePending(func(pending map[string]superviseSignal) { pending[g.id()] = g })
	failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv2", []superviseSignal{g}, "", time.Now(), time.Time{}), "orphan digest was not admitted")
	failSupervisionIf(t, s.queuedFor("conv2") != 1, "expected one durable side-supervisor digest")
	return s, f, todoNow(s, task.ID)
}

func ageQueuedSideDigest(t *testing.T, s *Service, age time.Duration) {
	t.Helper()
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	q := s.relays.st.Queue["conv2"]
	failSupervisionIf(t, len(q) != 1, "side queue has %d messages", len(q))
	q[0].QueuedAt = time.Now().Add(-age).UTC()
	s.relays.st.Queue["conv2"] = q
	requireSupervisionOK(t, s.saveRelayLocked())
}

func TestMissingSupervisorEscalatesQueuedOrphanAfterTimeout(t *testing.T) {
	for _, name := range []string{"original", "USM04", "its latest turn was refused for safety"} {
		t.Run(name, func(t *testing.T) {
			s, f, todo := queuedSideOrphan(t)
			if name == "USM04" {
				spaceSupervised(s, "space-alpha", "conv2")
			}
			main := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			f.setSessions("server", main)
			if strings.HasPrefix(name, "its") {
				f.setSessions("server", main, proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusDone, TurnError: "The model's safeguards flagged this request."})
				if s.drainHeldRelays(context.Background(), time.Now()); s.queuedFor("conv2") != 1 {
					t.Fatal("taken from the supervisor before the usual wait")
				}
			}
			ageQueuedSideDigest(t, s, 31*time.Minute)
			s.drainHeldRelays(context.Background(), time.Now())
			if s.queuedFor("conv1") == 0 && len(f.notices()) == 0 {
				t.Fatalf("missing supervisor kept the only copy: side=%d main=%d notices=%q", s.queuedFor("conv2"), s.queuedFor("conv1"), f.notices())
			}
			if s.queuedFor("conv1") > 0 {
				drainQueuedDigest(t, s, f)
			}
			notices, wantDetail := f.notices(), "私密空间"
			if name == "USM04" {
				wantDetail = "orphaned"
			}
			failSupervisionIf(t, len(notices) != 1 || !strings.Contains(notices[0], todo.ID) || !strings.Contains(notices[0], "signal=decide") || !strings.Contains(notices[0], wantDetail) || !strings.Contains(notices[0], "主管对话"), "notices=%q", notices)
			failSupervisionIf(t, s.queuedFor("conv2") != 0 || len(f.noticesTo("conv2")) != 0, "duplicate on conv2")
			requireSupervisionEqual(t, todoNow(s, todo.ID).Supervision.Supervisor, "conv2", "ownership changed to %q")
		})
	}
}

func TestSupervisorTimeoutKeepsFreshWorkingUnknownAndNoMainQueues(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		age                      time.Duration
		working, unknown, noMain bool
	}{{"fresh queue", time.Minute, false, false, false}, {"working supervisor", 31 * time.Minute, true, false, false}, {"unknown session inventory", 31 * time.Minute, false, true, false}, {"no main conversation", 31 * time.Minute, false, false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _ := queuedSideOrphan(t)
			ageQueuedSideDigest(t, s, tc.age)
			list := []proto.Session{{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}}
			if tc.working {
				list = append(list, proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
			}
			f.setSessions("server", list...)
			if tc.unknown {
				f.answerNode(DeviceSessionsList, func(_ string, _ json.RawMessage) (any, error) { return nil, errors.New("synthetic unavailable session inventory") })
			}
			if tc.noMain {
				setSettings(t, s, func(v *Settings) { v.Main = "" })
			}
			s.drainHeldRelays(context.Background(), time.Now())
			failSupervisionIf(t, s.queuedFor("conv2") != 1 || s.queuedFor("conv1") != 0 || len(f.notices()) != 0, "queue changed: side=%d main=%d", s.queuedFor("conv2"), s.queuedFor("conv1"))
		})
	}
}

func TestSupervisorTimeoutLeavesUnresolvedDeliveries(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*relayMsg)
	}{{"tried", func(m *relayMsg) { m.TriedAt = time.Now().Add(-time.Minute) }}, {"doubted", func(m *relayMsg) { m.DoubtedAt = time.Now().Add(-time.Minute) }}, {"withdrawn", func(m *relayMsg) { m.Withdrawn = true }}} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _ := queuedSideOrphan(t)
			ageQueuedSideDigest(t, s, 31*time.Minute)
			s.relays.mu.Lock()
			before := s.relays.st.Queue["conv2"][0]
			tc.mutate(&before)
			s.relays.st.Queue["conv2"][0] = before
			err := s.saveRelayLocked()
			s.relays.mu.Unlock()
			requireSupervisionOK(t, err)
			f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
			s.drainHeldRelays(context.Background(), time.Now())
			s.relays.mu.Lock()
			queue := s.relays.st.Queue["conv2"]
			unchanged := len(queue) == 1 && queue[0] == before
			s.relays.mu.Unlock()
			failSupervisionIf(t, !unchanged || s.queuedFor("conv1") != 0 || len(f.notices()) != 0, "unresolved delivery rerouted")
		})
	}
}

func TestSupervisorTimeoutMovesOnlyAgedStructuredMessage(t *testing.T) {
	s, f, _ := queuedSideOrphan(t)
	ageQueuedSideDigest(t, s, 31*time.Minute)
	freshSignals := []superviseSignal{{Todo: onlyTodo(s).ID, Kind: sigInterrupted, Key: "fresh", Detail: "fresh interruption", At: time.Now()}}
	requireSupervisionOK(t, supervisionEditError(s.queueRelayDurable("conv2", relayMsg{From: "supervise", Tool: superviseTool, Text: "fresh", Signals: encodeDigestSignals(freshSignals), At: time.Now()})))
	s.relays.mu.Lock()
	prefix := relayMsg{From: "owner", Tool: askAnswerTool, Text: "keep this answer", At: time.Now().UTC().Round(0), QueuedAt: time.Now().UTC().Round(0), Owner: true}
	s.relays.st.Queue["conv2"] = append([]relayMsg{prefix}, s.relays.st.Queue["conv2"]...)
	err := s.saveRelayLocked()
	s.relays.mu.Unlock()
	requireSupervisionOK(t, err)
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	s.drainHeldRelays(context.Background(), time.Now())
	if s.queuedFor("conv1") > 0 {
		drainQueuedDigest(t, s, f)
	}
	s.relays.mu.Lock()
	side := append([]relayMsg(nil), s.relays.st.Queue["conv2"]...)
	s.relays.mu.Unlock()
	failSupervisionIf(t, len(side) != 2 || side[0] != prefix || side[1].Text != "fresh", "unrelated queue entries changed: %+v", side)
	got := strings.Join(f.notices(), "\n")
	failSupervisionIf(t, !strings.Contains(got, "signal=decide") || strings.Contains(got, "fresh interruption"), "wrong digest escalated: %q", got)
}

func TestSupervisorTimeoutLeavesInformationalSignalsWithSupervisor(t *testing.T) {
	s, f, todo := queuedSideOrphan(t)
	ageQueuedSideDigest(t, s, 31*time.Minute)
	progress := superviseSignal{Todo: todo.ID, Kind: sigReport, Key: "progress", Report: upReportProgress, Detail: "informational progress", At: time.Now()}
	s.relays.mu.Lock()
	msg := s.relays.st.Queue["conv2"][0]
	signals, _ := decodeDigestSignals(msg.Signals)
	msg.Signals = encodeDigestSignals(append(signals, progress))
	s.relays.st.Queue["conv2"][0] = msg
	err := s.saveRelayLocked()
	s.relays.mu.Unlock()
	requireSupervisionOK(t, err)
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	s.drainHeldRelays(context.Background(), time.Now())
	if s.queuedFor("conv1") > 0 {
		drainQueuedDigest(t, s, f)
	}
	failSupervisionIf(t, s.queuedFor("conv2") != 1, "the informational signal did not stay with its assigned supervisor")
	s.relays.mu.Lock()
	kept, _ := decodeDigestSignals(s.relays.st.Queue["conv2"][0].Signals)
	s.relays.mu.Unlock()
	failSupervisionIf(t, len(kept) != 1 || kept[0].Kind != sigReport || kept[0].Report != upReportProgress, "remaining=%+v", kept)
	got := strings.Join(f.notices(), "\n")
	failSupervisionIf(t, !strings.Contains(got, "signal=decide") || strings.Contains(got, "informational progress"), "leaked info: %q", got)
	s.drainHeldRelays(context.Background(), time.Now())
	failSupervisionIf(t, s.queuedFor("conv2") != 1, "informational-only remainder became a timeout candidate")
}

func TestSupervisorTimeoutEscalationSurvivesRestartExactlyOnce(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(ctx, newMigratedDatabase(t, db.AllSets), db.AllSets)
	requireSupervisionOK(t, err)
	defer database.Close()
	s, f, todo := queuedSideOrphanOn(t, database)
	ageQueuedSideDigest(t, s, 31*time.Minute)
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	s.drainHeldRelays(ctx, time.Now())
	failSupervisionIf(t, s.queuedFor("conv2") != 0 || s.queuedFor("conv1") != 1 || len(f.notices()) != 0, "move was not held for restart")
	var saved relayState
	requireSupervisionOK(t, supervisionEditError(database.Setting(ctx, relayKey, &saved)))
	signals, structured := decodeDigestSignals(saved.Queue["conv1"][0].Signals)
	failSupervisionIf(t, !structured || len(signals) != 1 || signals[0].Kind != sigDecide || !signals[0].Unreachable || signals[0].Recipient != "conv2", "persisted escalation = %+v", signals)
	again, hub := newQuietServiceOn(t, database)
	again.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	drainQueuedDigest(t, again, hub)
	drainQueuedDigest(t, again, hub)
	failSupervisionIf(t, len(hub.notices()) != 1 || !strings.Contains(hub.notices()[0], todo.ID) || !strings.Contains(hub.notices()[0], "signal=decide"), "restart notices=%q", hub.notices())
	failSupervisionIf(t, again.queuedFor("conv2") != 0 || again.queuedFor("conv1") != 0, "delivered escalation remains queued")
}

func TestSupervisorTimeoutKeepsSourceWhenCheckpointFails(t *testing.T) {
	s, f, _ := queuedSideOrphan(t)
	ageQueuedSideDigest(t, s, 31*time.Minute)
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	oldStore := s.storeAccessor()
	failSupervisionIf(t, oldStore == nil, "queuedSideOrphan has no store accessor")
	t.Cleanup(func() { s.setStore(oldStore) })
	failed := &memStore{}
	requireSupervisionOK(t, failed.PutSetting(context.Background(), settingsKey, s.settings(context.Background())))
	failed.FailPuts(errors.New("synthetic checkpoint failure"))
	s.setStore(func() Store { return failed })
	s.drainHeldRelays(context.Background(), time.Now())
	failSupervisionIf(t, s.queuedFor("conv2") != 1 || s.queuedFor("conv1") != 0 || len(f.notices()) != 0, "failed atomic move lost source")
	s.setStore(oldStore)
	s.drainHeldRelays(context.Background(), time.Now())
	failSupervisionIf(t, s.queuedFor("conv2") != 0, "durable source did not recover")
	if s.queuedFor("conv1") > 0 {
		drainQueuedDigest(t, s, f)
	}
	failSupervisionIf(t, len(f.notices()) != 1, "recovered escalation not delivered once: %q", f.notices())
}

func TestUsageLimitHeldEscalationPrivacyAndNoDuplicate(t *testing.T) {
	for _, tc := range []struct {
		name, space, launcher string
		masked, listed        bool
	}{{"private direction", "priv-dir", "", true, true}, {"unreadable direction space", "", "", true, false}, {"public direction", "", "", false, true}, {"backup launcher continuation", "", "backup", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := queuedSideOrphanOn(t, &memStore{})
			spaceSupervised(s, "priv-dir", "space-lead")
			privateSpace(s, "priv-dir")
			now := time.Now()
			reset := now.Add(2 * time.Hour)
			progress := superviseSignal{Todo: todo.ID, Kind: sigReport, Key: "prog-1", Report: upReportProgress, Detail: "progress-only-detail", At: now}
			s.relays.mu.Lock()
			msg := s.relays.st.Queue["conv2"][0]
			sigs, _ := decodeDigestSignals(msg.Signals)
			msg.Signals = encodeDigestSignals(append(sigs, progress))
			msg.QueuedAt = now.Add(-31 * time.Minute).UTC()
			s.relays.st.Queue["conv2"][0] = msg
			err := s.saveRelayLocked()
			s.relays.mu.Unlock()
			requireSupervisionOK(t, err)
			main := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			rows := []proto.Session{main}
			if tc.listed {
				rows = append(rows, proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Space: tc.space, UpdatedAt: now.Add(-31 * time.Minute), TurnError: "usage limit reached", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset})
			}
			f.setSessions("server", rows...)
			s.drainHeldRelays(context.Background(), now)
			s.relays.mu.Lock()
			esc := append([]relayMsg(nil), s.relays.st.Queue["conv1"]...)
			kept := append([]relayMsg(nil), s.relays.st.Queue["conv2"]...)
			s.relays.mu.Unlock()
			if len(esc) == 1 {
				got, _ := decodeDigestSignals(esc[0].Signals)
				wantKey := "supervisor-unreachable@" + todo.ID + "@" + sigOrphaned + "@worker-gone"
				failSupervisionIf(t, len(got) != 1 || got[0].Key != wantKey || (strings.Contains(got[0].Detail, "worker closed") == tc.masked), "persisted=%+v", got)
				drainQueuedDigest(t, s, f)
			}
			failSupervisionIf(t, len(kept) != 1, "progress did not remain on conv2: %+v", kept)
			notices := f.noticesTo("conv1")
			failSupervisionIf(t, len(notices) != 1 || !strings.Contains(notices[0], "signal=decide"), "main notices=%q", notices)
			if tc.masked {
				failSupervisionIf(t, strings.Contains(notices[0], "Worker disappeared") || strings.Contains(notices[0], "worker closed"), "leaked private detail: %q", notices[0])
			}
			// Drive real recovery or backup-launcher continuation and drain conv2 itself.
			resumed := proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Space: tc.space, Launcher: tc.launcher}
			f.setSessions("server", main, resumed)
			s.drainRelays("server", []proto.Session{main, resumed})
			waitFor(t, "conv2 drain completed", func() bool { return !drainingNow(s, "conv2") })
			s.drainHeldRelays(context.Background(), now.Add(time.Minute))
			failSupervisionIf(t, len(f.noticesTo("conv1")) != 1, "duplicate escalation to main: %q", f.noticesTo("conv1"))
			got2 := f.noticesTo("conv2")
			failSupervisionIf(t, len(got2) != 1 || !strings.Contains(got2[0], "progress-only-detail") || strings.Contains(got2[0], "orphaned") || strings.Contains(got2[0], "signal=decide"), "conv2 notices=%q", got2)
		})
	}
}
