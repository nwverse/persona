package cardbook

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"pgregory.net/rapid"
)

const (
	nativeStateMachineQuestion = "Which color should `palette.go` use for `Accent`?"
	nativeStateMachinePanel    = "• Queued follow-up inputs\n\n  Which color should palette.go\n  use for Accent?\n\n  › 1. Red\n    2. Deep\n       blue\n    3. Other\n\n  enter submit   ⌃] skip   ⇧→ main prompt\n"
	nativeStateMachineOther    = "• Queued follow-up inputs\n\n  Which color should palette.go\n  use for Accent?\n\n  › 1. Red\n    2. Deep\n       green\n    3. Other\n\n  enter submit   ⌃] skip   ⇧→ main prompt\n"
	nativeStateMachineComposer = "• Waiting for background terminal (20s • esc to interrupt)\n  └ sleep 40 ;\n\n• Queued follow-up inputs\n  ? 1 question\n    ⇧← to answer\n\n› Ask Codex to do anything\n\n  GPT-6-Astra low · /private/tmp/project · Ask banner color\n  ? for shortcuts\n"
)

type recordedStore struct {
	mu      sync.Mutex
	failEnd bool
	records map[string]*db.InteractionRecord
	ends    int
	skips   int
	intents int
}

func newRecordedStore() *recordedStore {
	return &recordedStore{records: map[string]*db.InteractionRecord{}}
}

func (s *recordedStore) recordFirstSave(ix proto.Interaction) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.records[ix.ID]; ok && cur.Interaction.CreatedAt.Equal(ix.CreatedAt) && cur.Status != "pending" {
		// Mirror the real DB rule documented on fleetstate.Turn: saving a newly
		// added card reopens a cancelled-without-answer row for the same occurrence
		// if a settlement raced ahead of the first save without taking Turn.
		if cur.Status == "cancelled" && cur.Resolution == nil {
			cp := *cur
			cp.Status = "pending"
			s.records[ix.ID] = &cp
		}
		return
	}
	s.records[ix.ID] = &db.InteractionRecord{Interaction: ix, Status: "pending"}
}

func (s *recordedStore) load(id string) (*db.InteractionRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.records[id]
	if rec == nil {
		return nil, nil
	}
	cp := *rec
	return &cp, nil
}

func (s *recordedStore) SaveIntent(_ context.Context, ix proto.Interaction, intent *db.CodexQuestionIntent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.intents++
	rec := s.records[ix.ID]
	if rec == nil {
		rec = &db.InteractionRecord{Interaction: ix, Status: "pending"}
		s.records[ix.ID] = rec
	}
	rec.CodexIntent = intent
	return nil
}

func (s *recordedStore) SaveSkip(_ context.Context, ix proto.Interaction, r proto.Resolution, _ string, slots ...chan struct{}) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, slot := range slots {
		if slot == nil {
			continue
		}
		select {
		case slot <- struct{}{}:
			<-slot
		default:
			return codexq.ErrUnconfirmed
		}
	}
	s.skips++
	res := r
	s.records[ix.ID] = &db.InteractionRecord{Interaction: ix, Status: "cancelled", Resolution: &res}
	return nil
}

func (s *recordedStore) SaveEnd(ix proto.Interaction, out codexq.Outcome) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failEnd {
		return errStore
	}
	s.ends++
	var res *proto.Resolution
	if out.Resolution() != nil {
		cp := *out.Resolution()
		res = &cp
	}
	s.records[ix.ID] = &db.InteractionRecord{Interaction: ix, Status: out.Status(), Resolution: res}
	return nil
}

