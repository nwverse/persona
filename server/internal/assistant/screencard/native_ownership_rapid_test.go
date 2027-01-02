package screencard

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"pgregory.net/rapid"
)

const (
	rapidAsyncQuestion = "Which color should `palette.go` use for `Accent`?"
	rapidAsyncPanel    = "• Queued follow-up inputs\n\n  Which color should palette.go\n  use for Accent?\n\n  › 1. Red\n    2. Deep\n       blue\n    3. Other\n\n  enter submit   ⌃] skip   ⇧→ main prompt\n"
	rapidOtherPanel    = "• Queued follow-up inputs\n\n  Which color should palette.go\n  use for Accent?\n\n  › 1. Red\n    2. Deep\n       green\n    3. Other\n\n  enter submit   ⌃] skip   ⇧→ main prompt\n"
	rapidComposer      = "• Waiting for background terminal (20s • esc to interrupt)\n  └ sleep 40 ;\n\n• Queued follow-up inputs\n  ? 1 question\n    ⇧← to answer\n\n› Ask Codex to do anything\n\n  GPT-6-Astra low · /private/tmp/project · Ask banner color\n  ? for shortcuts\n"
)

func rapidNativeQuestion(now time.Time) proto.Interaction {
	return proto.Interaction{
		ID:                    "cxq_color",
		MachineID:             "mac",
		SessionID:             "s1",
		Agent:                 "codex",
		Kind:                  proto.IxQuestion,
		ToolName:              "request_user_input_async",
		ToolUseID:             "call_color",
		NativeQuestionIndices: []int{0, 1},
		CreatedAt:             now,
		ExpiresAt:             now.Add(time.Hour),
		Questions: []proto.Question{
			{Question: "Size?", Options: []proto.QuestionOption{{Label: "Small"}, {Label: "Large"}}},
			{
				Question: rapidAsyncQuestion,
				Options:  []proto.QuestionOption{{Label: "Red"}, {Label: "Deep blue"}},
			},
		},
	}
}

func rapidCapturedPanel(machine string, sess proto.Session, panel string, now time.Time) (proto.Interaction, *screen.Dialog) {
	d := screen.ParseDialog(panel)
	ix := Interaction(machine, sess, panel, d, now)
	return ix, d
}

// nativeOwnershipModel mirrors the screencard.Book native-question hand-back
// state machine for one Codex session across ClaimQuestion, ScreenCardGate,
// PruneHandedBack, Settle, and panel recurrence.
type nativeOwnershipModel struct {
	book     Book
	now      time.Time
	lifetime time.Duration

	machine string
	sess    proto.Session

	matchingPanel string
	matchingID    string
	otherPanel    string
	otherID       string

	// Reference model state:
	//   claimedID == "" means no nativeQuestion hand-back mark is active.
	//   claimedID == matchingID means the matching panel is suppressed until
	//   expiry, session exit, composer/input read, or a distinct dialog.
	claimedID string
	claimedAt time.Time
}

func (m *nativeOwnershipModel) init(t *rapid.T) {
	m.now = time.Unix(1_700_000_000, 0).UTC()
	m.lifetime = time.Duration(rapid.IntRange(30, 300).Draw(t, "lifetimeSec")) * time.Second
	m.machine = "mac"
	m.sess = proto.Session{
		MachineID: m.machine,
		SessionID: "s1",
		Agent:     "codex",
		PaneID:    "w1:p1",
		Status:    proto.StatusBlocked,
		Rev:       10,
	}
	m.matchingPanel = rapidAsyncPanel
	m.otherPanel = rapidOtherPanel
	matchIx, matchDialog := rapidCapturedPanel(m.machine, m.sess, m.matchingPanel, m.now)
	otherIx, otherDialog := rapidCapturedPanel(m.machine, m.sess, m.otherPanel, m.now)
	if matchDialog == nil || otherDialog == nil || matchIx.ID == otherIx.ID {
		t.Fatalf("fixture dialogs failed to separate: match=%+v other=%+v", matchDialog, otherDialog)
	}
	m.matchingID = matchIx.ID
	m.otherID = otherIx.ID
}

func (m *nativeOwnershipModel) advance(t *rapid.T, label string) {
	delta := time.Duration(rapid.IntRange(0, 45).Draw(t, label)) * time.Second
	m.now = m.now.Add(delta)
}

func (m *nativeOwnershipModel) ClaimMatching(t *rapid.T) {
	m.advance(t, "dt")
	draft := rapid.SampledFrom([]string{"Other", "Local draft", "Type something", "Chat about this", "Line one\n       line two"}).Draw(t, "draft")
	panel := strings.Replace(m.matchingPanel, "3. Other", "3. "+draft, 1)
	captured, d := rapidCapturedPanel(m.machine, m.sess, panel, m.now)
	if d == nil || captured.ID != m.matchingID {
		t.Fatalf("draft %q changed matching panel ID from %s to %s", draft, m.matchingID, captured.ID)
	}
	native := rapidNativeQuestion(m.now)
	if !m.book.ClaimQuestion(native, captured, m.now) {
		t.Fatalf("ClaimQuestion rejected matching async panel with draft %q", draft)
	}
	m.claimedID = m.matchingID
	m.claimedAt = m.now
}

