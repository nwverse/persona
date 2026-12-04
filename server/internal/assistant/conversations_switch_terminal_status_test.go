package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type memConvSwitchTerminalStore struct {
	*memLogicalStore

	mu             sync.Mutex
	switches       map[string]*db.ConversationSwitch
	handoffs       map[string]json.RawMessage
	claimed        map[string]bool
	acceptIdle     bool
	resolvePrepErr error
	pendingInput   map[[2]string]*db.ConversationInput
	unresolved     map[[2]string]*db.ConversationInput

	feedMu   sync.Mutex
	feedByID map[string]db.FeedRow
	feed     map[string][]db.FeedRow
}

func newMemConvSwitchTerminalStore(base Store) *memConvSwitchTerminalStore {
	return &memConvSwitchTerminalStore{
		memLogicalStore: &memLogicalStore{
			Store: base,
			convs: map[[2]string]*db.LogicalConversation{},
		},
		switches:     map[string]*db.ConversationSwitch{},
		handoffs:     map[string]json.RawMessage{},
		claimed:      map[string]bool{},
		pendingInput: map[[2]string]*db.ConversationInput{},
		unresolved:   map[[2]string]*db.ConversationInput{},
		feedByID:     map[string]db.FeedRow{},
		feed:         map[string][]db.FeedRow{},
	}
}

func (m *memConvSwitchTerminalStore) AppendFeed(_ context.Context, row db.FeedRow) error {
	m.feedMu.Lock()
	defer m.feedMu.Unlock()
	if _, exists := m.feedByID[row.ID]; exists {
		return errors.New("duplicate feed id")
	}
	m.feedByID[row.ID] = row
	m.feed[row.Conversation] = append(m.feed[row.Conversation], row)
	return nil
}

func (m *memConvSwitchTerminalStore) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	m.feedMu.Lock()
	defer m.feedMu.Unlock()
	row, ok := m.feedByID[id]
	if !ok {
		return nil, nil
	}
	cp := row
	return &cp, nil
}

func (m *memConvSwitchTerminalStore) Feed(_ context.Context, conversation string, _ time.Time, _ int) ([]db.FeedRow, error) {
	m.feedMu.Lock()
	defer m.feedMu.Unlock()
	rows := m.feed[conversation]
	out := make([]db.FeedRow, len(rows))
	copy(out, rows)
	return out, nil
}

func (m *memConvSwitchTerminalStore) rejectedNotices(conversation string) []string {
	m.feedMu.Lock()
	defer m.feedMu.Unlock()
	var out []string
	for _, row := range m.feed[conversation] {
		var body noticeBody
		if row.Kind == feedNotice && strings.HasPrefix(row.ID, "switch-rejected-") && json.Unmarshal(row.Body, &body) == nil {
			out = append(out, body.Text)
		}
	}
	return out
}

func (m *memConvSwitchTerminalStore) AdoptConversationAliases(_ context.Context, machine, session, segID, engine, _ string, _ []string) error {
	m.memLogicalStore.mu.Lock()
	defer m.memLogicalStore.mu.Unlock()
	if m.convs[[2]string{machine, session}] != nil {
		return nil
	}
	m.convs[[2]string{machine, session}] = &db.LogicalConversation{
		MachineID: machine,
		SessionID: session,
		Epoch:     1,
		Segments: []conversationlog.Segment{
			reloadSegment(segID, 1, session, engine, "sub", "active"),
		},
	}
	return nil
}

func (m *memConvSwitchTerminalStore) BeginConversationSwitch(_ context.Context, machine, session string, op db.ConversationSwitch) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := op
	cp.Phase = "preparing"
	cp.CreatedAt = time.Now().UTC()
	m.switches[op.OperationID] = &cp
	m.memLogicalStore.mu.Lock()
	if c := m.convs[[2]string{machine, session}]; c != nil {
		sw := cp
		c.Switch = &sw
	}
	m.memLogicalStore.mu.Unlock()
	return nil
}

func (m *memConvSwitchTerminalStore) ConversationSwitch(_ context.Context, _, _, opID string) (*db.ConversationSwitch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	op := m.switches[opID]
	if op == nil {
		return nil, nil
	}
	cp := *op
	return &cp, nil
}

func (m *memConvSwitchTerminalStore) setSwitchPhase(machine, session, opID, phase, errText string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	op := m.switches[opID]
	if op == nil {
		op = &db.ConversationSwitch{OperationID: opID, ExpectedEpoch: 1}
		m.switches[opID] = op
	}
	op.Phase = phase
	op.Error = errText
	m.memLogicalStore.mu.Lock()
	if c := m.convs[[2]string{machine, session}]; c != nil {
		if phase == "accepted" || phase == "rejected" {
			c.Switch = nil
		} else {
			sw := *op
			c.Switch = &sw
		}
	}
	m.memLogicalStore.mu.Unlock()
}