// nativeQuestionOwnershipModel models one Codex session's full native-question
// ownership and settlement lifecycle across cardbook.Book, screencard.Book,
// codexq.ReconcileExisting, and fleetstate.Turn:
//   - arrival in either order (screen panel first vs native listing first),
//   - queued reply + interrupt authorization + in-flight slot arbitration,
//   - working/absent/rev-advancing session list updates,
//   - withdrawal, terminal reply, stale facts, and stale relistings,
//   - first-save / settleNativeQuestion Turn serialization,
//   - panel recurrence before vs after leaving via composer or another dialog.
type nativeQuestionOwnershipModel struct {
	book    Book
	turn    fleetstate.Turn
	store   *recordedStore
	now     time.Time
	occTime time.Time

	machine    string
	sess       proto.Session
	nativeIx   proto.Interaction
	matchingID string
	otherID    string

	// Reference model state
	nativePending    bool
	nativeCard       *Card
	nativeSettled    bool
	nativeStatus     string
	sourceUnknown    bool
	queued           bool
	interruptAuth    bool
	screenPendingID  string
	claimedHandBack  bool
	claimedHandBackT time.Time
	handedLifetime   time.Duration
	slotHeld         bool
	inFlightSlot     chan struct{}
}

func (m *nativeQuestionOwnershipModel) init(t *rapid.T) {
	m.now = time.Unix(1_700_000_000, 0).UTC()
	m.occTime = m.now
	m.handedLifetime = 2 * time.Hour
	m.store = newRecordedStore()
	m.machine = "mac"
	m.sess = proto.Session{
		MachineID: m.machine,
		SessionID: "s1",
		Agent:     "codex",
		PaneID:    "w1:p1",
		Status:    proto.StatusBlocked,
		Rev:       10,
	}
	m.nativeIx = proto.Interaction{
		ID:                    "cxq_color",
		MachineID:             m.machine,
		SessionID:             m.sess.SessionID,
		Agent:                 "codex",
		Kind:                  proto.IxQuestion,
		ToolName:              "request_user_input_async",
		ToolUseID:             "call_color",
		CanQueueAnswer:        true,
		CanAnswerWorking:      true,
		CanInterruptAnswer:    true,
		CanCancel:             true,
		NativeQuestionIndices: []int{0, 1},
		CreatedAt:             m.occTime,
		ExpiresAt:             m.occTime.Add(24 * time.Hour),
		Questions: []proto.Question{
			{Question: "Size?", Options: []proto.QuestionOption{{Label: "Small"}, {Label: "Large"}}},
			{
				Question: nativeStateMachineQuestion,
				Options:  []proto.QuestionOption{{Label: "Red"}, {Label: "Deep blue"}},
			},
		},
	}
	dMatch := screen.ParseDialog(nativeStateMachinePanel)
	dOther := screen.ParseDialog(nativeStateMachineOther)
	if dMatch == nil || dOther == nil {
		t.Fatalf("fixtures failed to parse: match=%+v other=%+v", dMatch, dOther)
	}
	m.matchingID = screencard.Interaction(m.machine, m.sess, nativeStateMachinePanel, dMatch, m.now).ID
	m.otherID = screencard.Interaction(m.machine, m.sess, nativeStateMachineOther, dOther, m.now).ID
}

func (m *nativeQuestionOwnershipModel) tick(t *rapid.T) {
	step := time.Duration(rapid.IntRange(1, 20).Draw(t, "stepSec")) * time.Second
	m.now = m.now.Add(step)
}

func (m *nativeQuestionOwnershipModel) readTerminal(panel string) Read {
	d := screen.ParseDialog(panel)
	was := m.book.ScreenOf(m.machine, m.sess.SessionID)
	v := m.book.SettleScreen(m.machine, m.sess, was, panel, d, nil, m.now)
	if v.Stop() {
		return Read{}
	}
	ix := screencard.Interaction(m.machine, m.sess, panel, d, m.now)
	view := screen.ReadCodex(panel)
	idle := d == nil && view.View == screen.CodexComposer
	reading := NewReading(m.machine, m.sess, panel, d, ix, was, func() bool { return true }, time.Minute).Idle(idle)
	return m.book.ReadScreen(reading, m.now, func(context.Context, *Card, proto.Resolution) error { return nil })
}

