package extmgr

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
)

type recallableOutboundPlugin struct {
	testOutboundConnector
	mu       sync.Mutex
	recalled []connector.SentMessage
}

func (p *recallableOutboundPlugin) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}
func (p *recallableOutboundPlugin) CanRecall(action string, age time.Duration) bool {
	return action == "outbound_send" && age >= 0 && age <= 24*time.Hour
}
func (p *recallableOutboundPlugin) Recall(_ context.Context, m connector.SentMessage) error {
	p.mu.Lock()
	p.recalled = append(p.recalled, m)
	p.mu.Unlock()
	return nil
}

type memoryRecallSettlementStore struct {
	Store
	mu   sync.Mutex
	rows map[int64]db.SentAsUser
}

func (s *memoryRecallSettlementStore) SentAsUserByID(_ context.Context, id int64) (db.SentAsUser, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	return r, ok, nil
}

func (s *memoryRecallSettlementStore) MarkSentAsUserRecalled(_ context.Context, id int64, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	if !ok || r.RecalledAt != nil {
		return false, nil
	}
	r.RecalledAt = &at
	s.rows[id] = r
	return true, nil
}

// End-to-end verification that a message sent via InboxOutboundSend on an external
// CapOutboundSend + CapRecall plugin and settled onto sent_as_user can be recalled
// through extmgr.RecallSent with its merged target and message_ref.
func TestExtmgrOutboundPluginSendAndRecallEndToEnd(t *testing.T) {
	plug := &recallableOutboundPlugin{
		testOutboundConnector: testOutboundConnector{
			id:   "plugrecall",
			name: "Recallable Plugin",
			caps: []connector.Capability{connector.CapStatus, connector.CapOutboundSend, connector.CapRecall},
			sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{
					Outcome:      connector.OutboundOutcomeSent,
					MessageRef:   "om_plug_e2e_1",
					RecallAction: "outbound_send",
					Target:       map[string]string{"conversation": req.ResolvedTarget, "account": "2"},
				}, nil
			},
		},
	}

	reg := connector.NewRegistry(nil)
	if err := reg.Add(plug); err != nil {
		t.Fatal(err)
	}

	store := &memoryRecallSettlementStore{rows: map[int64]db.SentAsUser{}}
	m := newTestManager(t)
	m.connectors = reg
	m.store = store

	// 1. Dispatch send through extmgr.outboundSend.
	res, err := m.outboundSend(context.Background(), assistantwire.InboxOutboundSendParams{
		Connector:      "plugrecall",
		OptionKey:      "user",
		RequestKey:     "rk_e2e_1",
		Channel:        "larkcli",
		Target:         "oc_example_group",
		ResolvedTarget: "feed_e2e_9",
		Text:           "Plugin outbound message",
	})
	if err != nil || res.Outcome != connector.OutboundOutcomeSent || res.MessageRef != "om_plug_e2e_1" {
		t.Fatalf("outboundSend = %+v, err=%v", res, err)
	}

	// 2. Simulate SetSentAsUserSettlement writing the settled row under plugrecall.
	mergedTarget := map[string]string{
		"chat":      "oc_example_group",
		"identity":  "user",
		"connector": "plugrecall",
	}
	for k, v := range res.Target {
		if _, exists := mergedTarget[k]; !exists {
			mergedTarget[k] = v
		}
	}
	targetJSON, _ := json.Marshal(mergedTarget)
	store.rows[1] = db.SentAsUser{
		ID:         1,
		At:         time.Now().UTC(),
		Connector:  "plugrecall",
		Action:     res.RecallAction,
		Target:     targetJSON,
		Text:       "Plugin outbound message",
		MessageRef: res.MessageRef,
		LetThrough: json.RawMessage(`{"kind":"card","selected_sender":"plugrecall:user","outcome":"sent"}`),
	}

	// 3. Recall through extmgr.RecallSent.
	row, err := m.RecallSent(context.Background(), 1, func(context.Context, db.SentAsUser) error { return nil })
	if err != nil {
		t.Fatalf("RecallSent failed: %v", err)
	}
	if row.RecalledAt == nil {
		t.Fatal("expected RecalledAt to be set")
	}
	plug.mu.Lock()
	defer plug.mu.Unlock()
	if len(plug.recalled) != 1 || plug.recalled[0].Ref != "om_plug_e2e_1" || plug.recalled[0].Action != "outbound_send" {
		t.Fatalf("plugin Recall received %+v", plug.recalled)
	}
	var gotTarget map[string]string
	_ = json.Unmarshal(plug.recalled[0].Target, &gotTarget)
	if gotTarget["conversation"] != "feed_e2e_9" || gotTarget["account"] != "2" {
		t.Fatalf("plugin Recall target = %+v", gotTarget)
	}
}