func (m *memConvSwitchTerminalStore) ResolveConversationDelivery(context.Context, string, string, string, int64, string, string) error {
	return nil
}
func (m *memConvSwitchTerminalStore) RequeueConversationInput(context.Context, string, string, string, int64, string) error {
	return nil
}
func (m *memConvSwitchTerminalStore) RecordConversationPreparedCandidate(context.Context, db.ConversationPreparedCandidate) error {
	return nil
}
func (m *memConvSwitchTerminalStore) ConversationPreparedCandidates(context.Context) ([]db.ConversationPreparedCandidate, error) {
	return nil, nil
}
func (m *memConvSwitchTerminalStore) ConversationPreparedCandidateDone(context.Context, string, string) error {
	return nil
}
func (m *memConvSwitchTerminalStore) PutConversationHandoff(_ context.Context, _, _, opID string, raw json.RawMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.handoffs[opID] = append(json.RawMessage(nil), raw...)
	return nil
}
func (m *memConvSwitchTerminalStore) ConversationPreparation(_ context.Context, _, _, opID string) (json.RawMessage, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append(json.RawMessage(nil), m.handoffs[opID]...), m.claimed[opID], nil
}
func (m *memConvSwitchTerminalStore) ConversationPendingHandoff(context.Context, string, string, string) (json.RawMessage, error) {
	return nil, nil
}
func (m *memConvSwitchTerminalStore) ClearConversationPreparedSupervision(context.Context, string, string, string) error {
	return nil
}
func (m *memConvSwitchTerminalStore) ClaimConversationPreparation(_ context.Context, _, _, opID, _ string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.claimed[opID] {
		return false, nil
	}
	m.claimed[opID] = true
	return true, nil
}
func (m *memConvSwitchTerminalStore) ConversationPreparedSession(context.Context, string, string, string, string, int64) (string, error) {
	return "", nil
}
func (m *memConvSwitchTerminalStore) ResolveConversationPreparation(_ context.Context, machine, session, opID, outcome, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.resolvePrepErr != nil {
		return m.resolvePrepErr
	}
	if op := m.switches[opID]; op != nil {
		op.Phase = outcome
		op.Error = reason
	}
	if outcome == "rejected" {
		m.memLogicalStore.mu.Lock()
		if c := m.convs[[2]string{machine, session}]; c != nil {
			c.Switch = nil
		}
		m.memLogicalStore.mu.Unlock()
	}
	return nil
}
func (m *memConvSwitchTerminalStore) ConversationUnresolvedInput(_ context.Context, machine, session string) (*db.ConversationInput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	in := m.unresolved[[2]string{machine, session}]
	if in == nil {
		return nil, nil
	}
	cp := *in
	return &cp, nil
}
func (m *memConvSwitchTerminalStore) ConversationInputPending(_ context.Context, machine, session string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pendingInput[[2]string{machine, session}] != nil, nil
}
func (m *memConvSwitchTerminalStore) ConversationsWithPendingInput(context.Context) (map[[2]string]bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[[2]string]bool{}
	for k, in := range m.pendingInput {
		out[k] = in != nil
	}
	return out, nil
}
func (m *memConvSwitchTerminalStore) ClaimConversationInput(_ context.Context, machine, session string, _ int64) (*db.ConversationInput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	in := m.pendingInput[[2]string{machine, session}]
	if in == nil {
		return nil, nil
	}
	delete(m.pendingInput, [2]string{machine, session})
	cp := *in
	return &cp, nil
}
func (m *memConvSwitchTerminalStore) AcceptIdleConversationSwitch(_ context.Context, machine, session, opID string, _ int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.acceptIdle {
		return false, nil
	}
	if op := m.switches[opID]; op != nil {
		op.Phase = "accepted"
	}
	m.memLogicalStore.mu.Lock()
	if c := m.convs[[2]string{machine, session}]; c != nil {
		c.Switch = nil
	}
	m.memLogicalStore.mu.Unlock()
	return true, nil
}
func (m *memConvSwitchTerminalStore) CancelConversationSwitch(_ context.Context, machine, session, opID string, _ int64, reason string) (bool, error) {
	m.setSwitchPhase(machine, session, opID, "rejected", reason)
	return true, nil
}
func (m *memConvSwitchTerminalStore) NoteConversationSwitchError(context.Context, string, string, string, string) error {
	return nil
}
func (m *memConvSwitchTerminalStore) ConversationClosures(context.Context) ([][2]string, error) {
	return nil, nil
}
func (m *memConvSwitchTerminalStore) ConversationClosureDone(context.Context, string, string) error {
	return nil
}
func (m *memConvSwitchTerminalStore) RequeueClaimedConversationInput(context.Context, string, string, int64, db.ConversationInput, string) error {
	return nil
}
func (m *memConvSwitchTerminalStore) ConversationInputClaimCurrent(context.Context, string, string, int64, db.ConversationInput) (bool, error) {
	return true, nil
}
func (m *memConvSwitchTerminalStore) ResolveClaimedConversationDelivery(_ context.Context, machine, session string, _ int64, _ db.ConversationInput, opID, outcome string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if opID != "" {
		if op := m.switches[opID]; op != nil {
			op.Phase = outcome
		}
		m.memLogicalStore.mu.Lock()
		if c := m.convs[[2]string{machine, session}]; c != nil {
			if outcome == "rejected" {
				for i := range c.Segments {
					if c.Switch != nil && c.Segments[i].ID == c.Switch.SourceSegment {
						c.Segments[i].State = "active"
					} else {
						c.Segments[i].State = "abandoned"
					}
				}
				c.Epoch++
				c.Switch = nil
			}
		}
		m.memLogicalStore.mu.Unlock()
	}
	return nil
}
func (m *memConvSwitchTerminalStore) ResolveHistoricalConversationDelivery(context.Context, string, string, int64, db.ConversationInput, string) error {
	return nil
}
func (m *memConvSwitchTerminalStore) NoteConversationInputBlocked(context.Context, string, string, int64, db.ConversationInput, string) error {
	return nil
}
func (m *memConvSwitchTerminalStore) ResolveConversationInputManually(context.Context, string, string, string, db.ConversationInputResolution) error {
	return nil
}
func (m *memConvSwitchTerminalStore) MarkConversationSegmentDispatched(context.Context, string, string, string) error {
	return nil
}