func (m *nativeQuestionOwnershipModel) syncNode(listed map[string]proto.Interaction, facts []proto.CodexQuestionFact) Listed {
	got := m.book.SyncListed(NodeList{
		Machine:  m.machine,
		Evidence: true,
		Facts:    facts,
		Cards:    listed,
		Record:   m.store.load,
		Intent: func(rec *db.InteractionRecord, ix proto.Interaction) (*db.CodexQuestionIntent, bool) {
			return codexq.RestoreIntent(rec, ix, func(a, b proto.Interaction) bool {
				return a.ID == b.ID && a.CreatedAt.Equal(b.CreatedAt)
			})
		},
		Answer:   func(context.Context, *Card, proto.Interaction, proto.Resolution) error { return nil },
		KeepFor:  24 * time.Hour,
		AskAgain: time.Minute,
	}, m.now)
	for card, out := range got.Settled {
		// Mirror Service.settleNativeQuestion: take codexTurn around EndNative.
		release := m.turn.Take()
		ended := m.book.EndNative(card, out, m.store)
		release()
		if ended && card == m.nativeCard {
			m.nativePending = false
			m.nativeCard = nil
			m.nativeSettled = true
			m.nativeStatus = out.Status()
			m.queued = false
			m.interruptAuth = false
		}
	}
	if len(got.Added) > 0 {
		// Mirror codexq.PublishAdded first save under codexTurn.
		release := m.turn.Take()
		for _, ix := range got.Added {
			if cur, ok := m.book.View(ix.ID); ok && cur.Ix().CreatedAt.Equal(ix.CreatedAt) {
				m.store.recordFirstSave(ix)
			}
		}
		release()
	}
	return got
}

func (m *nativeQuestionOwnershipModel) ListNativeQuestion(t *rapid.T) {
	m.tick(t)
	listed := map[string]proto.Interaction{m.nativeIx.ID: m.nativeIx}
	got := m.syncNode(listed, nil)
	if m.nativeSettled {
		// Stale listing after settlement must never resurrect the settled occurrence.
		if len(got.Added) != 0 || m.book.Has(m.nativeIx.ID) {
			t.Fatalf("stale listing resurrected settled native question: added=%v", got.Added)
		}
		return
	}
	if !m.nativePending {
		if len(got.Added) != 1 || got.Added[0].ID != m.nativeIx.ID {
			t.Fatalf("expected native question %s to be added, got %+v", m.nativeIx.ID, got.Added)
		}
		m.nativePending = true
		m.sourceUnknown = false
		m.book.mu.Lock()
		m.nativeCard = m.book.cards[m.nativeIx.ID]
		m.book.mu.Unlock()
		if m.screenPendingID == m.matchingID {
			// Listing the native question must retire the matching screen card and install the hand-back.
			if len(got.Screens) != 1 || got.Screens[0].ix.ID != m.matchingID {
				t.Fatalf("native listing did not retire matching screen card %s: got %+v", m.matchingID, got.Screens)
			}
			m.screenPendingID = ""
			m.claimedHandBack = true
			m.claimedHandBackT = m.now
		} else if len(got.Screens) != 0 {
			t.Fatalf("native listing retired unrelated screen card: %+v", got.Screens)
		}
	} else {
		// Re-listing a live occurrence restores source availability.
		m.sourceUnknown = false
	}
}