func (m *nativeOwnershipModel) ClaimDifferentChoices(t *rapid.T) {
	m.advance(t, "dt")
	captured, d := rapidCapturedPanel(m.machine, m.sess, m.otherPanel, m.now)
	if d == nil {
		t.Fatal("other panel did not parse")
	}
	native := rapidNativeQuestion(m.now)
	if m.book.ClaimQuestion(native, captured, m.now) {
		t.Fatal("ClaimQuestion falsely claimed a panel with different choices")
	}
}

func (m *nativeOwnershipModel) ClaimNonNativeOrNilDialog(t *rapid.T) {
	m.advance(t, "dt")
	captured, _ := rapidCapturedPanel(m.machine, m.sess, m.matchingPanel, m.now)
	if rapid.Bool().Draw(t, "nilDialog") {
		captured.Dialog = nil
		if m.book.ClaimQuestion(rapidNativeQuestion(m.now), captured, m.now) {
			t.Fatal("ClaimQuestion accepted nil dialog")
		}
		return
	}
	nonNative := rapidNativeQuestion(m.now)
	nonNative.ToolName = "AskUserQuestion"
	if m.book.ClaimQuestion(nonNative, captured, m.now) {
		t.Fatal("ClaimQuestion accepted non-native question")
	}
}

func (m *nativeOwnershipModel) PruneWorkingOrAbsentOrEnded(t *rapid.T) {
	m.advance(t, "dt")
	mode := rapid.SampledFrom([]string{"working_rev_advance", "absent_row", "history_only", "different_pane", "ended_offline", "ended_archived"}).Draw(t, "rowMode")
	rows := map[string]proto.Session{}
	ended := false
	switch mode {
	case "working_rev_advance":
		row := m.sess
		row.Status = proto.StatusWorking
		row.Rev += 5
		rows[m.sess.SessionID] = row
	case "absent_row":
		// empty map: session momentarily absent from inventory
	case "history_only":
		rows[m.sess.SessionID] = proto.Session{
			MachineID: m.machine, SessionID: m.sess.SessionID, Agent: "codex",
			SourceKind: "codex_history", Status: proto.StatusIdle,
		}
	case "different_pane":
		row := m.sess
		row.PaneID = "w2:p9"
		row.Status = proto.StatusWorking
		rows[m.sess.SessionID] = row
	case "ended_offline":
		row := m.sess
		row.Status = proto.StatusOffline
		rows[m.sess.SessionID] = row
		ended = true
	case "ended_archived":
		row := m.sess
		row.Archived = true
		rows[m.sess.SessionID] = row
		ended = true
	}

	m.book.PruneHandedBack(m.machine, rows, m.now, m.lifetime)
	if m.claimedID != "" {
		expired := m.now.Sub(m.claimedAt) > m.lifetime
		if ended || expired {
			m.claimedID = ""
			m.claimedAt = time.Time{}
		}
	}
}

func (m *nativeOwnershipModel) GateMatchingPanel(t *rapid.T) {
	m.advance(t, "dt")
	draft := rapid.SampledFrom([]string{"Other", "Draft edit", "More draft\n       continuation"}).Draw(t, "gateDraft")
	panel := strings.Replace(m.matchingPanel, "3. Other", "3. "+draft, 1)
	d := screen.ParseDialog(panel)
	if d == nil {
		t.Fatalf("matching panel with draft %q did not parse", draft)
	}
	admit, retryIn := m.book.ScreenCardGate(m.machine, m.sess, panel, d, m.matchingID, m.now)
	wantAdmit := m.claimedID == ""
	if admit != wantAdmit || retryIn != 0 {
		t.Fatalf("GateMatchingPanel: got (admit=%v, retryIn=%v), want (admit=%v, 0); claimedID=%q", admit, retryIn, wantAdmit, m.claimedID)
	}
}

func (m *nativeOwnershipModel) GateDifferentDialog(t *rapid.T) {
	m.advance(t, "dt")
	d := screen.ParseDialog(m.otherPanel)
	if d == nil {
		t.Fatal("other panel did not parse")
	}
	admit, retryIn := m.book.ScreenCardGate(m.machine, m.sess, m.otherPanel, d, m.otherID, m.now)
	if !admit || retryIn != 0 {
		t.Fatalf("GateDifferentDialog: got (admit=%v, retryIn=%v), want (true, 0)", admit, retryIn)
	}
	// Reading a different dialog clears the session's previous hand-back mark.
	m.claimedID = ""
	m.claimedAt = time.Time{}
}