var (
	_ logicalSwitchStore       = (*memConvSwitchTerminalStore)(nil)
	_ logicalDeliveryStore     = (*memConvSwitchTerminalStore)(nil)
	_ logicalSegmentInputStore = (*memConvSwitchTerminalStore)(nil)
)

func newConvSwitchTerminalFixture(t *testing.T) (*Service, *fakeHub, *memConvSwitchTerminalStore) {
	t.Helper()
	base := &memStore{}
	st := newMemConvSwitchTerminalStore(base)
	f := newFakeHub().withMachine()
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: func(string, ...any) {}}))
	setSettings(t, s, func(cfg *Settings) { cfg.Main = "main-chat" })
	oldModel := "old-model"
	f.mu.Lock()
	for _, id := range []string{"main-chat", "fresh-chat", "busy-chat"} {
		f.known[id] = true
	}
	f.sessions["server"] = []proto.Session{
		{SessionID: "main-chat", MachineID: "server", Assistant: true, Title: "Main", Agent: "claude", Launcher: "sub", Model: oldModel, RequestedModel: &oldModel, Status: proto.StatusIdle, State: proto.StateIdle, Rev: 100},
		{SessionID: "fresh-chat", MachineID: "server", Assistant: true, Title: "Fresh Chat", Agent: "claude", Launcher: "sub", Model: oldModel, RequestedModel: &oldModel, Effort: "high", Status: proto.StatusIdle, State: proto.StateIdle, Rev: 100},
		{SessionID: "busy-chat", MachineID: "server", Assistant: true, Title: "Busy Chat", Agent: "claude", Launcher: "sub", Model: oldModel, RequestedModel: &oldModel, Effort: "medium", Status: proto.StatusWorking, State: proto.StateWorking, Rev: 100},
	}
	f.mu.Unlock()
	putLaunchers(t, s,
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "sub", Agent: "claude", BaseURL: "https://provider.example", Model: "old-model", Models: []proto.ProviderModel{{ID: "old-model"}, {ID: "new-model"}}}},
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "fallback", Agent: "codex", BaseURL: "https://provider.example", Model: "codex-model", Models: []proto.ProviderModel{{ID: "codex-model"}}}},
	)
	f.answerNode("assistant.segment.check", func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		engine := "codex"
		if p["launcher"] == "sub" || p["launcher"] == "claude" {
			engine = "claude"
		}
		return segmentTarget{Registered: true, Engine: engine, SupervisionPolicy: true, Prepare: true}, nil
	})
	f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
		toSeq := 1
		return historyPage{History: "gen-1", ToSeq: &toSeq}, nil
	})
	f.answerNode(DeviceSessionModes, func(string, json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	f.answerNode(DeviceSessionSwitch, func(string, json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	f.answerNode("assistant.segment.restore", func(string, json.RawMessage) (any, error) {
		return map[string]bool{"ok": true}, nil
	})
	return s, f, st
}

type convSwitchTerminalDecodedItem struct {
	ConversationID string `json:"conversation_id"`
	OperationID    string `json:"operation_id"`
	Outcome        string `json:"outcome"`
	Phase          string `json:"phase"`
	Reason         string `json:"reason"`
	Code           string `json:"code"`
	Level          string `json:"level"`
}

type convSwitchTerminalDecodedReport struct {
	BatchID   string                          `json:"batch_id"`
	Preview   bool                            `json:"preview"`
	RestoreOf string                          `json:"restore_of"`
	Settled   *bool                           `json:"settled"`
	Note      string                          `json:"note"`
	Items     []convSwitchTerminalDecodedItem `json:"items"`
}

func decodeConvSwitchTerminalReport(t *testing.T, raw string) convSwitchTerminalDecodedReport {
	t.Helper()
	if !strings.HasPrefix(strings.TrimSpace(raw), "{") {
		t.Fatalf("expected valid JSON object without non-JSON prefix, got: %q", raw)
	}
	var report convSwitchTerminalDecodedReport
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		t.Fatalf("unmarshal report %q: %v", raw, err)
	}
	if report.Settled == nil {
		t.Fatalf("report must include explicit settled field: %s", raw)
	}
	// Verify backward compatibility with existing JSON unmarshal structs lacking phase/settled/note.
	var legacy conversationSwitchTestReport
	if err := json.Unmarshal([]byte(raw), &legacy); err != nil {
		t.Fatalf("legacy unmarshal failed on %q: %v", raw, err)
	}
	return report
}

func TestConversationSwitchReportPhaseSettledAndJSONValidity(t *testing.T) {
	ctx := ownerConfirmed(context.Background())

	t.Run("preview reports settled=false for actionable items and omits phase", func(t *testing.T) {
		s, _, _ := newConvSwitchTerminalFixture(t)
		code, raw := conversationSwitchTestCall(t, s, http.MethodPost, "/api/v1/assistant/conversation-switches", "",
			`{"conversation_ids":["fresh-chat","busy-chat"],"launcher":"fallback","model":"codex-model","preview":true}`)
		if code != http.StatusOK {
			t.Fatalf("preview HTTP status %d: %s", code, raw)
		}
		report := decodeConvSwitchTerminalReport(t, string(raw))
		if !report.Preview || *report.Settled || report.Note != "" {
			t.Fatalf("unexpected preview envelope: %+v", report)
		}
		for _, item := range report.Items {
			if item.Phase != "" {
				t.Fatalf("preview item must omit phase, got %+v", item)
			}
		}
	})

	t.Run("synchronous in-place switch returns settled=true and phase=accepted", func(t *testing.T) {
		s, _, _ := newConvSwitchTerminalFixture(t)
		text, err := s.runTool(ctx, "server", "main-chat", "conversations_switch",
			json.RawMessage(`{"conversation_ids":["fresh-chat"],"launcher":"sub","model":"new-model","effort":"high"}`))
		if err != nil {
			t.Fatalf("in-place conversations_switch: %v", err)
		}
		report := decodeConvSwitchTerminalReport(t, text)
		if !*report.Settled || report.BatchID == "" || report.Note == "" {
			t.Fatalf("in-place report must be settled with note: %+v", report)
		}
		if len(report.Items) != 1 || report.Items[0].Outcome != conversationSwitchSwitched || report.Items[0].Phase != "accepted" {
			t.Fatalf("in-place item expected outcome=switched phase=accepted: %+v", report.Items)
		}
	})

	t.Run("async handoff projects phase transitions and settled flag across polls", func(t *testing.T) {
		s, _, st := newConvSwitchTerminalFixture(t)
		text, err := s.runTool(ctx, "server", "main-chat", "conversations_switch",
			json.RawMessage(`{"conversation_ids":["fresh-chat","busy-chat"],"launcher":"fallback","model":"codex-model"}`))
		if err != nil {
			t.Fatalf("handoff conversations_switch: %v", err)
		}
		started := decodeConvSwitchTerminalReport(t, text)
		if *started.Settled || started.BatchID == "" || !strings.Contains(started.Note, started.BatchID) {
			t.Fatalf("initial async handoff must be unsettled with batch_id polling note: %+v", started)
		}
		itemByID := func(r convSwitchTerminalDecodedReport, id string) convSwitchTerminalDecodedItem {
			for _, it := range r.Items {
				if it.ConversationID == id {
					return it
				}
			}
			t.Fatalf("missing item %s in %+v", id, r)
			return convSwitchTerminalDecodedItem{}
		}
		fresh := itemByID(started, "fresh-chat")
		busy := itemByID(started, "busy-chat")
		if fresh.Outcome != conversationSwitchSwitching || fresh.Phase != "preparing" || fresh.OperationID == "" {
			t.Fatalf("fresh-chat initial state: %+v", fresh)
		}
		if busy.Outcome != conversationSwitchQueued || busy.Phase != "" {
			t.Fatalf("busy-chat initial queued state must omit phase: %+v", busy)
		}

		for _, phase := range []string{"prepared", "in_doubt", "active"} {
			st.setSwitchPhase("server", "fresh-chat", fresh.OperationID, phase, "")
			pollText, pollErr := s.runTool(ctx, "server", "main-chat", "conversations_switch",
				json.RawMessage(`{"batch_id":"`+started.BatchID+`"}`))
			if pollErr != nil {
				t.Fatalf("poll phase %s: %v", phase, pollErr)
			}
			polled := decodeConvSwitchTerminalReport(t, pollText)
			if *polled.Settled {
				t.Fatalf("phase %s must keep settled=false: %+v", phase, polled)
			}
			gotFresh := itemByID(polled, "fresh-chat")
			if gotFresh.Outcome != conversationSwitchSwitching || gotFresh.Phase != phase {
				t.Fatalf("expected switching/%s, got %+v", phase, gotFresh)
			}
		}

		// Accepting fresh-chat while busy-chat is still queued keeps report unsettled.
		st.acceptIdle = true
		pollText, err := s.runTool(ctx, "server", "main-chat", "conversations_switch",
			json.RawMessage(`{"batch_id":"`+started.BatchID+`"}`))
		if err != nil {
			t.Fatalf("poll accepted: %v", err)
		}
		partial := decodeConvSwitchTerminalReport(t, pollText)
		if *partial.Settled {
			t.Fatalf("batch with queued item must remain settled=false: %+v", partial)
		}
		if gotFresh := itemByID(partial, "fresh-chat"); gotFresh.Outcome != conversationSwitchSwitched || gotFresh.Phase != "accepted" {
			t.Fatalf("fresh-chat after idle accept: %+v", gotFresh)
		}

		// Rejecting busy-chat settles the batch with phase=rejected and reason.
		st.setSwitchPhase("server", "busy-chat", busy.OperationID, "rejected", "preparation refused")
		finalText, err := s.runTool(ctx, "server", "main-chat", "conversations_switch",
			json.RawMessage(`{"batch_id":"`+started.BatchID+`"}`))
		if err != nil {
			t.Fatalf("poll final: %v", err)
		}
		final := decodeConvSwitchTerminalReport(t, finalText)
		if !*final.Settled || !strings.Contains(final.Note, "partial") {
			t.Fatalf("settled partial batch: %+v", final)
		}
		gotBusy := itemByID(final, "busy-chat")
		if gotBusy.Outcome != conversationSwitchRefused || gotBusy.Phase != "rejected" || gotBusy.Reason != "preparation refused" {
			t.Fatalf("busy-chat rejected terminal state: %+v", gotBusy)
		}
	})

	t.Run("all-refused non-preview execution reports settled=true and phase=rejected", func(t *testing.T) {
		s, _, _ := newConvSwitchTerminalFixture(t)
		text, err := s.runTool(ctx, "server", "main-chat", "conversations_switch",
			json.RawMessage(`{"conversation_ids":["busy-chat"],"launcher":"sub","model":"old-model","effort":"medium","fresh_segment":true}`))
		if err != nil {
			t.Fatalf("busy fresh_segment: %v", err)
		}
		report := decodeConvSwitchTerminalReport(t, text)
		if !*report.Settled || report.BatchID != "" || len(report.Items) != 1 {
			t.Fatalf("all-refused report: %+v", report)
		}
		if report.Items[0].Outcome != conversationSwitchRefused || report.Items[0].Phase != "rejected" || report.Items[0].Code != assistantwire.CodeConversationBusy {
			t.Fatalf("refused item: %+v", report.Items[0])
		}
	})

	t.Run("legacy persisted batch without phase projects terminal phase on read", func(t *testing.T) {
		s, _, st := newConvSwitchTerminalFixture(t)
		state := map[string]any{"batches": []any{map[string]any{
			"id": "legacy-batch", "created_at": time.Now().UTC(),
			"items": []any{map[string]any{"machine": "server", "conversation_id": "fresh-chat", "outcome": "switched"}},
		}}}
		if err := st.PutSetting(context.Background(), conversationSwitchesKey, state); err != nil {
			t.Fatal(err)
		}
		code, raw := conversationSwitchTestCall(t, s, http.MethodGet, "/api/v1/assistant/conversation-switches/legacy-batch", "", "")
		if code != http.StatusOK {
			t.Fatalf("HTTP status %d: %s", code, raw)
		}
		report := decodeConvSwitchTerminalReport(t, string(raw))
		if !*report.Settled || len(report.Items) != 1 || report.Items[0].Phase != "accepted" {
			t.Fatalf("legacy batch report: %+v", report)
		}
	})
}

func TestLogicalSwitchNonTimeoutRejectedNoticesAreIdempotent(t *testing.T) {
	setupPreparing := func(t *testing.T, opID string, clear bool) (*Service, *fakeHub, *memConvSwitchTerminalStore, *db.LogicalConversation) {
		t.Helper()
		s, f, st := newConvSwitchTerminalFixture(t)
		reqPayload, _ := json.Marshal(logicalSwitchRequest{
			OperationID:   opID,
			ExpectedEpoch: 1,
			MachineID:     "server",
			Launcher:      "fallback",
			Model:         "codex-model",
		})
		if clear {
			reqPayload, _ = json.Marshal(directionClearOperation{
				Clear: &directionClearIntent{
					Target: logicalSwitchRequest{
						OperationID:   opID,
						ExpectedEpoch: 1,
						MachineID:     "server",
						Launcher:      "fallback",
						Model:         "codex-model",
					},
				},
			})
		}
		op := &db.ConversationSwitch{
			OperationID:   opID,
			ExpectedEpoch: 1,
			SourceSegment: "seg-1",
			Request:       reqPayload,
			Phase:         "preparing",
			CreatedAt:     time.Now().UTC(),
		}
		c := &db.LogicalConversation{
			MachineID: "server",
			SessionID: "fresh-chat",
			Epoch:     1,
			Segments:  []conversationlog.Segment{reloadSegment("seg-1", 1, "fresh-chat", "claude", "sub", "active")},
			Switch:    op,
		}
		st.convs[[2]string{"server", "fresh-chat"}] = c
		st.switches[opID] = op
		st.handoffs[opID] = json.RawMessage(`{"summary":"existing handoff"}`)
		return s, f, st, c
	}

	t.Run("line 814 supervision policy error posts idempotent rejected notice", func(t *testing.T) {
		s, _, st, c := setupPreparing(t, "op-policy-err", false)
		setSettings(t, s, func(cfg *Settings) { cfg.Leaders = []string{"fresh-chat"} })
		base := st.Store.(*memStore)
		base.failKey(guestsKey, errors.New("guest registry unavailable"))
		err := s.advanceLogicalSwitch(context.Background(), st, c, nil)
		if err == nil || !strings.Contains(err.Error(), "guest registry unavailable") {
			t.Fatalf("expected supervisionInstructions policy error, got %v", err)
		}
		if op := st.switches["op-policy-err"]; op.Phase != "rejected" || op.Error != "preparation unavailable" {
			t.Fatalf("unexpected switch state: %+v", op)
		}
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			notices := st.rejectedNotices(conv)
			if len(notices) != 1 || !strings.Contains(notices[0], "fallback") || !strings.Contains(notices[0], "sub") || !strings.Contains(notices[0], "preparation unavailable") {
				t.Fatalf("%s expected 1 rejected notice, got %q", conv, notices)
			}
		}
		s.logicalSwitchRejectedNotice(context.Background(), c, st.switches["op-policy-err"], "preparation unavailable")
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			if got := st.rejectedNotices(conv); len(got) != 1 {
				t.Fatalf("%s duplicate rejected notice written: %q", conv, got)
			}
		}
	})

	t.Run("line 839 prepareSpace error posts idempotent rejected notice", func(t *testing.T) {
		s, f, st, c := setupPreparing(t, "op-space-err", false)
		f.mu.Lock()
		for i := range f.sessions["server"] {
			if f.sessions["server"][i].SessionID == "fresh-chat" {
				f.sessions["server"][i].Space = "unknown-space"
			}
		}
		f.mu.Unlock()
		err := s.advanceLogicalSwitch(context.Background(), st, c, nil)
		if err == nil || !strings.Contains(err.Error(), "has no directory") {
			t.Fatalf("expected prepareSpace error, got %v", err)
		}
		if op := st.switches["op-space-err"]; op.Phase != "rejected" || op.Error != "preparation unavailable" {
			t.Fatalf("unexpected switch state: %+v", op)
		}
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			notices := st.rejectedNotices(conv)
			if len(notices) != 1 || !strings.Contains(notices[0], "fallback") || !strings.Contains(notices[0], "sub") || !strings.Contains(notices[0], "preparation unavailable") {
				t.Fatalf("%s expected 1 rejected notice, got %q", conv, notices)
			}
		}
		// Re-calling logicalSwitchRejectedNotice must stay idempotent via appendFeedOnce.
		s.logicalSwitchRejectedNotice(context.Background(), c, st.switches["op-space-err"], "preparation unavailable")
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			if got := st.rejectedNotices(conv); len(got) != 1 {
				t.Fatalf("%s duplicate rejected notice written: %q", conv, got)
			}
		}
	})

	t.Run("line 861 deterministic prepare refusal posts idempotent rejected notice", func(t *testing.T) {
		s, f, st, c := setupPreparing(t, "op-prepare-refused", false)
		f.answerNode("assistant.segment.prepare", func(string, json.RawMessage) (any, error) {
			return nil, apierr.ErrOffline
		})
		if err := s.advanceLogicalSwitch(context.Background(), st, c, nil); err != nil {
			t.Fatalf("expected deterministic prepare refusal to resolve cleanly, got %v", err)
		}
		if op := st.switches["op-prepare-refused"]; op.Phase != "rejected" || op.Error != "preparation refused" {
			t.Fatalf("unexpected switch state: %+v", op)
		}
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			notices := st.rejectedNotices(conv)
			if len(notices) != 1 || !strings.Contains(notices[0], "fallback") || !strings.Contains(notices[0], "sub") || !strings.Contains(notices[0], "preparation refused") {
				t.Fatalf("%s expected 1 rejected notice, got %q", conv, notices)
			}
		}
		// Idempotency check.
		s.logicalSwitchRejectedNotice(context.Background(), c, st.switches["op-prepare-refused"], "preparation refused")
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			if got := st.rejectedNotices(conv); len(got) != 1 {
				t.Fatalf("%s duplicate rejected notice: %q", conv, got)
			}
		}
	})

	t.Run("failed ResolveConversationPreparation does not emit spurious notice", func(t *testing.T) {
		s, f, st, c := setupPreparing(t, "op-epoch-lost", false)
		st.resolvePrepErr = db.ErrConversationEpoch
		f.answerNode("assistant.segment.prepare", func(string, json.RawMessage) (any, error) {
			return nil, apierr.ErrOffline
		})
		if err := s.advanceLogicalSwitch(context.Background(), st, c, nil); !errors.Is(err, db.ErrConversationEpoch) {
			t.Fatalf("expected ErrConversationEpoch, got %v", err)
		}
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			if got := st.rejectedNotices(conv); len(got) != 0 {
				t.Fatalf("%s must not emit notice when ResolveConversationPreparation fails: %q", conv, got)
			}
		}
	})

	t.Run("direction clear rejection does not emit launcher-switch notice", func(t *testing.T) {
		s, f, st, c := setupPreparing(t, "op-clear-refused", true)
		clear := clearIntent(c.Switch)
		f.answerNode("assistant.segment.prepare", func(string, json.RawMessage) (any, error) {
			return nil, apierr.ErrOffline
		})
		if err := s.advanceLogicalSwitch(context.Background(), st, c, clear); err != nil {
			t.Fatalf("direction clear prepare refusal: %v", err)
		}
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			if got := st.rejectedNotices(conv); len(got) != 0 {
				t.Fatalf("%s direction clear must not emit launcher-switch notice: %q", conv, got)
			}
		}
	})

	t.Run("line 1267 terminal first-turn rejection posts idempotent notice naming source launcher", func(t *testing.T) {
		s, f, st, _ := setupPreparing(t, "op-first-turn-rejected", false)
		reqPayload, _ := json.Marshal(logicalSwitchRequest{
			OperationID:   "op-first-turn-rejected",
			ExpectedEpoch: 1,
			MachineID:     "server",
			Launcher:      "fallback",
			Model:         "codex-model",
		})
		op := &db.ConversationSwitch{
			OperationID:   "op-first-turn-rejected",
			ExpectedEpoch: 1,
			SourceSegment: "seg-1",
			TargetSegment: "seg-2",
			Request:       reqPayload,
			Phase:         "active",
		}
		c := &db.LogicalConversation{
			MachineID: "server",
			SessionID: "fresh-chat",
			Epoch:     2,
			Segments: []conversationlog.Segment{
				reloadSegment("seg-1", 1, "fresh-chat", "claude", "sub", "retired"),
				reloadSegment("seg-2", 2, "prepared-chat-1", "codex", "fallback", "active"),
			},
			Switch: op,
		}
		st.convs[[2]string{"server", "fresh-chat"}] = c
		st.switches["op-first-turn-rejected"] = op
		st.handoffs["op-first-turn-rejected"] = json.RawMessage(`{"summary":"handoff"}`)
		payload, _ := json.Marshal(logicalInput{
			Method: DeviceSessionSend,
			Params: map[string]any{"session_id": "fresh-chat", "text": "hello", "client_msg_id": "msg-1"},
		})
		st.pendingInput[[2]string{"server", "fresh-chat"}] = &db.ConversationInput{
			ClientMsgID: "msg-1",
			Epoch:       2,
			Payload:     payload,
		}
		f.answerNode(DeviceSessionSend, func(string, json.RawMessage) (any, error) {
			return nil, apierr.ErrOffline
		})
		// Pass a snapshot copy, matching what db.DB.LogicalConversation returns.
		snap, err := st.LogicalConversation(context.Background(), "server", "fresh-chat")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.drainLogicalInput(context.Background(), st, snap); !errors.Is(err, apierr.ErrOffline) {
			t.Fatalf("expected ErrOffline from first-turn send, got %v", err)
		}
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			notices := st.rejectedNotices(conv)
			if len(notices) != 1 || !strings.Contains(notices[0], "fallback") || !strings.Contains(notices[0], "sub") {
				t.Fatalf("%s expected 1 first-turn rejected notice naming source & target, got %q", conv, notices)
			}
		}
		s.logicalSwitchRejectedNotice(context.Background(), c, op, "retry")
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			if got := st.rejectedNotices(conv); len(got) != 1 {
				t.Fatalf("%s duplicate notice after retry: %q", conv, got)
			}
		}
	})

	t.Run("reconcileLogicalInput rejected receipt posts idempotent notice", func(t *testing.T) {
		s, f, st, _ := setupPreparing(t, "op-receipt-rejected", false)
		reqPayload, _ := json.Marshal(logicalSwitchRequest{
			OperationID:   "op-receipt-rejected",
			ExpectedEpoch: 1,
			MachineID:     "server",
			Launcher:      "fallback",
			Model:         "codex-model",
		})
		op := &db.ConversationSwitch{
			OperationID:   "op-receipt-rejected",
			ExpectedEpoch: 1,
			SourceSegment: "seg-1",
			TargetSegment: "seg-2",
			Request:       reqPayload,
			Phase:         "active",
		}
		active := reloadSegment("seg-2", 2, "prepared-chat-1", "codex", "fallback", "active")
		c := &db.LogicalConversation{
			MachineID: "server",
			SessionID: "fresh-chat",
			Epoch:     2,
			Segments: []conversationlog.Segment{
				reloadSegment("seg-1", 1, "fresh-chat", "claude", "sub", "retired"),
				active,
			},
			Switch: op,
		}
		st.convs[[2]string{"server", "fresh-chat"}] = c
		st.switches["op-receipt-rejected"] = op
		f.answerNode("assistant.segment.input", func(string, json.RawMessage) (any, error) {
			return map[string]bool{"rejected": true}, nil
		})
		in := db.ConversationInput{
			ClientMsgID:     "msg-in-doubt",
			Epoch:           2,
			State:           "in_doubt",
			DispatchEpoch:   2,
			DispatchSegment: "seg-2",
			DispatchMachine: "server",
			DispatchSession: "prepared-chat-1",
		}
		snap, err := st.LogicalConversation(context.Background(), "server", "fresh-chat")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.reconcileLogicalInput(context.Background(), st, snap, active, in); err != nil {
			t.Fatalf("reconcileLogicalInput: %v", err)
		}
		for _, conv := range []string{"main-chat", "fresh-chat"} {
			notices := st.rejectedNotices(conv)
			if len(notices) != 1 || !strings.Contains(notices[0], "fallback") || !strings.Contains(notices[0], "sub") {
				t.Fatalf("%s expected 1 receipt-rejected notice, got %q", conv, notices)
			}
		}
	})
}

func TestConversationSwitchToolPromptDescribesAsyncPollingAndTerminalStates(t *testing.T) {
	for _, lang := range []string{"", "en", "ja"} {
		tool := prompts.Tool("conversations_switch", lang)
		for _, want := range []string{"asynchronously", "settled: false", "batch_id", `outcome: "switched"`, "settled: true", `phase: "accepted"`, `phase: "rejected"`, "reason"} {
			if !strings.Contains(tool.Description, want) {
				t.Errorf("conversations_switch(%q) description missing %q: %s", lang, want, tool.Description)
			}
		}
	}
}