func (m *nativeQuestionOwnershipModel) ReadMatchingAsyncPanel(t *rapid.T) {
	m.tick(t)
	m.sess.Status = proto.StatusBlocked
	draft := rapid.SampledFrom([]string{"Other", "Draft", "Local draft\n       line two"}).Draw(t, "draft")
	panel := strings.Replace(nativeStateMachinePanel, "3. Other", "3. "+draft, 1)
	got := m.readTerminal(panel)

	if m.nativePending {
		if got.Card() != nil {
			t.Fatalf("ReadScreen duplicated native question with screen card %s", got.Card().ix.ID)
		}
		// If an unrelated screen card was open earlier, Codex ReadScreen replaces it
		// on a different dialog ID; then ClaimQuestion claims the matching panel.
		if m.screenPendingID == m.otherID {
			if got.Replaced() == nil || got.Replaced().ix.ID != m.otherID {
				t.Fatalf("expected different screen card %s to be replaced, got %+v", m.otherID, got.Replaced())
			}
			m.screenPendingID = ""
		}
		// ClaimQuestion runs unless the hand-back already blocked admission at ScreenCardGate.
		if !m.claimedHandBack {
			m.claimedHandBack = true
			m.claimedHandBackT = m.now
		}
		return
	}

	if m.claimedHandBack {
		// Stale panel recurrence after settlement/withdrawal stays quiet while hand-back holds.
		if got.Card() != nil {
			t.Fatalf("stale panel rang again while native hand-back active: %s", got.Card().ix.ID)
		}
		return
	}

	if m.screenPendingID == m.matchingID {
		if got.Card() != nil || got.Replaced() != nil {
			t.Fatalf("redrawing matching panel replaced or duplicated %s: card=%v replaced=%v", m.matchingID, got.Card(), got.Replaced())
		}
		return
	}
	if got.Card() == nil || got.Card().ix.ID != m.matchingID {
		t.Fatalf("expected matching screen card %s after leaving panel, got %+v", m.matchingID, got.Card())
	}
	m.screenPendingID = m.matchingID
}

func (m *nativeQuestionOwnershipModel) ReadDifferentAsyncPanel(t *rapid.T) {
	m.tick(t)
	m.sess.Status = proto.StatusBlocked
	got := m.readTerminal(nativeStateMachineOther)
	// Reading a different dialog always clears any prior native hand-back mark.
	m.claimedHandBack = false
	m.claimedHandBackT = time.Time{}

	if m.screenPendingID == m.otherID {
		if got.Card() != nil || got.Replaced() != nil {
			t.Fatalf("redrawing distinct panel mutated card: card=%v replaced=%v", got.Card(), got.Replaced())
		}
		return
	}
	if got.Card() == nil || got.Card().ix.ID != m.otherID {
		t.Fatalf("distinct dialog must remain independent (nativePending=%v): got %+v", m.nativePending, got.Card())
	}
	m.screenPendingID = m.otherID
}

func (m *nativeQuestionOwnershipModel) ReadComposer(t *rapid.T) {
	m.tick(t)
	m.sess.Status = proto.StatusBlocked
	got := m.readTerminal(nativeStateMachineComposer)
	if got.Card() != nil {
		t.Fatalf("composer read must not create a screen card: %+v", got.Card())
	}
	if m.screenPendingID != "" && got.Replaced() != nil {
		m.screenPendingID = ""
	}
	// Composer read releases the native hand-back record so a later recurrence is a new occurrence.
	m.claimedHandBack = false
	m.claimedHandBackT = time.Time{}
}

func (m *nativeQuestionOwnershipModel) QueueReply(t *rapid.T) {
	m.tick(t)
	if !m.nativePending {
		return
	}
	res := proto.Resolution{
		Answers: map[string]string{
			"Size?":                    "Large",
			nativeStateMachineQuestion: "Deep blue",
		},
	}
	ans := m.book.Answer(context.Background(), m.nativeIx.ID, res, NewAnswerer("owner", anyone), &sessionList{}, m.store)
	if ans.Outcome() != AnswerQueued {
		t.Fatalf("Answer on native question = %v (%v), want AnswerQueued", ans.Outcome(), ans.Err())
	}
	if !m.queued && m.sourceUnknown {
		// When the node's latest listing omitted the question, queueing must fail closed with ErrUnavailable.
		if ans.Deliver() || ans.Err() != codexq.ErrUnavailable {
			t.Fatalf("unlisted native question answer = (deliver=%v, err=%v), want (false, ErrUnavailable)", ans.Deliver(), ans.Err())
		}
		return
	}
	if !m.queued && !ans.Deliver() {
		t.Fatal("first queued answer must request delivery")
	}
	if m.queued && ans.Deliver() {
		t.Fatal("duplicate queued answer must not start a second delivery worker")
	}
	m.queued = true
	if rapid.Bool().Draw(t, "authorizeInterrupt") && !m.interruptAuth {
		intAns := m.book.Answer(context.Background(), m.nativeIx.ID, proto.Resolution{Action: "interrupt_and_deliver"}, NewAnswerer("owner", anyone), &sessionList{}, m.store)
		if intAns.Outcome() != AnswerQueued {
			t.Fatalf("interrupt_and_deliver = %v (%v), want AnswerQueued", intAns.Outcome(), intAns.Err())
		}
		m.interruptAuth = true
	}
}