func (m *nativeOwnershipModel) ReadComposer(t *rapid.T) {
	m.advance(t, "dt")
	// Production runs SettleScreen before ReadScreen; reading the composer yields
	// Verdict.over=true and forgets the session's hand-back record.
	v := m.book.Settle(m.machine, m.sess, Up{}, rapidComposer, nil, nil, m.now)
	if !v.over {
		t.Fatalf("composer read must mark session over, got verdict %+v", v)
	}
	m.claimedID = ""
	m.claimedAt = time.Time{}
}

func (m *nativeOwnershipModel) Check(t *rapid.T) {
	m.book.mu.Lock()
	defer m.book.mu.Unlock()
	g, ok := m.book.handedBack[m.matchingID]
	if m.claimedID == "" {
		if ok {
			t.Fatalf("model expects no hand-back mark, book still holds %+v", g)
		}
		return
	}
	if !ok {
		t.Fatalf("model expects native hand-back mark %s, book dropped it", m.claimedID)
	}
	if g.screen == nil || !g.screen.nativeQuestion {
		t.Fatalf("hand-back mark lost nativeQuestion presence: %+v", g)
	}
	if !g.at.Equal(m.claimedAt) {
		t.Fatalf("hand-back timestamp drifted: got %v want %v", g.at, m.claimedAt)
	}
}

// TestRapidNativeQuestionOwnershipStateMachine runs a stateful rapid state
// machine over screencard.Book's ClaimQuestion / nativeQuestion / ScreenCardGate
// / PruneHandedBack / Settle interleavings, verifying that:
//   - a claimed native question suppresses its terminal panel across working
//     status, advancing transcript revisions, temporary inventory absences,
//     pane-change rows, and evolving local drafts;
//   - distinct dialogs are never falsely claimed and clear the old hand-back;
//   - session exit, hand-back expiry, or a composer read cleanly releases the
//     hand-back so a genuine later recurrence is admitted.
func TestRapidNativeQuestionOwnershipStateMachine(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var m nativeOwnershipModel
		m.init(t)
		t.Repeat(rapid.StateMachineActions(&m))
	})
}

// TestClaimQuestionEmptyAsyncOptionsRegression guards against panicking when a
// crafted captured interaction carries a non-nil Dialog with zero Options on a
// recognized Codex async pane.
func TestClaimQuestionEmptyAsyncOptionsRegression(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	var b Book
	native := rapidNativeQuestion(now)
	captured := proto.Interaction{
		ID:        "scr_mac_s1_empty",
		MachineID: "mac",
		SessionID: "s1",
		Kind:      proto.IxScreen,
		Screen:    rapidAsyncPanel,
		Dialog:    &screen.Dialog{Question: "Which color should palette.go use for Accent?"},
	}
	if b.ClaimQuestion(native, captured, now) {
		t.Fatal("ClaimQuestion must not claim a dialog with empty Options")
	}
}

// TestClaimQuestionConcurrentInterleavings exercises concurrent ClaimQuestion,
// ScreenCardGate, PruneHandedBack, and Settle calls under -race to verify lock
// safety and consistent nativeQuestion hand-back ownership.
func TestClaimQuestionConcurrentInterleavings(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	sess := proto.Session{MachineID: "mac", SessionID: "s1", Agent: "codex", PaneID: "w1:p1", Status: proto.StatusBlocked, Rev: 10}
	captured, d := rapidCapturedPanel("mac", sess, rapidAsyncPanel, now)
	native := rapidNativeQuestion(now)
	working := map[string]proto.Session{"s1": {MachineID: "mac", SessionID: "s1", Agent: "codex", PaneID: "w1:p1", Status: proto.StatusWorking, Rev: 11}}

	var b Book
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := range 60 {
				ts := now.Add(time.Duration(i) * time.Millisecond)
				switch (g + i) % 4 {
				case 0:
					if !b.ClaimQuestion(native, captured, ts) {
						t.Errorf("concurrent ClaimQuestion returned false at step %d", i)
					}
				case 1:
					_, _ = b.ScreenCardGate("mac", sess, rapidAsyncPanel, d, captured.ID, ts)
				case 2:
					b.PruneHandedBack("mac", working, ts, time.Hour)
				case 3:
					_ = b.Settle("mac", sess, Up{}, rapidComposer, nil, nil, ts)
				}
			}
		}(g)
	}
	wg.Wait()

	// Final quiescent state must remain usable and honor a fresh claim.
	finalTime := now.Add(time.Second)
	if !b.ClaimQuestion(native, captured, finalTime) {
		t.Fatal("post-race ClaimQuestion failed")
	}
	b.PruneHandedBack("mac", working, finalTime.Add(5*time.Second), time.Hour)
	if admit, _ := b.ScreenCardGate("mac", sess, rapidAsyncPanel, d, captured.ID, finalTime.Add(6*time.Second)); admit {
		t.Fatal(fmt.Sprintf("claimed panel %s re-admitted while native hand-back active", captured.ID))
	}
}