func (m *nativeQuestionOwnershipModel) ToggleInFlightDeliverySlot(t *rapid.T) {
	m.tick(t)
	if !m.nativePending || !m.queued || m.nativeCard == nil {
		return
	}
	_, _, slot := m.book.QueueOf(m.nativeCard).Signals()
	if slot == nil {
		return
	}
	if !m.slotHeld {
		slot <- struct{}{}
		m.slotHeld = true
		m.inFlightSlot = slot
	} else if m.inFlightSlot == slot {
		<-slot
		m.slotHeld = false
		m.inFlightSlot = nil
	}
}

func (m *nativeQuestionOwnershipModel) SessionWorkingOrAbsentSync(t *rapid.T) {
	m.tick(t)
	mode := rapid.SampledFrom([]string{"working_rev_up", "absent_list", "blocked_same_rev"}).Draw(t, "syncMode")
	var list []proto.Session
	switch mode {
	case "working_rev_up":
		m.sess.Status = proto.StatusWorking
		m.sess.Rev++
		list = []proto.Session{m.sess}
	case "absent_list":
		// Empty list: momentary inventory absence.
	case "blocked_same_rev":
		m.sess.Status = proto.StatusBlocked
		list = []proto.Session{m.sess}
	}
	gone, _ := m.book.SyncScreens(NewScreenList(m.machine, list, func(proto.Session) bool { return false }, time.Minute, m.handedLifetime), m.now)
	for _, c := range gone {
		if c.ix.ID == m.screenPendingID {
			m.screenPendingID = ""
		}
	}
	// Working status or inventory absence must never drop a pending native question,
	// its queued answer, or its nativeQuestion hand-back mark (before lifetime expiry).
	if m.nativePending && !m.book.Has(m.nativeIx.ID) {
		t.Fatalf("SyncScreens (%s) dropped pending native question", mode)
	}
	if m.claimedHandBack && m.now.Sub(m.claimedHandBackT) > m.handedLifetime {
		m.claimedHandBack = false
		m.claimedHandBackT = time.Time{}
	}
}

func (m *nativeQuestionOwnershipModel) DeliverFacts(t *rapid.T) {
	m.tick(t)
	kind := rapid.SampledFrom([]string{"stale_occurrence", "partial_index", "turn_aborted_withdraw", "superseded_withdraw", "terminal_reply", "matching_reply"}).Draw(t, "factKind")
	var facts []proto.CodexQuestionFact
	ansSize := "Large"
	ansColor := "Deep blue"
	ansTerm := "Red"
	switch kind {
	case "stale_occurrence":
		facts = []proto.CodexQuestionFact{
			{SessionID: proto.CodexSessionID(m.sess.SessionID), CallID: "call_color", Index: 0, CreatedAt: m.occTime.Add(-time.Minute), Withdrawn: true, WithdrawalReason: proto.CodexQuestionSuperseded},
			{SessionID: proto.CodexSessionID(m.sess.SessionID), CallID: "call_color", Index: 1, CreatedAt: m.occTime.Add(-time.Minute), Withdrawn: true, WithdrawalReason: proto.CodexQuestionSuperseded},
		}
	case "partial_index":
		facts = []proto.CodexQuestionFact{
			{SessionID: proto.CodexSessionID(m.sess.SessionID), CallID: "call_color", Index: 0, CreatedAt: m.occTime, Answer: &ansSize},
		}
	case "turn_aborted_withdraw":
		facts = []proto.CodexQuestionFact{
			{SessionID: proto.CodexSessionID(m.sess.SessionID), CallID: "call_color", Index: 0, CreatedAt: m.occTime, Withdrawn: true},
			{SessionID: proto.CodexSessionID(m.sess.SessionID), CallID: "call_color", Index: 1, CreatedAt: m.occTime, Withdrawn: true},
		}
	case "superseded_withdraw":
		facts = []proto.CodexQuestionFact{
			{SessionID: proto.CodexSessionID(m.sess.SessionID), CallID: "call_color", Index: 0, CreatedAt: m.occTime, Withdrawn: true, WithdrawalReason: proto.CodexQuestionSuperseded},
			{SessionID: proto.CodexSessionID(m.sess.SessionID), CallID: "call_color", Index: 1, CreatedAt: m.occTime, Withdrawn: true, WithdrawalReason: proto.CodexQuestionSuperseded},
		}
	case "terminal_reply":
		facts = []proto.CodexQuestionFact{
			{SessionID: proto.CodexSessionID(m.sess.SessionID), CallID: "call_color", Index: 0, CreatedAt: m.occTime, Answer: &ansSize},
			{SessionID: proto.CodexSessionID(m.sess.SessionID), CallID: "call_color", Index: 1, CreatedAt: m.occTime, Answer: &ansTerm},
		}
	case "matching_reply":
		facts = []proto.CodexQuestionFact{
			{SessionID: proto.CodexSessionID(m.sess.SessionID), CallID: "call_color", Index: 0, CreatedAt: m.occTime, Answer: &ansSize},
			{SessionID: proto.CodexSessionID(m.sess.SessionID), CallID: "call_color", Index: 1, CreatedAt: m.occTime, Answer: &ansColor},
		}
	}

	wasPending := m.nativePending
	wasInterrupt := m.interruptAuth
	keepListed := rapid.Bool().Draw(t, "keepListed") && wasPending
	listed := map[string]proto.Interaction{}
	if keepListed {
		listed[m.nativeIx.ID] = m.nativeIx
	}
	m.syncNode(listed, facts)

	if !wasPending {
		return
	}
	if m.nativePending {
		m.sourceUnknown = !keepListed
	} else {
		m.sourceUnknown = false
	}
	switch kind {
	case "stale_occurrence", "partial_index":
		if !m.nativePending {
			t.Fatalf("%s facts prematurely settled native question", kind)
		}
	case "turn_aborted_withdraw":
		if wasInterrupt && !m.nativePending {
			t.Fatal("turn_aborted withdrawal settled an interrupt-authorized queued answer")
		}
		if !wasInterrupt && m.nativePending {
			t.Fatal("turn_aborted withdrawal without interrupt authorization left native question pending")
		}
	case "superseded_withdraw":
		if m.nativePending || m.nativeStatus != "cancelled" {
			t.Fatalf("superseded withdrawal failed to settle: pending=%v status=%q", m.nativePending, m.nativeStatus)
		}
	case "terminal_reply", "matching_reply":
		if m.nativePending || m.nativeStatus != "resolved" {
			t.Fatalf("%s failed to resolve native question: pending=%v status=%q", kind, m.nativePending, m.nativeStatus)
		}
	}
	if !m.nativePending && m.slotHeld && m.inFlightSlot != nil {
		<-m.inFlightSlot
		m.slotHeld = false
		m.inFlightSlot = nil
	}
}

func (m *nativeQuestionOwnershipModel) SkipNativeQuestion(t *rapid.T) {
	m.tick(t)
	if !m.nativePending {
		return
	}
	ans := m.book.Answer(context.Background(), m.nativeIx.ID, proto.Resolution{Cancel: true}, NewAnswerer("owner", anyone), &sessionList{}, m.store)
	if m.slotHeld {
		if ans.Outcome() != AnswerRefused {
			t.Fatalf("skip while delivery slot held = %v, want AnswerRefused", ans.Outcome())
		}
		return
	}
	if ans.Outcome() != AnswerSkipped {
		t.Fatalf("skip while slot free = %v (%v), want AnswerSkipped", ans.Outcome(), ans.Err())
	}
	m.nativePending = false
	m.nativeCard = nil
	m.nativeSettled = true
	m.nativeStatus = "cancelled"
	m.queued = false
	m.interruptAuth = false
}

func (m *nativeQuestionOwnershipModel) Check(t *rapid.T) {
	views := m.book.Views()
	var nativeCount, matchingScreenCount, otherScreenCount int
	for _, v := range views {
		ix := v.Ix()
		switch ix.ID {
		case m.nativeIx.ID:
			nativeCount++
		case m.matchingID:
			matchingScreenCount++
		case m.otherID:
			otherScreenCount++
		}
	}

	// Core invariant 1: native question and its matching screen card never coexist.
	if nativeCount > 0 && matchingScreenCount > 0 {
		t.Fatalf("duplicate pending cards: native=%d matchingScreen=%d", nativeCount, matchingScreenCount)
	}
	if (nativeCount == 1) != m.nativePending {
		t.Fatalf("nativePending mismatch: book=%d model=%v", nativeCount, m.nativePending)
	}
	if m.nativePending && m.queued {
		v, ok := m.book.View(m.nativeIx.ID)
		if !ok || !v.Display().AnswerState.IsQueued() {
			t.Fatalf("queued native answer was lost: ok=%v state=%+v", ok, v.Display().AnswerState)
		}
	}
	if m.screenPendingID == m.matchingID && matchingScreenCount != 1 {
		t.Fatalf("expected matching screen card pending, got %d", matchingScreenCount)
	}
	if m.screenPendingID == m.otherID && otherScreenCount != 1 {
		t.Fatalf("expected distinct screen card pending, got %d", otherScreenCount)
	}
	if m.screenPendingID == "" && (matchingScreenCount != 0 || otherScreenCount != 0) {
		t.Fatalf("unexpected screen card pending: matching=%d other=%d", matchingScreenCount, otherScreenCount)
	}
	// Core invariant 2: once settled, durable store never reverts to pending.
	if m.nativeSettled {
		rec, _ := m.store.load(m.nativeIx.ID)
		if rec == nil || rec.Status != m.nativeStatus {
			t.Fatalf("settled durable status drifted: rec=%+v want=%q", rec, m.nativeStatus)
		}
	}
}

// TestRapidNativeQuestionOwnershipAndSettlementStateMachine models the full
// interleaving of ClaimQuestion, nativeQuestion hand-back, queued replies,
// interrupt authorization, withdrawal, stale facts, working/absent sessions,
// skip/in-flight slot arbitration, and panel recurrence across cardbook.Book
// and screencard.Book.
func TestRapidNativeQuestionOwnershipAndSettlementStateMachine(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var m nativeQuestionOwnershipModel
		m.init(t)
		defer func() {
			if m.slotHeld && m.inFlightSlot != nil {
				<-m.inFlightSlot
				m.slotHeld = false
				m.inFlightSlot = nil
			}
		}()
		t.Repeat(rapid.StateMachineActions(&m))
	})
}

// TestConcurrentSettleNativeQuestionAndFirstSaveTurnOrdering verifies under
// -race that serializing first save (PublishAdded) and settlement
// (settleNativeQuestion / EndNative) via fleetstate.Turn guarantees:
//   - a settlement never overtakes the first save to be overwritten back to pending;
//   - concurrent settlement attempts on the same card persist EndNative at most once;
//   - a stale listing arriving concurrently never resurrects the settled card.
func TestConcurrentSettleNativeQuestionAndFirstSaveTurnOrdering(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var b Book
		var turn fleetstate.Turn
		store := newRecordedStore()
		now := time.Unix(1_700_000_000, 0).UTC()
		ix := proto.Interaction{
			ID:                    "cxq_race",
			MachineID:             "mac",
			SessionID:             "s1",
			Agent:                 "codex",
			Kind:                  proto.IxQuestion,
			ToolName:              "request_user_input_async",
			ToolUseID:             "call_race",
			CanQueueAnswer:        true,
			NativeQuestionIndices: []int{0},
			CreatedAt:             now,
			ExpiresAt:             now.Add(time.Hour),
			Questions:             []proto.Question{{Question: "Color?", Options: []proto.QuestionOption{{Label: "Red"}, {Label: "Blue"}}}},
		}
		got := b.SyncListed(NodeList{
			Machine:  "mac",
			Evidence: true,
			Cards:    map[string]proto.Interaction{ix.ID: ix},
			Record:   store.load,
			Intent:   func(*db.InteractionRecord, proto.Interaction) (*db.CodexQuestionIntent, bool) { return nil, false },
			Answer:   func(context.Context, *Card, proto.Interaction, proto.Resolution) error { return nil },
			KeepFor:  time.Hour,
			AskAgain: time.Minute,
		}, now)
		if len(got.Added) != 1 {
			t.Fatalf("expected 1 added card, got %d", len(got.Added))
		}
		b.mu.Lock()
		card := b.cards[ix.ID]
		b.mu.Unlock()

		// Hold the turn as PublishAdded does during the first save, while racing
		// multiple settleNativeQuestion callers and a stale SyncListed.
		firstSaveStarted := make(chan struct{})
		releaseFirstSave := make(chan struct{})

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			codexq.PublishAdded(
				got.Added,
				got.Quiet,
				turn.Take,
				func(id string) (proto.Interaction, bool) {
					v, ok := b.View(id)
					if !ok {
						return proto.Interaction{}, false
					}
					return v.Ix(), true
				},
				func(saved proto.Interaction) {
					close(firstSaveStarted)
					<-releaseFirstSave
					store.recordFirstSave(saved)
				},
				func(proto.Interaction) {},
				func(proto.Interaction) {},
				func(proto.Interaction) {},
				func(proto.Interaction) {},
			)
		}()

		<-firstSaveStarted

		settlers := rapid.IntRange(2, 5).Draw(t, "settlers")
		var endedCountMu sync.Mutex
		endedCount := 0
		outcomes := []codexq.Outcome{
			codexq.Settled("cancelled", db.EndedByWithdrawn, nil),
			codexq.Settled("resolved", db.EndedByTerminal, &proto.Resolution{Answers: map[string]string{"Color?": "Red"}}),
		}
		for i := range settlers {
			out := outcomes[rapid.IntRange(0, len(outcomes)-1).Draw(t, "out")]
			wg.Add(1)
			go func(idx int, o codexq.Outcome) {
				defer wg.Done()
				rel := turn.Take()
				ended := b.EndNative(card, o, store)
				rel()
				if ended {
					endedCountMu.Lock()
					endedCount++
					endedCountMu.Unlock()
				}
			}(i, out)
		}

		// Release the first save so queued settlers proceed in Turn order.
		close(releaseFirstSave)
		wg.Wait()

		if endedCount != 1 {
			t.Fatalf("expected exactly 1 winning settlement, got %d", endedCount)
		}
		if b.Has(ix.ID) {
			t.Fatal("settled card remained pending")
		}
		rec, _ := store.load(ix.ID)
		if rec == nil || !slices.Contains([]string{"cancelled", "resolved"}, rec.Status) {
			t.Fatalf("first save overwrote settlement or lost terminal status: %+v", rec)
		}
		if store.ends != 1 {
			t.Fatalf("SaveEnd called %d times, want 1", store.ends)
		}

		// A stale relisting after settlement must not resurrect the card.
		relisted := b.SyncListed(NodeList{
			Machine:  "mac",
			Evidence: true,
			Cards:    map[string]proto.Interaction{ix.ID: ix},
			Record:   store.load,
			Intent: func(rec *db.InteractionRecord, item proto.Interaction) (*db.CodexQuestionIntent, bool) {
				return codexq.RestoreIntent(rec, item, func(a, b proto.Interaction) bool {
					return a.ID == b.ID && a.CreatedAt.Equal(b.CreatedAt)
				})
			},
			Answer:   func(context.Context, *Card, proto.Interaction, proto.Resolution) error { return nil },
			KeepFor:  time.Hour,
			AskAgain: time.Minute,
		}, now.Add(time.Second))
		if len(relisted.Added) != 0 || b.Has(ix.ID) {
			t.Fatalf("stale relisting resurrected settled native card: %+v", relisted.Added)
		}
	})
}
