package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

type previewRecordedTell struct {
	event  string
	params json.RawMessage
}

type previewTestHub struct {
	*autonomyTestHub
	tellMu    sync.Mutex
	told      []previewRecordedTell
	liveCards map[string]proto.Interaction
}

func newPreviewTestHub() *previewTestHub {
	base := newAutonomyTestHub(assistant.Device{
		ID:        "mac",
		Name:      "Mac",
		Home:      "/home/dev",
		Online:    true,
		Reachable: true,
	})
	base.sessions["mac"] = []proto.Session{
		{SessionID: "main-sess", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
		{SessionID: "codex-sess", Assistant: false, Cwd: "/home/dev/work", PermissionMode: "default"},
		{SessionID: "s1", Assistant: false, Cwd: "/home/dev/work", PermissionMode: "default"},
	}
	return &previewTestHub{autonomyTestHub: base, liveCards: map[string]proto.Interaction{}}
}

func (h *previewTestHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Owner:     "owner",
		Assistant: assistantwire.Placement{MachineID: "mac"},
	}, nil
}

func (h *previewTestHub) recordEvent(event string, raw json.RawMessage) {
	h.tellMu.Lock()
	h.told = append(h.told, previewRecordedTell{event: event, params: append(json.RawMessage(nil), raw...)})
	switch event {
	case assistantwire.EventFleetInteraction:
		var fi assistantwire.FleetInteraction
		if json.Unmarshal(raw, &fi) == nil && fi.Interaction.ID != "" {
			h.liveCards[fi.Interaction.ID] = fi.Interaction
		}
	case assistantwire.EventFleetInteractions:
		var snap assistantwire.FleetInteractions
		if json.Unmarshal(raw, &snap) == nil {
			h.liveCards = make(map[string]proto.Interaction, len(snap.Interactions))
			for _, ix := range snap.Interactions {
				h.liveCards[ix.ID] = ix
			}
		}
	case assistantwire.EventFleetResolved:
		var resolved assistantwire.FleetResolved
		if json.Unmarshal(raw, &resolved) == nil && resolved.ID != "" {
			delete(h.liveCards, string(resolved.ID))
		}
	}
	h.tellMu.Unlock()
}

func (h *previewTestHub) Tell(event string, payload any) error {
	raw, _ := json.Marshal(payload)
	h.recordEvent(event, raw)
	return h.autonomyTestHub.Tell(event, payload)
}

func (h *previewTestHub) toldOf(event string) []json.RawMessage {
	h.tellMu.Lock()
	defer h.tellMu.Unlock()
	var out []json.RawMessage
	for _, tl := range h.told {
		if tl.event == event {
			out = append(out, tl.params)
		}
	}
	return out
}

func (h *previewTestHub) liveCardList() []proto.Interaction {
	h.tellMu.Lock()
	defer h.tellMu.Unlock()
	out := make([]proto.Interaction, 0, len(h.liveCards))
	for _, ix := range h.liveCards {
		out = append(out, ix)
	}
	return out
}

type previewMemStore struct {
	*autonomyMemStore
	fmu                     sync.Mutex
	status                  map[string]string
	res                     map[string]*proto.Resolution
	recs                    []db.InteractionRecord
	always                  map[string]map[string]bool
	seen                    map[[2]string]time.Time
	hookMu                  sync.Mutex
	reviewFloorErr          error
	recordReadErr           error
	insertErr               error
	onReviewFloorWrite      func(context.Context, proto.Interaction) error
	onAfterReviewFloorWrite func(context.Context, proto.Interaction)
}

func newPreviewMemStore() *previewMemStore {
	return &previewMemStore{
		autonomyMemStore: &autonomyMemStore{MemStore: &platformtest.MemStore{}},
		status:           map[string]string{},
		res:              map[string]*proto.Resolution{},
		always:           map[string]map[string]bool{},
		seen:             map[[2]string]time.Time{},
	}
}

// setDown makes every read and write of interaction rows fail with err, as a database that is away does; nil ends it.
func (m *previewMemStore) setDown(err error) {
	m.hookMu.Lock()
	defer m.hookMu.Unlock()
	m.reviewFloorErr, m.recordReadErr, m.insertErr = err, err, err
}

func (m *previewMemStore) InsertInteraction(_ context.Context, ix proto.Interaction) error {
	m.hookMu.Lock()
	err := m.insertErr
	m.hookMu.Unlock()
	if err != nil {
		return err
	}
	m.fmu.Lock()
	defer m.fmu.Unlock()
	for i := range m.recs {
		if m.recs[i].Interaction.ID != ix.ID {
			continue
		}
		same := askround.SameDurableOccurrence(ix, m.recs[i].Interaction)
		startupRelist := same && !ix.Resumable && m.recs[i].Status == "cancelled" && m.recs[i].Resolution == nil
		if ix.CreatedAt.After(m.recs[i].Interaction.CreatedAt) || startupRelist {
			m.recs[i] = db.InteractionRecord{Interaction: ix, Status: "pending"}
			m.status[ix.ID], m.res[ix.ID] = "pending", nil
		}
		return nil
	}
	m.status[ix.ID] = "pending"
	m.recs = append(m.recs, db.InteractionRecord{Interaction: ix, Status: "pending"})
	return nil
}

func (m *previewMemStore) FinishInteraction(_ context.Context, id, status string, res *proto.Resolution) error {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	m.status[id], m.res[id] = status, res
	for i := range m.recs {
		if m.recs[i].Interaction.ID == id {
			m.recs[i].Status, m.recs[i].Resolution = status, res
		}
	}
	return nil
}

func (m *previewMemStore) FinishInteractionOccurrence(_ context.Context, ix proto.Interaction, status string, res *proto.Resolution) (bool, bool, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	for i := range m.recs {
		if m.recs[i].Interaction.ID != ix.ID {
			continue
		}
		if !askround.SameDurableOccurrence(ix, m.recs[i].Interaction) {
			return false, m.recs[i].Status != "pending", nil
		}
		if m.recs[i].Status != "pending" {
			return false, true, nil
		}
		m.status[ix.ID], m.res[ix.ID] = status, res
		m.recs[i].Status, m.recs[i].Resolution = status, res
		return true, false, nil
	}
	return false, false, nil
}

func (m *previewMemStore) InteractionOutcome(_ context.Context, id string) (string, *proto.Resolution, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	return m.status[id], m.res[id], nil
}

func (m *previewMemStore) Interactions(_ context.Context, machine, session string, _ int) ([]db.InteractionRecord, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	var out []db.InteractionRecord
	for _, r := range m.recs {
		if (machine == "" || r.Interaction.MachineID == machine) && (session == "" || r.Interaction.SessionID == session) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *previewMemStore) InteractionRecord(_ context.Context, id string) (*db.InteractionRecord, error) {
	m.hookMu.Lock()
	err := m.recordReadErr
	m.hookMu.Unlock()
	if err != nil {
		return nil, err
	}
	m.fmu.Lock()
	defer m.fmu.Unlock()
	for i := range m.recs {
		if m.recs[i].Interaction.ID == id {
			cp := m.recs[i]
			return &cp, nil
		}
	}
	return nil, nil
}

func (m *previewMemStore) ExpireStaleInteractions(context.Context) ([]proto.Interaction, []proto.Interaction, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	var resumable []proto.Interaction
	for _, rec := range m.recs {
		if rec.Status == "pending" && rec.Interaction.Resumable {
			resumable = append(resumable, rec.Interaction)
		}
	}
	return resumable, nil, nil
}

func (m *previewMemStore) SetInteractionRequiresReview(ctx context.Context, ix proto.Interaction) error {
	m.hookMu.Lock()
	hook := m.onReviewFloorWrite
	after := m.onAfterReviewFloorWrite
	err := m.reviewFloorErr
	m.hookMu.Unlock()
	if hook != nil {
		if hookErr := hook(ctx, ix); hookErr != nil {
			return hookErr
		}
	}
	if err != nil {
		return err
	}
	m.fmu.Lock()
	if m.status[ix.ID] != "pending" {
		m.fmu.Unlock()
		return codexq.ErrReviewFloorNotRecorded
	}
	updated := false
	for i := range m.recs {
		if m.recs[i].Interaction.ID == ix.ID && askround.SameDurableOccurrence(ix, m.recs[i].Interaction) {
			m.recs[i].Interaction.RequiresReview = true
			updated = true
			break
		}
	}
	m.fmu.Unlock()
	if !updated {
		return codexq.ErrReviewFloorNotRecorded
	}
	if after != nil {
		after(ctx, ix)
	}
	return nil
}

func (m *previewMemStore) AllowAlways(_ context.Context, session, _ string, keys []string) error {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	if m.always[session] == nil {
		m.always[session] = map[string]bool{}
	}
	for _, k := range keys {
		m.always[session][k] = true
	}
	return nil
}

func (m *previewMemStore) AlwaysAllowed(_ context.Context, session string, keys []string) (bool, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	if len(keys) == 0 {
		return false, nil
	}
	for _, k := range keys {
		if !m.always[session][k] {
			return false, nil
		}
	}
	return true, nil
}

func (m *previewMemStore) MarkSeen(_ context.Context, machine, session string, at time.Time) error {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	m.seen[[2]string{machine, session}] = at
	return nil
}

func (m *previewMemStore) SeenTimes(context.Context) (map[[2]string]time.Time, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	out := make(map[[2]string]time.Time, len(m.seen))
	for k, v := range m.seen {
		out[k] = v
	}
	return out, nil
}

func putPreviewAssistantSettings(t testing.TB, st *previewMemStore, inlinePreviewOn bool) {
	t.Helper()
	if err := st.PutSetting(context.Background(), "assistant", map[string]any{
		"machine_id":              "mac",
		"main":                    "main-sess",
		"main_machine_id":         "mac",
		"orchestration_policy":    permissions.OrchestrationAutonomous,
		"approval_inline_preview": inlinePreviewOn,
	}); err != nil {
		t.Fatalf("PutSetting(assistant): %v", err)
	}
}

func setInlinePreview(t *testing.T, svc *assistant.Service, on bool) {
	t.Helper()
	rec := doHTTP(t, svc, http.MethodPut, "/api/v1/assistant", "full", fmt.Sprintf(`{"approval_inline_preview":%t}`, on))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/assistant = %d: %s", rec.Code, rec.Body.String())
	}
}

func safePreviewLogf(t testing.TB) func(string, ...any) {
	var mu sync.Mutex
	closed := false
	t.Cleanup(func() {
		mu.Lock()
		closed = true
		mu.Unlock()
	})
	return func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		if !closed {
			t.Logf(format, args...)
		}
	}
}

func newPreviewService(t testing.TB, hub *previewTestHub, st *previewMemStore) *assistant.Service {
	t.Helper()
	return assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: &autonomyTestDevices{hub: hub.autonomyTestHub},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    safePreviewLogf(t),
	})
}

func newPreviewBusService(t testing.TB, st *previewMemStore) (*assistant.Service, *previewTestHub, *rpc.Peer) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	hub := newPreviewTestHub()
	devs := &autonomyTestDevices{hub: hub.autonomyTestHub}
	peerReady := make(chan *rpc.Peer, 1)

	wsSrv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(rw, r, nil)
		if err != nil {
			return
		}
		conn := bus.NewConn(r.Context(), ws)
		peer := rpc.New("hub", conn)
		peer.OnEvent = func(method string, params json.RawMessage) {
			hub.recordEvent(method, params)
		}
		peer.OnRequest = func(reqCtx context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case assistantwire.MethodHello:
				select {
				case peerReady <- peer:
				default:
				}
				return assistant.Hello{
					Owner:     "owner",
					Locale:    "en",
					Assistant: assistantwire.Placement{MachineID: "mac", Machines: []string{"mac"}, Launcher: "claude"},
				}, nil
			case assistantwire.MethodApp:
				return json.RawMessage(`{}`), nil
			case assistantwire.MethodDevice:
				var call assistant.DeviceCall
				if err := json.Unmarshal(params, &call); err != nil {
					return nil, err
				}
				return hub.DeviceCall(reqCtx, call)
			default:
				return map[string]any{"ok": true}, nil
			}
		}
		_ = peer.Serve(r.Context(), conn)
	}))

	logf := safePreviewLogf(t)
	bh := assistant.NewBusHub(assistant.BusOptions{
		ID:      "assistant",
		Hub:     wsSrv.URL,
		Token:   "test-token",
		Devices: devs,
		Logf:    logf,
	})
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     bh,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    logf,
	})
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = bh.Serve(ctx, svc)
	}()
	t.Cleanup(func() {
		cancel()
		wsSrv.Close()
		<-serveDone
	})

	var peer *rpc.Peer
	select {
	case peer = <-peerReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for BusHub peer")
	}
	up, upCancel := context.WithTimeout(ctx, 5*time.Second)
	defer upCancel()
	if err := bh.WaitConnected(up); err != nil {
		t.Fatalf("timed out waiting for BusHub handshake: %v", err)
	}
	return svc, hub, peer
}

func seedPreviewOutwardService(t testing.TB, inlinePreviewOn bool) (*assistant.Service, *previewTestHub, *previewMemStore) {
	t.Helper()
	st := newPreviewMemStore()
	putPreviewAssistantSettings(t, st, inlinePreviewOn)
	if err := st.PutSetting(context.Background(), settings.OutboundUserConfirmKey, false); err != nil {
		t.Fatalf("PutSetting(outbound_user_confirm): %v", err)
	}
	hub := newPreviewTestHub()
	svc := newPreviewService(t, hub, st)
	return svc, hub, st
}

func seedPreviewBusService(t testing.TB, inlinePreviewOn bool) (*assistant.Service, *previewTestHub, *previewMemStore, *rpc.Peer) {
	t.Helper()
	st := newPreviewMemStore()
	putPreviewAssistantSettings(t, st, inlinePreviewOn)
	if err := st.PutSetting(context.Background(), settings.OutboundUserConfirmKey, false); err != nil {
		t.Fatalf("PutSetting(outbound_user_confirm): %v", err)
	}
	svc, hub, peer := newPreviewBusService(t, st)
	return svc, hub, st, peer
}

func sendNodeInteraction(ctx context.Context, svc *assistant.Service, ix proto.Interaction) (proto.Resolution, error) {
	params, err := json.Marshal(map[string]any{"interaction": ix})
	if err != nil {
		return proto.Resolution{}, err
	}
	out, _, err := svc.NodeRequest(ctx, ix.MachineID, "interaction.create", params)
	if err != nil {
		return proto.Resolution{}, err
	}
	res, _ := out.(proto.Resolution)
	return res, nil
}

func sendCodexListed(t testing.TB, svc *assistant.Service, machine string, ixs ...proto.Interaction) {
	t.Helper()
	raw, err := json.Marshal(proto.CodexInteractions{Interactions: ixs})
	if err != nil {
		t.Fatalf("Marshal codex.interactions: %v", err)
	}
	svc.NodeEvent(machine, "codex.interactions", raw)
}

func resolveCardBus(t testing.TB, peer *rpc.Peer, id string, r proto.Resolution) int {
	t.Helper()
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("Marshal resolve: %v", err)
	}
	var resp assistantwire.HTTPResponse
	if err := peer.Call(context.Background(), assistantwire.MethodHTTP, assistantwire.HTTPRequest{
		OwnerAnswer: true,
		Method:      http.MethodPost,
		Path:        "/api/v1/interactions/" + id + "/resolve",
		Header:      map[string][]string{assistant.RoleHeader: {"full"}},
		Body:        body,
	}, &resp); err != nil {
		t.Fatalf("bus http resolve %s: %v", id, err)
	}
	return resp.Status
}

func restoreAndSync(t *testing.T, svc *assistant.Service) {
	t.Helper()
	svc.RestoreInteractions(t.Context())
	svc.FleetUp(t.Context())
}

func visibleCards(hub *previewTestHub) []proto.Interaction {
	return hub.liveCardList()
}

func findCard(cards []proto.Interaction, id string) (proto.Interaction, bool) {
	for _, ix := range cards {
		if ix.ID == id {
			return ix, true
		}
	}
	return proto.Interaction{}, false
}

func waitVisibleCard(t testing.TB, hub *previewTestHub, id string) proto.Interaction {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if ix, ok := findCard(visibleCards(hub), id); ok {
			return ix
		}
		if time.Now().After(deadline) {
			t.Fatalf("interaction %s did not appear in hub live cards", id)
		}
		<-tick.C
	}
}

func waitVisibleCardGone(t testing.TB, hub *previewTestHub, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, ok := findCard(visibleCards(hub), id); !ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("interaction %s still pending in hub live cards", id)
		}
		<-tick.C
	}
}

func latestReconnectSnapshot(t testing.TB, h *previewTestHub) assistantwire.FleetInteractions {
	t.Helper()
	events := h.toldOf(assistantwire.EventFleetInteractions)
	if len(events) == 0 {
		t.Fatal("expected at least one EventFleetInteractions reconnect snapshot")
	}
	var snap assistantwire.FleetInteractions
	if err := json.Unmarshal(events[len(events)-1], &snap); err != nil {
		t.Fatalf("unmarshal EventFleetInteractions: %v", err)
	}
	return snap
}

func TestNodeInteractionPreservesOutwardReviewFloorThroughIngressPushAndAutonomy(t *testing.T) {
	t.Run("positive_control_clean_plain_text_preview_allows_autonomously", func(t *testing.T) {
		svc, hub, _ := seedPreviewOutwardService(t, true)
		ix := proto.Interaction{
			ID:             "ix_auto_control",
			MachineID:      "mac",
			SessionID:      "main-sess",
			Kind:           proto.IxPermission,
			ToolName:       "Lark",
			OutwardWrite:   true,
			WriteOperation: true,
			EditableText:   "deploy finished",
			GatedCommand: &proto.GatedCommandSummary{
				Risk:       proto.GatedCommandWrite,
				References: []string{"lark-cli im +messages-send"},
				LineCount:  1,
			},
			MessagePreview: &proto.ApprovalMessagePreview{
				Channel:    "larkcli",
				Operation:  "send",
				TargetID:   "oc_team",
				Body:       "deploy finished",
				BodySHA256: proto.DraftSHA256("deploy finished"),
			},
			CreatedAt: time.Now().UTC(),
			ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		r, err := sendNodeInteraction(ctx, svc, ix)
		if err != nil || r.Allow == nil || !*r.Allow || r.AnsweredBy != proto.AnsweredByAssistant {
			t.Fatalf("positive control must auto-approve under trusted autonomous settings: res=%+v err=%v", r, err)
		}
		if got := visibleCards(hub); len(got) != 0 {
			t.Fatalf("positive control must not park pending cards: %+v", got)
		}
	})

	cases := []struct {
		name             string
		inlinePreviewOff bool
		outwardWrite     bool
		nodeRequires     bool
		preview          *proto.ApprovalMessagePreview
	}{
		{
			name:         "node_review_floor_survives_strip_for_multi_call",
			outwardWrite: true,
			nodeRequires: true,
			preview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send",
				Body: "1. [oc_a] first\n2. [oc_b] second", BodySHA256: proto.DraftSHA256("1. [oc_a] first\n2. [oc_b] second"),
			},
		},
		{
			name:         "attachment_preview_enforces_review_even_without_node_flag",
			outwardWrite: true,
			nodeRequires: false,
			preview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send", TargetID: "oc_team",
				Attachments: []string{"report.pdf"},
				Body:        "Send file: report.pdf", BodySHA256: proto.DraftSHA256("Send file: report.pdf"),
			},
		},
		{
			name:             "manager_inline_preview_off_enforces_review_even_without_node_flag",
			inlinePreviewOff: true,
			outwardWrite:     true,
			nodeRequires:     false,
			preview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send", TargetID: "oc_team",
				Body: "deploy finished", BodySHA256: proto.DraftSHA256("deploy finished"),
			},
		},
		{
			name:         "incomplete_fallback_preview_enforces_review",
			outwardWrite: true,
			nodeRequires: true,
			preview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send", TargetID: "oc_team",
				Truncated: true, TruncationReason: proto.MessagePreviewTruncationPreview,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, hub, _, peer := seedPreviewBusService(t, !tc.inlinePreviewOff)
			ix := proto.Interaction{
				ID:             "ix_review_" + tc.name,
				MachineID:      "mac",
				SessionID:      "main-sess",
				Kind:           proto.IxPermission,
				ToolName:       "Lark",
				OutwardWrite:   tc.outwardWrite,
				WriteOperation: true,
				RequiresReview: tc.nodeRequires,
				GatedCommand: &proto.GatedCommandSummary{
					Risk:       proto.GatedCommandWrite,
					References: []string{"lark-cli im +messages-send"},
					LineCount:  1,
				},
				MessagePreview: tc.preview,
				CreatedAt:      time.Now().UTC(),
				ExpiresAt:      time.Now().UTC().Add(5 * time.Minute),
			}
			done := make(chan proto.Resolution, 1)
			go func() {
				r, _ := sendNodeInteraction(context.Background(), svc, ix)
				done <- r
			}()
			got := waitVisibleCard(t, hub, ix.ID)
			if !got.RequiresReview {
				t.Fatalf("registered card lost RequiresReview: %+v", got)
			}
			if proto.AutonomousApprovalEligible(got) {
				t.Fatalf("registered card must not be autonomous-eligible: %+v", got)
			}
			payload := pushburst.InteractionPayloadIn(i18n.En, got, "box")
			aps, _ := payload["aps"].(map[string]any)
			if aps["category"] != "INTERACTION_INPUT" || payload["requires_review"] != true {
				t.Fatalf("push payload must suppress quick Allow: %+v", payload)
			}
			no := false
			if code := resolveCardBus(t, peer, got.ID, proto.Resolution{Allow: &no}); code != http.StatusOK {
				t.Fatalf("resolve status = %d", code)
			}
			<-done
			waitVisibleCardGone(t, hub, ix.ID)
		})
	}

	t.Run("bot_attachment_card_blocked_under_trusted_caller", func(t *testing.T) {
		svc, _, st := seedPreviewOutwardService(t, true)
		ix := proto.Interaction{
			ID:             "ix_review_bot_att",
			MachineID:      "mac",
			SessionID:      "main-sess",
			Kind:           proto.IxPermission,
			ToolName:       "Lark",
			OutwardWrite:   false,
			WriteOperation: true,
			RequiresReview: true,
			GatedCommand: &proto.GatedCommandSummary{
				Risk:       proto.GatedCommandWrite,
				References: []string{"lark-cli im +messages-send"},
				LineCount:  1,
			},
			MessagePreview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send", TargetID: "oc_team",
				Attachments: []string{"bot-report.pdf"},
				Body:        "Send file: bot-report.pdf", BodySHA256: proto.DraftSHA256("Send file: bot-report.pdf"),
			},
			CreatedAt: time.Now().UTC(),
			ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		r, err := sendNodeInteraction(ctx, svc, ix)
		if err != nil {
			t.Fatalf("nodeInteraction: %v", err)
		}
		if r.Allow != nil && *r.Allow || r.AnsweredBy == proto.AnsweredByAssistant {
			t.Fatalf("bot attachment card must never auto-approve under trusted caller: %+v", r)
		}
		rec, err := st.InteractionRecord(t.Context(), ix.ID)
		if err != nil || rec == nil {
			t.Fatalf("expected persisted interaction record for bot attachment card: rec=%+v err=%v", rec, err)
		}
		if !rec.Interaction.RequiresReview || proto.AutonomousApprovalEligible(rec.Interaction) {
			t.Fatalf("persisted bot attachment card lost review floor: %+v", rec.Interaction)
		}
		payload := pushburst.InteractionPayloadIn(i18n.En, rec.Interaction, "box")
		aps, _ := payload["aps"].(map[string]any)
		if aps["category"] != "INTERACTION_INPUT" || payload["requires_review"] != true {
			t.Fatalf("push payload must suppress quick Allow: %+v", payload)
		}
	})
}

func TestSyncCodexInteractionsPreservesOutwardReviewFloor(t *testing.T) {
	cases := []struct {
		name             string
		inlinePreviewOff bool
		outwardWrite     bool
		nodeRequires     bool
		preview          *proto.ApprovalMessagePreview
	}{
		{
			name:         "listed_node_review_floor_survives_strip",
			outwardWrite: false,
			nodeRequires: true,
			preview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send", TargetID: "oc_team",
				Body: "1. [oc_a] first\n2. [oc_b] second", BodySHA256: proto.DraftSHA256("1. [oc_a] first\n2. [oc_b] second"),
			},
		},
		{
			name:         "listed_attachment_enforces_review_without_node_flag",
			outwardWrite: true,
			nodeRequires: false,
			preview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send", TargetID: "oc_team",
				Attachments: []string{"release.pdf"},
				Body:        "Send file: release.pdf", BodySHA256: proto.DraftSHA256("Send file: release.pdf"),
			},
		},
		{
			name:             "listed_manager_inline_preview_off_enforces_review",
			inlinePreviewOff: true,
			outwardWrite:     true,
			nodeRequires:     false,
			preview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send", TargetID: "oc_team",
				Body: "deploy finished", BodySHA256: proto.DraftSHA256("deploy finished"),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, hub, _ := seedPreviewOutwardService(t, !tc.inlinePreviewOff)
			ix := proto.Interaction{
				ID:             "ix_codex_" + tc.name,
				MachineID:      "mac",
				SessionID:      "codex-sess",
				Kind:           proto.IxPermission,
				ToolName:       "Lark",
				OutwardWrite:   tc.outwardWrite,
				RequiresReview: tc.nodeRequires,
				GatedCommand: &proto.GatedCommandSummary{
					Risk:       proto.GatedCommandWrite,
					References: []string{"lark-cli im +messages-send"},
					LineCount:  1,
				},
				MessagePreview: tc.preview,
				CreatedAt:      time.Now().UTC(),
				ExpiresAt:      time.Now().UTC().Add(5 * time.Minute),
			}
			sendCodexListed(t, svc, "mac", ix)
			got := waitVisibleCard(t, hub, ix.ID)
			if !got.RequiresReview {
				t.Fatalf("listed card lost RequiresReview: %+v", got)
			}
			payload := pushburst.InteractionPayloadIn(i18n.En, got, "box")
			aps, _ := payload["aps"].(map[string]any)
			if aps["category"] != "INTERACTION_INPUT" || payload["requires_review"] != true {
				t.Fatalf("listed push payload must suppress quick Allow: %+v", payload)
			}
		})
	}
}

func TestRememberedAlwaysKeysDoNotAutoApproveReviewRequiredCard(t *testing.T) {
	svc, hub, st, peer := seedPreviewBusService(t, true)
	if err := st.AllowAlways(t.Context(), "s1", "Lark", []string{"lark:CLI /docs/+fetch"}); err != nil {
		t.Fatalf("AllowAlways: %v", err)
	}

	// Positive control: a non-review card carrying the remembered route is auto-approved.
	ordinary := proto.Interaction{
		ID:         "ix_remember_ok",
		MachineID:  "mac",
		SessionID:  "s1",
		Kind:       proto.IxPermission,
		ToolName:   "Lark",
		AlwaysKeys: []string{"lark:CLI /docs/+fetch"},
		CreatedAt:  time.Now().UTC(),
		ExpiresAt:  time.Now().UTC().Add(5 * time.Minute),
	}
	res, err := sendNodeInteraction(context.Background(), svc, ordinary)
	if err != nil || res.Allow == nil || !*res.Allow || !res.Remembered {
		t.Fatalf("ordinary remembered card must auto-approve: res=%+v err=%v", res, err)
	}

	// Counterexample: a review-required mixed card carrying the same remembered key must wait for review.
	reviewCard := proto.Interaction{
		ID:             "ix_remember_review_blocked",
		MachineID:      "mac",
		SessionID:      "s1",
		Kind:           proto.IxPermission,
		ToolName:       "Lark",
		OutwardWrite:   true,
		RequiresReview: true,
		AlwaysKeys:     []string{"lark:CLI /docs/+fetch"},
		GatedCommand: &proto.GatedCommandSummary{
			Risk:       proto.GatedCommandWrite,
			References: []string{"lark-cli docs +fetch", "lark-cli im +messages-send"},
			LineCount:  1,
		},
		MessagePreview: &proto.ApprovalMessagePreview{
			Channel:     "larkcli",
			Operation:   "send",
			Attachments: []string{"report.pdf"},
			Body:        "Send file: report.pdf",
			BodySHA256:  proto.DraftSHA256("Send file: report.pdf"),
		},
		CreatedAt: time.Now().UTC(),
		ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
	}
	done := make(chan proto.Resolution, 1)
	go func() {
		r, _ := sendNodeInteraction(context.Background(), svc, reviewCard)
		done <- r
	}()
	got := waitVisibleCard(t, hub, reviewCard.ID)
	if !got.RequiresReview {
		t.Fatalf("mixed review card lost RequiresReview: %+v", got)
	}
	no := false
	if code := resolveCardBus(t, peer, got.ID, proto.Resolution{Allow: &no}); code != http.StatusOK {
		t.Fatalf("resolve status = %d", code)
	}
	<-done
	waitVisibleCardGone(t, hub, reviewCard.ID)
}

func TestSameOccurrenceRelistAndRejoinMonotonicallyMergeRequiresReview(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Millisecond)
	baseCard := func(id, sess string) proto.Interaction {
		return proto.Interaction{
			ID:           id,
			MachineID:    "mac",
			SessionID:    sess,
			Kind:         proto.IxPermission,
			ToolName:     "Lark",
			OutwardWrite: true,
			Resumable:    true,
			GatedCommand: &proto.GatedCommandSummary{
				Risk:       proto.GatedCommandWrite,
				References: []string{"lark-cli im +messages-send"},
				LineCount:  1,
			},
			MessagePreview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send", TargetID: "oc_team",
				Body: "deploy finished", BodySHA256: proto.DraftSHA256("deploy finished"),
			},
			CreatedAt: created,
			ExpiresAt: created.Add(10 * time.Minute),
		}
	}

	t.Run("sync_listed_tightens_on_toggle_off_and_stays_tight_on_reverse_replay", func(t *testing.T) {
		svc, hub, st := seedPreviewOutwardService(t, true)
		ix := baseCard("ix_relist_toggle", "codex-sess")
		sendCodexListed(t, svc, "mac", ix)
		first := waitVisibleCard(t, hub, ix.ID)
		if first.RequiresReview {
			t.Fatalf("initial card with inline preview on should not require review: %+v", first)
		}

		// Manager turns approval_inline_preview off; same occurrence is relisted.
		setInlinePreview(t, svc, false)
		beforeEvents := len(hub.toldOf(assistantwire.EventFleetInteraction))
		sendCodexListed(t, svc, "mac", ix)

		tightened := waitVisibleCard(t, hub, ix.ID)
		if !tightened.RequiresReview {
			t.Fatalf("same-occurrence relist failed to tighten RequiresReview: %+v", tightened)
		}
		rec, err := st.InteractionRecord(t.Context(), ix.ID)
		if err != nil || rec == nil || !rec.Interaction.RequiresReview {
			t.Fatalf("persisted record did not record tightened RequiresReview: rec=%+v err=%v", rec, err)
		}
		events := hub.toldOf(assistantwire.EventFleetInteraction)
		if len(events) <= beforeEvents {
			t.Fatalf("expected updated fleet.interaction broadcast after review tightening")
		}
		var shown assistantwire.FleetInteraction
		if err := json.Unmarshal(events[len(events)-1], &shown); err != nil || !shown.Interaction.RequiresReview {
			t.Fatalf("broadcast card did not carry RequiresReview=true: shown=%+v err=%v", shown.Interaction, err)
		}
		payload := pushburst.InteractionPayloadIn(i18n.En, tightened, "box")
		aps, _ := payload["aps"].(map[string]any)
		if aps["category"] != "INTERACTION_INPUT" || payload["requires_review"] != true {
			t.Fatalf("tightened push payload must suppress quick Allow: %+v", payload)
		}

		// Reverse replay: turning approval_inline_preview back on must never relax RequiresReview.
		setInlinePreview(t, svc, true)
		sendCodexListed(t, svc, "mac", ix)
		afterReverse := waitVisibleCard(t, hub, ix.ID)
		if !afterReverse.RequiresReview {
			t.Fatalf("reverse replay weakened RequiresReview: %+v", afterReverse)
		}
	})

	t.Run("join_tightens_on_toggle_off_and_stays_tight_on_reverse_replay", func(t *testing.T) {
		svc, hub, st, peer := seedPreviewBusService(t, true)
		ix := baseCard("ix_join_toggle", "codex-sess")
		done1 := make(chan proto.Resolution, 1)
		go func() {
			r, _ := sendNodeInteraction(context.Background(), svc, ix)
			done1 <- r
		}()
		first := waitVisibleCard(t, hub, ix.ID)
		if first.RequiresReview {
			t.Fatalf("initial joined card with inline preview on should not require review: %+v", first)
		}

		// Manager turns approval_inline_preview off; same occurrence reconnects via Join.
		setInlinePreview(t, svc, false)
		beforeEvents := len(hub.toldOf(assistantwire.EventFleetInteraction))
		done2 := make(chan proto.Resolution, 1)
		go func() {
			r, _ := sendNodeInteraction(context.Background(), svc, ix)
			done2 <- r
		}()

		deadline := time.Now().Add(5 * time.Second)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			rec, _ := st.InteractionRecord(t.Context(), ix.ID)
			events := hub.toldOf(assistantwire.EventFleetInteraction)
			if rec != nil && rec.Interaction.RequiresReview && len(events) > beforeEvents {
				var shown assistantwire.FleetInteraction
				if json.Unmarshal(events[len(events)-1], &shown) == nil && shown.Interaction.ID == ix.ID && shown.Interaction.RequiresReview {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("same-occurrence Join failed to tighten and broadcast: rec=%+v events=%d", rec, len(events))
			}
			<-tick.C
		}

		// Reverse replay via Join with approval_inline_preview back on must keep RequiresReview=true.
		setInlinePreview(t, svc, true)
		done3 := make(chan proto.Resolution, 1)
		go func() {
			r, _ := sendNodeInteraction(context.Background(), svc, ix)
			done3 <- r
		}()
		afterReverse := waitVisibleCard(t, hub, ix.ID)
		if !afterReverse.RequiresReview {
			t.Fatalf("reverse Join replay weakened RequiresReview: %+v", afterReverse)
		}

		no := false
		if code := resolveCardBus(t, peer, ix.ID, proto.Resolution{Allow: &no}); code != http.StatusOK {
			t.Fatalf("resolve status = %d", code)
		}
		<-done1
		<-done2
		<-done3
	})
}

func TestSameOccurrenceReviewFloorMonotonicProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		useJoin := rapid.Bool().Draw(rt, "use_join")
		steps := rapid.SliceOfN(rapid.Bool(), 2, 6).Draw(rt, "inline_preview_on_steps")

		var (
			svc  *assistant.Service
			hub  *previewTestHub
			st   *previewMemStore
			peer *rpc.Peer
		)
		if useJoin {
			svc, hub, st, peer = seedPreviewBusService(t, steps[0])
		} else {
			svc, hub, st = seedPreviewOutwardService(t, steps[0])
		}
		created := time.Now().UTC().Truncate(time.Millisecond)
		ix := proto.Interaction{
			ID:           "ix_prop_mono",
			MachineID:    "mac",
			SessionID:    "codex-sess",
			Kind:         proto.IxPermission,
			ToolName:     "Lark",
			OutwardWrite: true,
			Resumable:    true,
			GatedCommand: &proto.GatedCommandSummary{
				Risk:       proto.GatedCommandWrite,
				References: []string{"lark-cli im +messages-send"},
				LineCount:  1,
			},
			MessagePreview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send", TargetID: "oc_team",
				Body: "status ok", BodySHA256: proto.DraftSHA256("status ok"),
			},
			CreatedAt: created,
			ExpiresAt: created.Add(10 * time.Minute),
		}

		var waiters []chan proto.Resolution
		seenTight := false
		for _, inlineOn := range steps {
			setInlinePreview(t, svc, inlineOn)
			if !inlineOn {
				seenTight = true
			}
			if useJoin {
				done := make(chan proto.Resolution, 1)
				waiters = append(waiters, done)
				go func() {
					r, _ := sendNodeInteraction(context.Background(), svc, ix)
					done <- r
				}()
			} else {
				sendCodexListed(t, svc, "mac", ix)
			}
			deadline := time.Now().Add(5 * time.Second)
			tick := time.NewTicker(5 * time.Millisecond)
			for {
				got, ok := findCard(visibleCards(hub), ix.ID)
				rec, _ := st.InteractionRecord(t.Context(), ix.ID)
				if ok && got.RequiresReview == seenTight && rec != nil && rec.Interaction.RequiresReview == seenTight {
					break
				}
				if time.Now().After(deadline) {
					tick.Stop()
					rt.Fatalf("useJoin=%v steps=%v: live=%v rec=%+v want=%v", useJoin, steps, got.RequiresReview, rec, seenTight)
				}
				<-tick.C
			}
			tick.Stop()
		}
		if len(waiters) > 0 {
			no := false
			_ = resolveCardBus(t, peer, ix.ID, proto.Resolution{Allow: &no})
			for _, done := range waiters {
				<-done
			}
		}
	})
}

func TestNodeInteractionReplayOffThenOnPreservesReviewFloor(t *testing.T) {
	t.Run("autonomous_trusted_plain_text_off_then_on_replay_through_nodeInteraction", func(t *testing.T) {
		svc, hub, _, peer := seedPreviewBusService(t, false)
		created := time.Now().UTC().Truncate(time.Millisecond)
		ix := proto.Interaction{
			ID:             "ix_replay_auto_off_on",
			MachineID:      "mac",
			SessionID:      "main-sess",
			Kind:           proto.IxPermission,
			ToolName:       "Lark",
			OutwardWrite:   true,
			WriteOperation: true,
			Resumable:      true,
			EditableText:   "deploy finished",
			GatedCommand: &proto.GatedCommandSummary{
				Risk:       proto.GatedCommandWrite,
				References: []string{"lark-cli im +messages-send"},
				LineCount:  1,
			},
			MessagePreview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send", TargetID: "oc_team",
				Body: "deploy finished", BodySHA256: proto.DraftSHA256("deploy finished"),
			},
			CreatedAt: created,
			ExpiresAt: created.Add(10 * time.Minute),
		}

		done1 := make(chan proto.Resolution, 1)
		go func() {
			r, _ := sendNodeInteraction(context.Background(), svc, ix)
			done1 <- r
		}()
		first := waitVisibleCard(t, hub, ix.ID)
		if !first.RequiresReview {
			t.Fatalf("first ingress with inline preview off must set RequiresReview=true: %+v", first)
		}

		// Manager turns approval_inline_preview back ON; same occurrence replays via real nodeInteraction.
		setInlinePreview(t, svc, true)
		done2 := make(chan proto.Resolution, 1)
		go func() {
			r, _ := sendNodeInteraction(context.Background(), svc, ix)
			done2 <- r
		}()

		select {
		case r := <-done2:
			t.Fatalf("off->on replay auto-approved instead of waiting on RequiresReview=true: %+v", r)
		case <-time.After(150 * time.Millisecond):
		}
		if still := waitVisibleCard(t, hub, ix.ID); !still.RequiresReview {
			t.Fatalf("off->on replay lost RequiresReview=true: %+v", still)
		}

		no := false
		if code := resolveCardBus(t, peer, ix.ID, proto.Resolution{Allow: &no}); code != http.StatusOK {
			t.Fatalf("resolve status = %d", code)
		}
		<-done1
		<-done2
	})

	t.Run("remembered_always_keys_off_then_on_replay_through_nodeInteraction", func(t *testing.T) {
		svc, hub, st, peer := seedPreviewBusService(t, false)
		if err := st.AllowAlways(t.Context(), "s1", "Lark", []string{"lark:CLI /docs/+fetch"}); err != nil {
			t.Fatalf("AllowAlways: %v", err)
		}
		created := time.Now().UTC().Truncate(time.Millisecond)
		ix := proto.Interaction{
			ID:             "ix_replay_always_off_on",
			MachineID:      "mac",
			SessionID:      "s1",
			Kind:           proto.IxPermission,
			ToolName:       "Lark",
			OutwardWrite:   true,
			WriteOperation: true,
			Resumable:      true,
			AlwaysKeys:     []string{"lark:CLI /docs/+fetch"},
			GatedCommand: &proto.GatedCommandSummary{
				Risk:       proto.GatedCommandWrite,
				References: []string{"lark-cli im +messages-send"},
				LineCount:  1,
			},
			MessagePreview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send", TargetID: "oc_team",
				Body: "deploy finished", BodySHA256: proto.DraftSHA256("deploy finished"),
			},
			CreatedAt: created,
			ExpiresAt: created.Add(10 * time.Minute),
		}

		done1 := make(chan proto.Resolution, 1)
		go func() {
			r, _ := sendNodeInteraction(context.Background(), svc, ix)
			done1 <- r
		}()
		first := waitVisibleCard(t, hub, ix.ID)
		if !first.RequiresReview {
			t.Fatalf("first ingress with inline preview off must require review: %+v", first)
		}

		setInlinePreview(t, svc, true)
		done2 := make(chan proto.Resolution, 1)
		go func() {
			r, _ := sendNodeInteraction(context.Background(), svc, ix)
			done2 <- r
		}()

		select {
		case r := <-done2:
			t.Fatalf("remembered AlwaysKeys auto-approved off->on replay: %+v", r)
		case <-time.After(150 * time.Millisecond):
		}

		no := false
		if code := resolveCardBus(t, peer, ix.ID, proto.Resolution{Allow: &no}); code != http.StatusOK {
			t.Fatalf("resolve status = %d", code)
		}
		<-done1
		<-done2
	})
}

func TestRestoredPermissionCardRelistAfterToggleOffTightensReviewFloor(t *testing.T) {
	_, hub, st := seedPreviewOutwardService(t, true)
	created := time.Now().UTC().Truncate(time.Millisecond)
	ix := proto.Interaction{
		ID:           "ix_restored_relist_tighten",
		MachineID:    "mac",
		SessionID:    "codex-sess",
		Kind:         proto.IxPermission,
		ToolName:     "Lark",
		OutwardWrite: true,
		Resumable:    true,
		GatedCommand: &proto.GatedCommandSummary{
			Risk:       proto.GatedCommandWrite,
			References: []string{"lark-cli im +messages-send"},
			LineCount:  1,
		},
		MessagePreview: &proto.ApprovalMessagePreview{
			Channel: "larkcli", Operation: "send", TargetID: "oc_team",
			Body: "deploy finished", BodySHA256: proto.DraftSHA256("deploy finished"),
		},
		CreatedAt: created,
		ExpiresAt: created.Add(10 * time.Minute),
	}
	if err := st.InsertInteraction(t.Context(), ix); err != nil {
		t.Fatalf("InsertInteraction: %v", err)
	}

	s2 := newPreviewService(t, hub, st)
	restoreAndSync(t, s2)
	restored := waitVisibleCard(t, hub, ix.ID)
	if restored.RequiresReview {
		t.Fatalf("restored card should start with RequiresReview=false: %+v", restored)
	}

	setInlinePreview(t, s2, false)
	beforeEvents := len(hub.toldOf(assistantwire.EventFleetInteraction))
	sendCodexListed(t, s2, "mac", ix)

	live := waitVisibleCard(t, hub, ix.ID)
	if !live.RequiresReview {
		t.Fatalf("relist of restored non-codex card failed to tighten live RequiresReview: %+v", live)
	}
	rec, err := st.InteractionRecord(t.Context(), ix.ID)
	if err != nil || rec == nil || !rec.Interaction.RequiresReview {
		t.Fatalf("relist of restored non-codex card failed to persist RequiresReview: rec=%+v err=%v", rec, err)
	}
	events := hub.toldOf(assistantwire.EventFleetInteraction)
	if len(events) <= beforeEvents {
		t.Fatalf("relist of restored non-codex card did not broadcast updated card")
	}
	var shown assistantwire.FleetInteraction
	if err := json.Unmarshal(events[len(events)-1], &shown); err != nil || !shown.Interaction.RequiresReview {
		t.Fatalf("broadcast restored card did not carry RequiresReview=true: %+v err=%v", shown.Interaction, err)
	}
}

func TestHandoffReconnectTighteningPersistsAcrossSecondRestartAndFailsClosedOnWriteError(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Millisecond)
	makeCard := func(id string) proto.Interaction {
		return proto.Interaction{
			ID:             id,
			MachineID:      "mac",
			SessionID:      "main-sess",
			Kind:           proto.IxPermission,
			ToolName:       "Lark",
			OutwardWrite:   true,
			WriteOperation: true,
			Resumable:      true,
			EditableText:   "deploy finished",
			GatedCommand: &proto.GatedCommandSummary{
				Risk:       proto.GatedCommandWrite,
				References: []string{"lark-cli im +messages-send"},
				LineCount:  1,
			},
			MessagePreview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send", TargetID: "oc_team",
				Body: "deploy finished", BodySHA256: proto.DraftSHA256("deploy finished"),
			},
			CreatedAt: created,
			ExpiresAt: created.Add(10 * time.Minute),
		}
	}

	t.Run("db_false_no_live_card_reconnect_tightens_persists_through_second_restart", func(t *testing.T) {
		_, hub, st := seedPreviewOutwardService(t, false)
		ix := makeCard("ix_handoff_persist_restart")
		if err := st.InsertInteraction(t.Context(), ix); err != nil {
			t.Fatalf("InsertInteraction: %v", err)
		}

		// Manager 2 has NO live card (RestoreInteractions not called yet), inline preview OFF.
		s2 := newPreviewService(t, hub, st)
		ctx2, cancel2 := context.WithCancel(context.Background())
		done2 := make(chan proto.Resolution, 1)
		go func() {
			r, _ := sendNodeInteraction(ctx2, s2, ix)
			done2 <- r
		}()
		live2 := waitVisibleCard(t, hub, ix.ID)
		if !live2.RequiresReview {
			t.Fatalf("Manager 2 handoff reconnect must tighten live card: %+v", live2)
		}
		rec2, err := st.InteractionRecord(t.Context(), ix.ID)
		if err != nil || rec2 == nil || !rec2.Interaction.RequiresReview {
			t.Fatalf("Manager 2 handoff reconnect failed to persist RequiresReview=true: rec=%+v err=%v", rec2, err)
		}
		cancel2()
		<-done2

		// Manager 3 restarts with inline preview ON: DB must still hold RequiresReview=true and block auto-approval.
		putPreviewAssistantSettings(t, st, true)
		s3, hub3, peer3 := newPreviewBusService(t, st)
		restored3 := waitVisibleCard(t, hub3, ix.ID)
		if !restored3.RequiresReview {
			t.Fatalf("Manager 3 restart lost persisted RequiresReview=true: %+v", restored3)
		}
		done3 := make(chan proto.Resolution, 1)
		go func() {
			r, _ := sendNodeInteraction(context.Background(), s3, ix)
			done3 <- r
		}()
		select {
		case r := <-done3:
			t.Fatalf("Manager 3 auto-approved persisted RequiresReview=true card: %+v", r)
		case <-time.After(150 * time.Millisecond):
		}

		no := false
		if code := resolveCardBus(t, peer3, ix.ID, proto.Resolution{Allow: &no}); code != http.StatusOK {
			t.Fatalf("resolve status = %d", code)
		}
		<-done3
	})

	t.Run("handoff_persist_write_error_fails_closed", func(t *testing.T) {
		_, hub, st := seedPreviewOutwardService(t, false)
		st.reviewFloorErr = errors.New("db write failed")
		ix := makeCard("ix_handoff_write_err")
		if err := st.InsertInteraction(t.Context(), ix); err != nil {
			t.Fatalf("InsertInteraction: %v", err)
		}

		s2 := newPreviewService(t, hub, st)
		if _, err := sendNodeInteraction(context.Background(), s2, ix); err == nil {
			t.Fatal("expected handoff reconnect to fail closed when SetInteractionRequiresReview fails")
		}
		if _, ok := findCard(visibleCards(hub), ix.ID); ok {
			t.Fatalf("failed handoff persistence must not register card %s", ix.ID)
		}
	})
}

func TestRestoredRelistWriteFailureRetriesAndSurvivesRestart(t *testing.T) {
	_, hub, st := seedPreviewOutwardService(t, true)
	created := time.Now().UTC().Truncate(time.Millisecond)
	ix := proto.Interaction{
		ID:           "ix_relist_retry_persist",
		MachineID:    "mac",
		SessionID:    "codex-sess",
		Kind:         proto.IxPermission,
		ToolName:     "Lark",
		OutwardWrite: true,
		Resumable:    true,
		GatedCommand: &proto.GatedCommandSummary{
			Risk:       proto.GatedCommandWrite,
			References: []string{"lark-cli im +messages-send"},
			LineCount:  1,
		},
		MessagePreview: &proto.ApprovalMessagePreview{
			Channel: "larkcli", Operation: "send", TargetID: "oc_team",
			Body: "deploy finished", BodySHA256: proto.DraftSHA256("deploy finished"),
		},
		CreatedAt: created,
		ExpiresAt: created.Add(10 * time.Minute),
	}
	if err := st.InsertInteraction(t.Context(), ix); err != nil {
		t.Fatalf("InsertInteraction: %v", err)
	}

	s2 := newPreviewService(t, hub, st)
	restoreAndSync(t, s2)
	_ = waitVisibleCard(t, hub, ix.ID)

	setInlinePreview(t, s2, false)
	st.reviewFloorErr = errors.New("transient db failure")
	beforeEvents := len(hub.toldOf(assistantwire.EventFleetInteraction))
	sendCodexListed(t, s2, "mac", ix)

	if gotEvents := len(hub.toldOf(assistantwire.EventFleetInteraction)); gotEvents != beforeEvents {
		t.Fatalf("failed write must not broadcast before persistence succeeds: before=%d after=%d", beforeEvents, gotEvents)
	}
	if rec, _ := st.InteractionRecord(t.Context(), ix.ID); rec == nil || rec.Interaction.RequiresReview {
		t.Fatalf("DB should still hold false after failed write: %+v", rec)
	}

	st.reviewFloorErr = nil
	setInlinePreview(t, s2, true)
	sendCodexListed(t, s2, "mac", ix)

	if rec, err := st.InteractionRecord(t.Context(), ix.ID); err != nil || rec == nil || !rec.Interaction.RequiresReview {
		t.Fatalf("second relist retry failed to persist RequiresReview=true: rec=%+v err=%v", rec, err)
	}
	events := hub.toldOf(assistantwire.EventFleetInteraction)
	if len(events) <= beforeEvents {
		t.Fatal("second relist retry must broadcast once persistence succeeds")
	}
	var shown assistantwire.FleetInteraction
	if err := json.Unmarshal(events[len(events)-1], &shown); err != nil || !shown.Interaction.RequiresReview {
		t.Fatalf("broadcast after retry must carry RequiresReview=true: %+v err=%v", shown.Interaction, err)
	}

	hub3 := newPreviewTestHub()
	s3 := newPreviewService(t, hub3, st)
	restoreAndSync(t, s3)
	if restored3 := waitVisibleCard(t, hub3, ix.ID); !restored3.RequiresReview {
		t.Fatalf("second restart lost persisted RequiresReview: %+v", restored3)
	}
}

func TestJoinWriteFailureRetriesBroadcastsAndSurvivesSecondRestart(t *testing.T) {
	_, hub, st := seedPreviewOutwardService(t, true)
	created := time.Now().UTC().Truncate(time.Millisecond)
	ix := proto.Interaction{
		ID:             "ix_join_retry_persist",
		MachineID:      "mac",
		SessionID:      "main-sess",
		Kind:           proto.IxPermission,
		ToolName:       "Lark",
		OutwardWrite:   true,
		WriteOperation: true,
		Resumable:      true,
		EditableText:   "deploy finished",
		GatedCommand: &proto.GatedCommandSummary{
			Risk:       proto.GatedCommandWrite,
			References: []string{"lark-cli im +messages-send"},
			LineCount:  1,
		},
		MessagePreview: &proto.ApprovalMessagePreview{
			Channel: "larkcli", Operation: "send", TargetID: "oc_team",
			Body: "deploy finished", BodySHA256: proto.DraftSHA256("deploy finished"),
		},
		CreatedAt: created,
		ExpiresAt: created.Add(10 * time.Minute),
	}
	if err := st.InsertInteraction(t.Context(), ix); err != nil {
		t.Fatalf("InsertInteraction: %v", err)
	}

	s2 := newPreviewService(t, hub, st)
	restoreAndSync(t, s2)
	_ = waitVisibleCard(t, hub, ix.ID)

	setInlinePreview(t, s2, false)
	st.reviewFloorErr = errors.New("transient join write error")
	beforeEvents := len(hub.toldOf(assistantwire.EventFleetInteraction))
	if _, err := sendNodeInteraction(context.Background(), s2, ix); err == nil {
		t.Fatal("first Join must fail closed on write error")
	}
	if gotEvents := len(hub.toldOf(assistantwire.EventFleetInteraction)); gotEvents != beforeEvents {
		t.Fatalf("failed Join write must not broadcast: before=%d after=%d", beforeEvents, gotEvents)
	}

	st.reviewFloorErr = nil
	setInlinePreview(t, s2, true)
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan error, 1)
	go func() {
		_, err := sendNodeInteraction(ctx2, s2, ix)
		done2 <- err
	}()

	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		rec, err := st.InteractionRecord(t.Context(), ix.ID)
		events := hub.toldOf(assistantwire.EventFleetInteraction)
		if err == nil && rec != nil && rec.Interaction.RequiresReview && len(events) > beforeEvents {
			var shown assistantwire.FleetInteraction
			if json.Unmarshal(events[len(events)-1], &shown) == nil && shown.Interaction.ID == ix.ID && shown.Interaction.RequiresReview {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("Join retry did not persist and broadcast RequiresReview=true for %s: rec=%+v events=%d", ix.ID, rec, len(events))
		}
		<-tick.C
	}
	cancel2()
	<-done2

	// Manager 3 restarts with inline preview ON: DB still holds RequiresReview=true and blocks autonomous approval.
	s3, hub3, peer3 := newPreviewBusService(t, st)
	done3 := make(chan proto.Resolution, 1)
	go func() {
		r, _ := sendNodeInteraction(context.Background(), s3, ix)
		done3 <- r
	}()
	live3 := waitVisibleCard(t, hub3, ix.ID)
	if !live3.RequiresReview {
		t.Fatalf("Manager 3 lost persisted RequiresReview after Join retry: %+v", live3)
	}
	no := false
	if code := resolveCardBus(t, peer3, ix.ID, proto.Resolution{Allow: &no}); code != http.StatusOK {
		t.Fatalf("resolve status = %d", code)
	}
	r3 := <-done3
	if r3.Allow != nil && *r3.Allow || r3.AnsweredBy == proto.AnsweredByAssistant {
		t.Fatalf("Manager 3 must not auto-approve after Join retry persistence: %+v", r3)
	}
}

func TestLiveFalseVsPersistedTrueConflictAndReadErrorFailClosed(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Millisecond)
	makeCard := func(id string) proto.Interaction {
		return proto.Interaction{
			ID:             id,
			MachineID:      "mac",
			SessionID:      "main-sess",
			Kind:           proto.IxPermission,
			ToolName:       "Lark",
			OutwardWrite:   true,
			WriteOperation: true,
			Resumable:      true,
			EditableText:   "deploy finished",
			GatedCommand: &proto.GatedCommandSummary{
				Risk:       proto.GatedCommandWrite,
				References: []string{"lark-cli im +messages-send"},
				LineCount:  1,
			},
			MessagePreview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send", TargetID: "oc_team",
				Body: "deploy finished", BodySHA256: proto.DraftSHA256("deploy finished"),
			},
			CreatedAt: created,
			ExpiresAt: created.Add(10 * time.Minute),
		}
	}

	t.Run("live_false_persisted_true_conflict_does_not_short_circuit", func(t *testing.T) {
		_, _, st := seedPreviewOutwardService(t, true)
		ix := makeCard("ix_live_false_db_true")
		if err := st.InsertInteraction(t.Context(), ix); err != nil {
			t.Fatal(err)
		}
		s2, hub2, peer2 := newPreviewBusService(t, st)
		if live := waitVisibleCard(t, hub2, ix.ID); live.RequiresReview {
			t.Fatalf("expected live card to start false: %+v", live)
		}
		if err := st.SetInteractionRequiresReview(t.Context(), ix); err != nil {
			t.Fatal(err)
		}

		done := make(chan proto.Resolution, 1)
		go func() {
			r, _ := sendNodeInteraction(context.Background(), s2, ix)
			done <- r
		}()
		select {
		case r := <-done:
			t.Fatalf("live=false must not short-circuit persisted RequiresReview=true: %+v", r)
		case <-time.After(150 * time.Millisecond):
		}
		if live := waitVisibleCard(t, hub2, ix.ID); !live.RequiresReview {
			t.Fatalf("live card should tighten from persisted RequiresReview=true: %+v", live)
		}
		no := false
		if code := resolveCardBus(t, peer2, ix.ID, proto.Resolution{Allow: &no}); code != http.StatusOK {
			t.Fatalf("resolve status = %d", code)
		}
		<-done
	})

	t.Run("live_false_db_read_error_fails_closed", func(t *testing.T) {
		_, hub, st := seedPreviewOutwardService(t, true)
		ix := makeCard("ix_live_false_read_err")
		if err := st.InsertInteraction(t.Context(), ix); err != nil {
			t.Fatal(err)
		}
		s2 := newPreviewService(t, hub, st)
		restoreAndSync(t, s2)
		_ = waitVisibleCard(t, hub, ix.ID)

		st.recordReadErr = errors.New("db read unavailable")
		if _, err := sendNodeInteraction(context.Background(), s2, ix); err == nil {
			t.Fatal("live=false with DB read error must fail closed and propagate error")
		}
	})
}

func TestFirstRelistInheritsPersistedRequiresReview(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Millisecond)
	makeCard := func(id string) proto.Interaction {
		return proto.Interaction{
			ID:           id,
			MachineID:    "mac",
			SessionID:    "codex-sess",
			Kind:         proto.IxPermission,
			ToolName:     "Lark",
			OutwardWrite: true,
			GatedCommand: &proto.GatedCommandSummary{
				Risk:       proto.GatedCommandWrite,
				References: []string{"lark-cli im +messages-send"},
				LineCount:  1,
			},
			MessagePreview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send", TargetID: "oc_team",
				Body: "deploy finished", BodySHA256: proto.DraftSHA256("deploy finished"),
			},
			CreatedAt: created,
			ExpiresAt: created.Add(10 * time.Minute),
		}
	}

	t.Run("inherits_persisted_true_on_first_relist", func(t *testing.T) {
		_, hub, st := seedPreviewOutwardService(t, true)
		ix := makeCard("ix_first_relist_inherit")
		persisted := ix
		persisted.RequiresReview = true
		if err := st.InsertInteraction(t.Context(), persisted); err != nil {
			t.Fatal(err)
		}
		s2 := newPreviewService(t, hub, st)
		sendCodexListed(t, s2, "mac", ix)
		got := waitVisibleCard(t, hub, ix.ID)
		if !got.RequiresReview {
			t.Fatalf("first relist must inherit persisted RequiresReview=true: %+v", got)
		}
	})
}

func TestEmptyCardbookFirstRelistTighteningPersistsRetriesAndSurvivesRestart(t *testing.T) {
	_, hub, st := seedPreviewOutwardService(t, false)
	created := time.Now().UTC().Truncate(time.Millisecond)
	ix := proto.Interaction{
		ID:           "ix_empty_book_first_relist_tighten",
		MachineID:    "mac",
		SessionID:    "codex-sess",
		Kind:         proto.IxPermission,
		ToolName:     "Lark",
		OutwardWrite: true,
		Resumable:    true,
		GatedCommand: &proto.GatedCommandSummary{
			Risk:       proto.GatedCommandWrite,
			References: []string{"lark-cli im +messages-send"},
			LineCount:  1,
		},
		MessagePreview: &proto.ApprovalMessagePreview{
			Channel: "larkcli", Operation: "send", TargetID: "oc_team",
			Body: "deploy finished", BodySHA256: proto.DraftSHA256("deploy finished"),
		},
		CreatedAt: created,
		ExpiresAt: created.Add(10 * time.Minute),
	}
	if err := st.InsertInteraction(t.Context(), ix); err != nil {
		t.Fatalf("InsertInteraction: %v", err)
	}

	s2 := newPreviewService(t, hub, st)
	st.reviewFloorErr = errors.New("transient first-relist write failure")
	beforeEvents := len(hub.toldOf(assistantwire.EventFleetInteraction))
	sendCodexListed(t, s2, "mac", ix)

	if gotEvents := len(hub.toldOf(assistantwire.EventFleetInteraction)); gotEvents != beforeEvents {
		t.Fatalf("first-relist tightening must not broadcast before persistence succeeds: before=%d after=%d", beforeEvents, gotEvents)
	}
	if rec, _ := st.InteractionRecord(t.Context(), ix.ID); rec == nil || rec.Interaction.RequiresReview {
		t.Fatalf("DB must still reflect failed first-relist write: %+v", rec)
	}

	st.reviewFloorErr = nil
	setInlinePreview(t, s2, true)
	sendCodexListed(t, s2, "mac", ix)

	if rec, err := st.InteractionRecord(t.Context(), ix.ID); err != nil || rec == nil || !rec.Interaction.RequiresReview {
		t.Fatalf("second relist must persist RequiresReview=true: rec=%+v err=%v", rec, err)
	}
	events := hub.toldOf(assistantwire.EventFleetInteraction)
	if len(events) <= beforeEvents {
		t.Fatal("second relist must broadcast tightened card once persistence succeeds")
	}
	var shown assistantwire.FleetInteraction
	if err := json.Unmarshal(events[len(events)-1], &shown); err != nil || shown.Interaction.ID != ix.ID || !shown.Interaction.RequiresReview {
		t.Fatalf("broadcast card mismatch: id=%q review=%v err=%v", shown.Interaction.ID, shown.Interaction.RequiresReview, err)
	}

	hub3 := newPreviewTestHub()
	s3 := newPreviewService(t, hub3, st)
	restoreAndSync(t, s3)
	if restored3 := waitVisibleCard(t, hub3, ix.ID); !restored3.RequiresReview {
		t.Fatalf("restart after first-relist persistence lost RequiresReview=true: %+v", restored3)
	}
}

func TestJoinWriteFailurePreservesOrphanGraceTimer(t *testing.T) {
	_, hub, st := seedPreviewOutwardService(t, false)
	created := time.Now().UTC().Truncate(time.Millisecond)
	ix := proto.Interaction{
		ID:             "ix_join_fail_keeps_grace",
		MachineID:      "mac",
		SessionID:      "main-sess",
		Kind:           proto.IxPermission,
		ToolName:       "Lark",
		OutwardWrite:   true,
		WriteOperation: true,
		Resumable:      true,
		EditableText:   "deploy finished",
		GatedCommand: &proto.GatedCommandSummary{
			Risk:       proto.GatedCommandWrite,
			References: []string{"lark-cli im +messages-send"},
			LineCount:  1,
		},
		MessagePreview: &proto.ApprovalMessagePreview{
			Channel: "larkcli", Operation: "send", TargetID: "oc_team",
			Body: "deploy finished", BodySHA256: proto.DraftSHA256("deploy finished"),
		},
		CreatedAt: created,
		ExpiresAt: time.Now().UTC().Add(200 * time.Millisecond),
	}
	if err := st.InsertInteraction(t.Context(), ix); err != nil {
		t.Fatalf("InsertInteraction: %v", err)
	}

	s2 := newPreviewService(t, hub, st)
	restoreAndSync(t, s2)
	_ = waitVisibleCard(t, hub, ix.ID)

	injectedErr := errors.New("injected join persistence failure")
	st.reviewFloorErr = injectedErr
	if _, err := sendNodeInteraction(context.Background(), s2, ix); !errors.Is(err, injectedErr) {
		t.Fatalf("expected Join to propagate injected persistence error %v, got %v", injectedErr, err)
	}

	deadline := time.Now().Add(3 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		status, _, _ := st.InteractionOutcome(t.Context(), ix.ID)
		if status != "pending" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("orphaned card %s was stranded after failed Join persistence", ix.ID)
		}
		<-tick.C
	}
}

func TestFirstRelistReadFailureDefersUntilRecoveryPersistsAndSurvivesRestart(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Millisecond)
	makeCard := func(id string) proto.Interaction {
		return proto.Interaction{
			ID:           id,
			MachineID:    "mac",
			SessionID:    "codex-sess",
			Kind:         proto.IxPermission,
			ToolName:     "Lark",
			OutwardWrite: true,
			Resumable:    true,
			GatedCommand: &proto.GatedCommandSummary{
				Risk:       proto.GatedCommandWrite,
				References: []string{"lark-cli im +messages-send"},
				LineCount:  1,
			},
			MessagePreview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send", TargetID: "oc_team",
				Body: "deploy finished", BodySHA256: proto.DraftSHA256("deploy finished"),
			},
			CreatedAt: created,
			ExpiresAt: created.Add(10 * time.Minute),
		}
	}

	t.Run("existing_pending_false_recovers_and_persists_true", func(t *testing.T) {
		_, _, st := seedPreviewOutwardService(t, true)
		ix := makeCard("ix_relist_read_err_existing_false")
		if err := st.InsertInteraction(t.Context(), ix); err != nil {
			t.Fatalf("InsertInteraction: %v", err)
		}

		hub := newPreviewTestHub()
		s2 := newPreviewService(t, hub, st)

		st.setDown(errors.New("transient db outage"))
		beforeEvents := len(hub.toldOf(assistantwire.EventFleetInteraction))
		sendCodexListed(t, s2, "mac", ix)

		if gotEvents := len(hub.toldOf(assistantwire.EventFleetInteraction)); gotEvents != beforeEvents {
			t.Fatalf("read-failed first relist must not broadcast prematurely: before=%d after=%d", beforeEvents, gotEvents)
		}
		s2.FleetUp(t.Context())
		if _, leaked := findCard(latestReconnectSnapshot(t, hub).Interactions, ix.ID); leaked {
			t.Fatalf("reconnect snapshot leaked unverified read-failed card %s", ix.ID)
		}

		st.setDown(nil)
		sendCodexListed(t, s2, "mac", ix)

		if rec, err := st.InteractionRecord(t.Context(), ix.ID); err != nil || rec == nil || !rec.Interaction.RequiresReview {
			t.Fatalf("recovered relist must persist RequiresReview=true: rec=%+v err=%v", rec, err)
		}
		events := hub.toldOf(assistantwire.EventFleetInteraction)
		if len(events) <= beforeEvents {
			t.Fatal("recovered relist must broadcast confirmed RequiresReview=true card")
		}
		var shown assistantwire.FleetInteraction
		if err := json.Unmarshal(events[len(events)-1], &shown); err != nil || shown.Interaction.ID != ix.ID || !shown.Interaction.RequiresReview {
			t.Fatalf("broadcast card mismatch: id=%q review=%v err=%v", shown.Interaction.ID, shown.Interaction.RequiresReview, err)
		}
		s2.FleetUp(t.Context())
		if snapIx, ok := findCard(latestReconnectSnapshot(t, hub).Interactions, ix.ID); !ok || !snapIx.RequiresReview {
			t.Fatalf("reconnect snapshot after recovery must carry confirmed RequiresReview=true: ok=%v ix=%+v", ok, snapIx)
		}

		hub3 := newPreviewTestHub()
		s3 := newPreviewService(t, hub3, st)
		restoreAndSync(t, s3)
		if restored := waitVisibleCard(t, hub3, ix.ID); !restored.RequiresReview {
			t.Fatalf("restart lost persisted RequiresReview=true after read-failure recovery: %+v", restored)
		}
	})

	t.Run("brand_new_card_after_read_failure_recovers_as_added", func(t *testing.T) {
		_, _, st := seedPreviewOutwardService(t, true)
		ix := makeCard("ix_relist_read_err_brand_new")

		hub := newPreviewTestHub()
		s2 := newPreviewService(t, hub, st)

		st.setDown(errors.New("transient db outage"))
		beforeEvents := len(hub.toldOf(assistantwire.EventFleetInteraction))
		sendCodexListed(t, s2, "mac", ix)
		if gotEvents := len(hub.toldOf(assistantwire.EventFleetInteraction)); gotEvents != beforeEvents {
			t.Fatalf("read-failed brand-new card must not broadcast prematurely: before=%d after=%d", beforeEvents, gotEvents)
		}
		s2.FleetUp(t.Context())
		if _, leaked := findCard(latestReconnectSnapshot(t, hub).Interactions, ix.ID); leaked {
			t.Fatalf("reconnect snapshot leaked unverified brand-new card %s", ix.ID)
		}

		st.setDown(nil)
		sendCodexListed(t, s2, "mac", ix)
		if rec, err := st.InteractionRecord(t.Context(), ix.ID); err != nil || rec == nil || !rec.Interaction.RequiresReview {
			t.Fatalf("brand-new card must be recorded with RequiresReview=true after recovery: rec=%+v err=%v", rec, err)
		}
		s2.FleetUp(t.Context())
		if snapIx, ok := findCard(latestReconnectSnapshot(t, hub).Interactions, ix.ID); !ok || !snapIx.RequiresReview {
			t.Fatalf("reconnect snapshot must publish brand-new card after recovery: ok=%v ix=%+v", ok, snapIx)
		}
	})
}

func TestReconnectSnapshotHoldsBackOnlyUnpublishedCards(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Millisecond)
	makeCard := func(id, session string) proto.Interaction {
		return proto.Interaction{
			ID:             id,
			MachineID:      "mac",
			SessionID:      session,
			Kind:           proto.IxPermission,
			ToolName:       "Lark",
			OutwardWrite:   true,
			WriteOperation: true,
			Resumable:      true,
			EditableText:   "deploy finished",
			GatedCommand: &proto.GatedCommandSummary{
				Risk:       proto.GatedCommandWrite,
				References: []string{"lark-cli im +messages-send"},
				LineCount:  1,
			},
			MessagePreview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send", TargetID: "oc_team",
				Body: "deploy finished", BodySHA256: proto.DraftSHA256("deploy finished"),
			},
			CreatedAt: created,
			ExpiresAt: created.Add(10 * time.Minute),
		}
	}

	t.Run("relist_write_failure_hides_card_from_reconnect_snapshot_until_confirmed", func(t *testing.T) {
		_, _, st := seedPreviewOutwardService(t, false)
		ix := makeCard("ix_snap_relist_pending", "codex-sess")
		if err := st.InsertInteraction(t.Context(), ix); err != nil {
			t.Fatal(err)
		}
		hub := newPreviewTestHub()
		s2 := newPreviewService(t, hub, st)
		st.reviewFloorErr = errors.New("transient relist write error")
		sendCodexListed(t, s2, "mac", ix)

		s2.FleetUp(t.Context())
		if _, leaked := findCard(latestReconnectSnapshot(t, hub).Interactions, ix.ID); leaked {
			t.Fatalf("EventFleetInteractions leaked unconfirmed relist card %s", ix.ID)
		}

		st.reviewFloorErr = nil
		sendCodexListed(t, s2, "mac", ix)
		s2.FleetUp(t.Context())
		if snapIx, ok := findCard(latestReconnectSnapshot(t, hub).Interactions, ix.ID); !ok || !snapIx.RequiresReview {
			t.Fatalf("EventFleetInteractions must include card after persistence confirms: ok=%v ix=%+v", ok, snapIx)
		}
	})

	t.Run("join_write_failure_keeps_published_card_in_reconnect_snapshot", func(t *testing.T) {
		_, _, st := seedPreviewOutwardService(t, false)
		ix := makeCard("ix_snap_join_pending", "main-sess")
		if err := st.InsertInteraction(t.Context(), ix); err != nil {
			t.Fatal(err)
		}
		hub := newPreviewTestHub()
		s2 := newPreviewService(t, hub, st)
		restoreAndSync(t, s2)
		_ = waitVisibleCard(t, hub, ix.ID)

		st.reviewFloorErr = errors.New("transient join write error")
		if _, err := sendNodeInteraction(context.Background(), s2, ix); err == nil {
			t.Fatal("expected Join write error")
		}
		s2.FleetUp(t.Context())
		// The hub takes a card missing from this list as resolved, and the apps have this one.
		if snapIx, ok := findCard(latestReconnectSnapshot(t, hub).Interactions, ix.ID); !ok || !snapIx.RequiresReview {
			t.Fatalf("EventFleetInteractions must keep the published card, held to a review: ok=%v ix=%+v", ok, snapIx)
		}

		st.reviewFloorErr = nil
		ctx2, cancel2 := context.WithCancel(context.Background())
		done2 := make(chan error, 1)
		go func() {
			_, err := sendNodeInteraction(ctx2, s2, ix)
			done2 <- err
		}()
		deadline := time.Now().Add(5 * time.Second)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			rec, _ := st.InteractionRecord(t.Context(), ix.ID)
			if rec != nil && rec.Interaction.RequiresReview {
				if got, ok := findCard(visibleCards(hub), ix.ID); ok && got.RequiresReview {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("Join retry did not confirm persistence for %s", ix.ID)
			}
			<-tick.C
		}
		s2.FleetUp(t.Context())
		if snapIx, ok := findCard(latestReconnectSnapshot(t, hub).Interactions, ix.ID); !ok || !snapIx.RequiresReview {
			t.Fatalf("EventFleetInteractions must include Join card after confirmation: ok=%v ix=%+v", ok, snapIx)
		}
		cancel2()
		<-done2
	})
}

// settleCard is a listed outward permission card for the tests below.
func settleCard(id, session string, created time.Time) proto.Interaction {
	return proto.Interaction{
		ID: id, MachineID: "mac", SessionID: session, Kind: proto.IxPermission, ToolName: "Lark", OutwardWrite: true, Resumable: true,
		GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, References: []string{"lark-cli im +messages-send"}, LineCount: 1},
		MessagePreview: &proto.ApprovalMessagePreview{
			Channel: "larkcli", Operation: "send", TargetID: "oc_team",
			Body: "deploy finished", BodySHA256: proto.DraftSHA256("deploy finished"),
		},
		CreatedAt: created, ExpiresAt: created.Add(time.Hour),
	}
}

// A node tells its list again only when it changes. A card whose row could not be read must therefore reach the apps
// through the manager's own tick once the store is back. The clock is the bubble's, so the real expireLoop runs.
func TestUnreadCardIsPublishedByTheManagersTickWithoutAnotherNodeList(t *testing.T) {
	for _, stored := range []bool{false, true} {
		t.Run(fmt.Sprintf("row_exists_%v", stored), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				_, _, st := seedPreviewOutwardService(t, true)
				hub := newPreviewTestHub()
				svc := newPreviewService(t, hub, st)
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				svc.FleetUp(ctx)

				ix := settleCard("ix_tick", "codex-sess", time.Now().UTC())
				if stored {
					if err := st.InsertInteraction(ctx, ix); err != nil {
						t.Fatal(err)
					}
				}
				st.setDown(errors.New("database away"))
				sendCodexListed(t, svc, "mac", ix) // the only list the node sends
				synctest.Sleep(2 * time.Minute)
				if n := len(hub.toldOf(assistantwire.EventFleetInteraction)); n != 0 {
					t.Fatalf("told %d cards while the store is away", n)
				}
				svc.FleetUp(ctx)
				if _, leaked := findCard(latestReconnectSnapshot(t, hub).Interactions, ix.ID); leaked {
					t.Fatal("the reconnect list has a card no app was told of")
				}

				st.setDown(nil)
				synctest.Sleep(31 * time.Second)
				if got, ok := findCard(visibleCards(hub), ix.ID); !ok || !got.RequiresReview {
					t.Fatalf("the card did not reach the apps after the store came back: ok=%v %+v", ok, got)
				}
				if rec, err := st.InteractionRecord(ctx, ix.ID); err != nil || rec == nil || rec.Status != "pending" || !rec.Interaction.RequiresReview {
					t.Fatalf("row = %+v, %v; want it pending with its review", rec, err)
				}
				svc.FleetUp(ctx)
				if _, ok := findCard(latestReconnectSnapshot(t, hub).Interactions, ix.ID); !ok {
					t.Fatal("the reconnect list lacks the published card")
				}
				told := len(hub.toldOf(assistantwire.EventFleetInteraction))
				synctest.Sleep(2 * time.Minute)
				if n := len(hub.toldOf(assistantwire.EventFleetInteraction)); n != told {
					t.Fatalf("a settled card was told again: %d, then %d", told, n)
				}
				stop()
				synctest.Wait()
			})
		})
	}
}

// closeRecordingDevices keeps what closing a session was asked to cancel.
type closeRecordingDevices struct {
	*autonomyTestDevices
	closes chan string
}

func (d *closeRecordingDevices) CallNode(ctx context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	if method == "session.close" {
		d.closes <- string(params)
	}
	return d.autonomyTestDevices.CallNode(ctx, machine, method, params)
}

// Archiving an Agent cancels every card it waits on, also one no app was told of yet.
func TestForceArchiveCancelsAnUnpublishedCard(t *testing.T) {
	_, _, st := seedPreviewOutwardService(t, true)
	hub := newPreviewTestHub()
	devs := &closeRecordingDevices{autonomyTestDevices: &autonomyTestDevices{hub: hub.autonomyTestHub}, closes: make(chan string, 1)}
	hub.sessions["server"] = []proto.Session{{SessionID: "codex-sess", MachineID: "server", Agent: "codex", Cwd: "/home/dev/work", Status: proto.StatusBlocked, State: proto.StateNeedsYou}}
	svc := assistant.New(assistant.Options{
		ID: "assistant", Hub: hub, Devices: devs,
		Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: safePreviewLogf(t),
	})
	svc.FleetUp(t.Context())
	ix := settleCard("ix_archive", "codex-sess", time.Now().UTC().Truncate(time.Millisecond))
	st.setDown(errors.New("database away"))
	sendCodexListed(t, svc, "server", ix)
	if _, ok := findCard(visibleCards(hub), ix.ID); ok {
		t.Fatal("the card was published before its floor is known")
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/server/codex-sess/archive?force=1", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, req)
	select {
	case params := <-devs.closes:
		if !strings.Contains(params, ix.ID) {
			t.Fatalf("session.close %s leaves card %s pending", params, ix.ID)
		}
	default:
		t.Fatalf("the session was not closed: %d %s", w.Code, w.Body)
	}
}

// The apps have a card whose first save failed. Tightening it finds no row to update: it is saved, then shown.
func TestTighteningAPublishedCardWithoutARowSavesIt(t *testing.T) {
	_, hub, st := seedPreviewOutwardService(t, true)
	svc := newPreviewService(t, hub, st)
	ix := settleCard("ix_no_row", "codex-sess", time.Now().UTC().Truncate(time.Millisecond))

	st.hookMu.Lock()
	st.insertErr = errors.New("first save failed")
	st.hookMu.Unlock()
	sendCodexListed(t, svc, "mac", ix)
	if got := waitVisibleCard(t, hub, ix.ID); got.RequiresReview {
		t.Fatalf("expected the card without a review: %+v", got)
	}
	if rec, _ := st.InteractionRecord(t.Context(), ix.ID); rec != nil {
		t.Fatalf("expected no row: %+v", rec)
	}

	st.setDown(nil)
	setInlinePreview(t, svc, false)
	sendCodexListed(t, svc, "mac", ix)
	if got := waitVisibleCard(t, hub, ix.ID); !got.RequiresReview {
		t.Fatalf("the tightened card was not shown: %+v", got)
	}
	if rec, err := st.InteractionRecord(t.Context(), ix.ID); err != nil || rec == nil || rec.Status != "pending" || !rec.Interaction.RequiresReview {
		t.Fatalf("row = %+v, %v; want it pending with its review", rec, err)
	}
	hub2 := newPreviewTestHub()
	svc2 := newPreviewService(t, hub2, st)
	setInlinePreview(t, svc2, true)
	restoreAndSync(t, svc2)
	if got := waitVisibleCard(t, hub2, ix.ID); !got.RequiresReview {
		t.Fatalf("a restart lost the review: %+v", got)
	}
}

// A store that cannot be read must not hold back, or tighten, a permission card no review floor applies to.
func TestOrdinaryPermissionCardIsPublishedWhileTheStoreCannotBeRead(t *testing.T) {
	_, hub, st := seedPreviewOutwardService(t, true)
	svc := newPreviewService(t, hub, st)
	created := time.Now().UTC().Truncate(time.Millisecond)
	ordinary := proto.Interaction{
		ID: "ix_ordinary", MachineID: "mac", SessionID: "codex-sess", Kind: proto.IxPermission, ToolName: "Bash",
		CreatedAt: created, ExpiresAt: created.Add(time.Hour),
	}
	outward := settleCard("ix_outward", "codex-sess", created)
	st.setDown(errors.New("database away"))
	sendCodexListed(t, svc, "mac", ordinary, outward)
	if got := waitVisibleCard(t, hub, ordinary.ID); got.RequiresReview {
		t.Fatalf("the ordinary card was tightened: %+v", got)
	}
	if got, ok := findCard(visibleCards(hub), outward.ID); ok {
		t.Fatalf("the outward card was published before its floor is known: %+v", got)
	}

	// The same holds for a card its hook asks.
	asked := ordinary
	asked.ID, asked.SessionID = "ix_ordinary_asked", "s1"
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := sendNodeInteraction(ctx, svc, asked)
		done <- err
	}()
	if got := waitVisibleCard(t, hub, asked.ID); got.RequiresReview {
		t.Fatalf("the ordinary card its hook asks was tightened: %+v", got)
	}
	cancel()
	<-done
}

func TestJoinConfirmInFlightRaces(t *testing.T) {
	setupBlockedJoin := func(t *testing.T, id string, ttl time.Duration, afterSQL bool) (*assistant.Service, *previewTestHub, *previewMemStore, *rpc.Peer, proto.Interaction, chan struct{}, chan struct{}) {
		t.Helper()
		_, _, st := seedPreviewOutwardService(t, false)
		created := time.Now().UTC().Truncate(time.Millisecond)
		ix := proto.Interaction{
			ID:             id,
			MachineID:      "mac",
			SessionID:      "main-sess",
			Kind:           proto.IxPermission,
			ToolName:       "Lark",
			OutwardWrite:   true,
			WriteOperation: true,
			Resumable:      true,
			EditableText:   "deploy finished",
			GatedCommand: &proto.GatedCommandSummary{
				Risk:       proto.GatedCommandWrite,
				References: []string{"lark-cli im +messages-send"},
				LineCount:  1,
			},
			MessagePreview: &proto.ApprovalMessagePreview{
				Channel: "larkcli", Operation: "send", TargetID: "oc_team",
				Body: "deploy finished", BodySHA256: proto.DraftSHA256("deploy finished"),
			},
			CreatedAt: created,
			ExpiresAt: time.Now().UTC().Add(ttl),
		}
		if err := st.InsertInteraction(t.Context(), ix); err != nil {
			t.Fatalf("InsertInteraction: %v", err)
		}
		s2, hub, peer := newPreviewBusService(t, st)
		_ = waitVisibleCard(t, hub, ix.ID)

		entered := make(chan struct{})
		release := make(chan struct{})
		st.hookMu.Lock()
		if afterSQL {
			st.onAfterReviewFloorWrite = func(context.Context, proto.Interaction) {
				close(entered)
				<-release
			}
		} else {
			st.onReviewFloorWrite = func(context.Context, proto.Interaction) error {
				close(entered)
				<-release
				return nil
			}
		}
		st.hookMu.Unlock()
		return s2, hub, st, peer, ix, entered, release
	}

	t.Run("claimed_by_answer_after_write_before_confirm_delivers_answer_without_rebroadcast", func(t *testing.T) {
		s2, hub, _, peer, ix, entered, release := setupBlockedJoin(t, "ix_race_answered_post_sql", 10*time.Minute, true)
		beforeEvents := len(hub.toldOf(assistantwire.EventFleetInteraction))
		type result struct {
			r   proto.Resolution
			err error
		}
		done := make(chan result, 1)
		go func() {
			r, err := sendNodeInteraction(context.Background(), s2, ix)
			done <- result{r, err}
		}()
		<-entered

		yes := true
		if code := resolveCardBus(t, peer, ix.ID, proto.Resolution{Allow: &yes, AnsweredBy: "owner"}); code != http.StatusOK {
			t.Fatalf("resolve status = %d", code)
		}
		close(release)

		got := <-done
		if got.err != nil || got.r.Allow == nil || !*got.r.Allow {
			t.Fatalf("expected post-SQL answered card to deliver answer cleanly, got r=%+v err=%v", got.r, got.err)
		}
		if gotEvents := len(hub.toldOf(assistantwire.EventFleetInteraction)); gotEvents != beforeEvents {
			t.Fatalf("post-SQL answered card must not be re-broadcast: before=%d after=%d", beforeEvents, gotEvents)
		}
	})

	t.Run("claimed_by_answer_during_write_delivers_answer_without_rebroadcast", func(t *testing.T) {
		s2, hub, _, peer, ix, entered, release := setupBlockedJoin(t, "ix_race_answered", 10*time.Minute, false)
		beforeEvents := len(hub.toldOf(assistantwire.EventFleetInteraction))
		type result struct {
			r   proto.Resolution
			err error
		}
		done := make(chan result, 1)
		go func() {
			r, err := sendNodeInteraction(context.Background(), s2, ix)
			done <- result{r, err}
		}()
		<-entered

		yes := true
		if code := resolveCardBus(t, peer, ix.ID, proto.Resolution{Allow: &yes, AnsweredBy: "owner"}); code != http.StatusOK {
			t.Fatalf("resolve status = %d", code)
		}
		close(release)

		got := <-done
		if got.err != nil || got.r.Allow == nil || !*got.r.Allow {
			t.Fatalf("expected existing answer to be delivered cleanly, got r=%+v err=%v", got.r, got.err)
		}
		if gotEvents := len(hub.toldOf(assistantwire.EventFleetInteraction)); gotEvents != beforeEvents {
			t.Fatalf("answered card must not be re-broadcast after blocked Join write: before=%d after=%d", beforeEvents, gotEvents)
		}
	})

	t.Run("removed_during_write_fails_closed_without_rebroadcast", func(t *testing.T) {
		s2, hub, _, _, ix, entered, release := setupBlockedJoin(t, "ix_race_removed", 10*time.Minute, false)
		beforeEvents := len(hub.toldOf(assistantwire.EventFleetInteraction))
		type result struct {
			r   proto.Resolution
			err error
		}
		done := make(chan result, 1)
		go func() {
			r, err := sendNodeInteraction(context.Background(), s2, ix)
			done <- result{r, err}
		}()
		<-entered

		s2.FinishInteraction(ix.ID)
		close(release)

		got := <-done
		if !errors.Is(got.err, cardanswer.ErrNotPending) {
			t.Fatalf("expected ErrNotPending when card removed mid-write, got r=%+v err=%v", got.r, got.err)
		}
		if gotEvents := len(hub.toldOf(assistantwire.EventFleetInteraction)); gotEvents != beforeEvents {
			t.Fatalf("removed card must not be re-broadcast: before=%d after=%d", beforeEvents, gotEvents)
		}
	})

	t.Run("grace_expired_during_write_dismisses_without_rebroadcast", func(t *testing.T) {
		s2, hub, st, _, ix, entered, release := setupBlockedJoin(t, "ix_race_grace_expired", 250*time.Millisecond, false)
		beforeEvents := len(hub.toldOf(assistantwire.EventFleetInteraction))
		type result struct {
			r   proto.Resolution
			err error
		}
		done := make(chan result, 1)
		go func() {
			r, err := sendNodeInteraction(context.Background(), s2, ix)
			done <- result{r, err}
		}()
		<-entered

		deadline := time.Now().Add(3 * time.Second)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			status, _, _ := st.InteractionOutcome(t.Context(), ix.ID)
			if status != "pending" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("orphan grace timer did not fire while Join write was blocked for %s", ix.ID)
			}
			<-tick.C
		}
		close(release)

		got := <-done
		if got.err != nil || !got.r.Dismiss {
			t.Fatalf("expected grace-ended card to return Dismiss cleanly, got r=%+v err=%v", got.r, got.err)
		}
		if gotEvents := len(hub.toldOf(assistantwire.EventFleetInteraction)); gotEvents != beforeEvents {
			t.Fatalf("grace-ended card must not be re-broadcast: before=%d after=%d", beforeEvents, gotEvents)
		}
	})
}

// compositeDetachedRepoStore delegates SetInteractionRequiresReview to a real *repositorystore.Store
// backed by a detached *db.DB while serving unrelated manager reads from memory so the test runs
// without a live Postgres instance.
type compositeDetachedRepoStore struct {
	*previewMemStore
	repo *repositorystore.Store
}

func (c *compositeDetachedRepoStore) SetInteractionRequiresReview(ctx context.Context, ix proto.Interaction) error {
	return c.repo.SetInteractionRequiresReview(ctx, ix)
}

func newPreviewServiceWithStore(t testing.TB, hub *previewTestHub, st assistant.Store) *assistant.Service {
	t.Helper()
	return assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: &autonomyTestDevices{hub: hub.autonomyTestHub},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    safePreviewLogf(t),
	})
}

func TestProductionRepositoryStoreDetachedFailsClosedAndBlocksBroadcast(t *testing.T) {
	// (a) Direct real *repositorystore.Store with nil or detached *db.DB must fail closed, never nil.
	ixDirect := proto.Interaction{
		ID:             "ix_prod_detached_direct",
		MachineID:      "mac",
		SessionID:      "s1",
		Kind:           proto.IxPermission,
		RequiresReview: true,
		CreatedAt:      time.Now().UTC().Truncate(time.Millisecond),
	}
	if err := codexq.PersistRequiresReview(t.Context(), time.Second, repositorystore.New(&db.DB{}), ixDirect); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("PersistRequiresReview(repositorystore.New(detached)) = %v, want ErrNilExecutor", err)
	}
	if err := codexq.PersistRequiresReview(t.Context(), time.Second, (*repositorystore.Store)(nil), ixDirect); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("PersistRequiresReview(nil *repositorystore.Store) = %v, want ErrNilExecutor", err)
	}

	// (a)+(b) Real manager wired with a store whose review-floor writes run through real
	// (*repositorystore.Store).SetInteractionRequiresReview over a detached *db.DB: tightening write
	// fails closed, keeps the dirty flag set, and suppresses broadcasts.
	mem := newPreviewMemStore()
	putPreviewAssistantSettings(t, mem, true)
	st := &compositeDetachedRepoStore{previewMemStore: mem, repo: repositorystore.New(&db.DB{})}
	hub := newPreviewTestHub()
	s := newPreviewServiceWithStore(t, hub, st)

	created := time.Now().UTC().Truncate(time.Millisecond)
	ix := proto.Interaction{
		ID:             "ix_prod_detached_live",
		MachineID:      "mac",
		SessionID:      "codex-sess",
		Kind:           proto.IxPermission,
		ToolName:       "Lark",
		OutwardWrite:   true,
		WriteOperation: true,
		Resumable:      true,
		EditableText:   "Hello team",
		GatedCommand: &proto.GatedCommandSummary{
			Risk:       proto.GatedCommandWrite,
			References: []string{"lark-cli im +messages-send"},
			LineCount:  1,
		},
		MessagePreview: &proto.ApprovalMessagePreview{
			Channel: "larkcli", Operation: "send", TargetID: "oc_team",
			Body: "Hello team", BodySHA256: proto.DraftSHA256("Hello team"),
		},
		CreatedAt: created,
		ExpiresAt: created.Add(10 * time.Minute),
	}

	reqCtx, cancelReq := context.WithCancel(context.Background())
	waitDone := make(chan error, 1)
	go func() {
		_, err := sendNodeInteraction(reqCtx, s, ix)
		waitDone <- err
	}()
	shown := waitVisibleCard(t, hub, ix.ID)
	if shown.RequiresReview {
		t.Fatal("expected initial inline-preview-on card to start with RequiresReview=false")
	}

	// Toggle inline preview OFF and trigger relist tightening through (*repositorystore.Store).SetInteractionRequiresReview.
	setInlinePreview(t, s, false)
	beforeRelistEvents := len(hub.toldOf(assistantwire.EventFleetInteraction))
	sendCodexListed(t, s, "mac", ix)
	if got := len(hub.toldOf(assistantwire.EventFleetInteraction)); got != beforeRelistEvents {
		t.Fatalf("detached *repositorystore.Store relist failure must not broadcast card: before=%d after=%d", beforeRelistEvents, got)
	}
	s.FleetUp(t.Context())
	if snapIx, ok := findCard(latestReconnectSnapshot(t, hub).Interactions, ix.ID); !ok || !snapIx.RequiresReview {
		t.Fatalf("published card after detached *repositorystore.Store failure must stay in the reconnect snapshot, held to a review: ok=%v ix=%+v", ok, snapIx)
	}
	rec, err := mem.InteractionRecord(t.Context(), ix.ID)
	if err != nil || rec == nil || rec.Interaction.RequiresReview {
		t.Fatalf("durable record must remain RequiresReview=false on detached failure, got (%+v, %v)", rec, err)
	}

	// Join tightening on the same occurrence must propagate db.ErrNilExecutor (never nil) and not broadcast.
	if _, joinErr := sendNodeInteraction(t.Context(), s, ix); !errors.Is(joinErr, db.ErrNilExecutor) {
		t.Fatalf("Join with detached *repositorystore.Store err = %v, want ErrNilExecutor", joinErr)
	}
	if got := len(hub.toldOf(assistantwire.EventFleetInteraction)); got != beforeRelistEvents {
		t.Fatalf("detached *repositorystore.Store Join failure must not broadcast card: before=%d after=%d", beforeRelistEvents, got)
	}

	cancelReq()
	<-waitDone
	s.FinishInteraction(ix.ID)
}

func TestProductionRepositoryStoreRestartPersistencePostgres(t *testing.T) {
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	database, err := db.Open(t.Context(), url, db.AllSets)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(t.Context()); err != nil {
		t.Fatalf("TruncateForTest: %v", err)
	}

	// Production wiring matching assistant/main.go: repositorystore.New(database) passed directly as Store.
	st1 := repositorystore.New(database)
	if err := st1.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":              "mac",
		"main":                    "main-sess",
		"main_machine_id":         "mac",
		"orchestration_policy":    permissions.OrchestrationAutonomous,
		"approval_inline_preview": true,
	}); err != nil {
		t.Fatalf("PutSetting(assistant): %v", err)
	}
	hub1 := newPreviewTestHub()
	s1 := newPreviewServiceWithStore(t, hub1, st1)

	created := time.Now().UTC().Truncate(time.Microsecond)
	ix := proto.Interaction{
		ID:             "ix_prod_repo_restart",
		MachineID:      "mac",
		SessionID:      "codex-sess",
		Kind:           proto.IxPermission,
		ToolName:       "Lark",
		OutwardWrite:   true,
		WriteOperation: true,
		Resumable:      true,
		EditableText:   "Quarterly release note",
		GatedCommand: &proto.GatedCommandSummary{
			Risk:       proto.GatedCommandWrite,
			References: []string{"lark-cli im +messages-send"},
			LineCount:  1,
		},
		MessagePreview: &proto.ApprovalMessagePreview{
			Channel: "larkcli", Operation: "send", TargetID: "oc_team",
			Body: "Quarterly release note", BodySHA256: proto.DraftSHA256("Quarterly release note"),
		},
		CreatedAt: created,
		ExpiresAt: created.Add(10 * time.Minute),
	}

	reqCtx1, cancelReq1 := context.WithCancel(context.Background())
	waitDone1 := make(chan error, 1)
	go func() {
		_, err := sendNodeInteraction(reqCtx1, s1, ix)
		waitDone1 <- err
	}()
	if shown := waitVisibleCard(t, hub1, ix.ID); shown.RequiresReview {
		t.Fatal("expected initial inline-preview-on card to start with RequiresReview=false")
	}

	recBefore, err := st1.InteractionRecord(t.Context(), ix.ID)
	if err != nil || recBefore == nil || recBefore.Status != "pending" || recBefore.Interaction.RequiresReview {
		t.Fatalf("before tighten DB record = (%+v, %v), want pending RequiresReview=false", recBefore, err)
	}

	// Toggle inline preview OFF and relist: production *repositorystore.Store persists RequiresReview=true via db.FencedWriteTx.
	setInlinePreview(t, s1, false)
	sendCodexListed(t, s1, "mac", ix)

	var tightened proto.Interaction
	for _, raw := range hub1.toldOf(assistantwire.EventFleetInteraction) {
		var fi assistantwire.FleetInteraction
		if json.Unmarshal(raw, &fi) == nil && fi.Interaction.ID == ix.ID && fi.Interaction.RequiresReview {
			tightened = fi.Interaction
		}
	}
	if !tightened.RequiresReview {
		t.Fatal("expected EventFleetInteraction broadcast with RequiresReview=true after production *repositorystore.Store persist")
	}

	recAfter, err := st1.InteractionRecord(t.Context(), ix.ID)
	if err != nil || recAfter == nil || recAfter.Status != "pending" || !recAfter.Interaction.RequiresReview {
		t.Fatalf("after tighten DB record = (%+v, %v), want pending RequiresReview=true", recAfter, err)
	}

	// Simulate manager restart onto a fresh Service sharing repositorystore.New(database) with inline preview back ON.
	cancelReq1()
	<-waitDone1

	st2 := repositorystore.New(database)
	hub2 := newPreviewTestHub()
	s2 := newPreviewServiceWithStore(t, hub2, st2)
	setInlinePreview(t, s2, true)
	restoreAndSync(t, s2)
	restored := waitVisibleCard(t, hub2, ix.ID)
	if !restored.RequiresReview {
		t.Fatalf("restored card after restart via *repositorystore.Store lost RequiresReview=true: %+v", restored)
	}

	// Replaying the same occurrence with RequiresReview=false while inline preview is ON must preserve RequiresReview=true.
	reqCtx2, cancelReq2 := context.WithCancel(context.Background())
	waitDone2 := make(chan error, 1)
	go func() {
		_, err := sendNodeInteraction(reqCtx2, s2, ix)
		waitDone2 <- err
	}()
	s2.FleetUp(t.Context())
	if snapIx, ok := findCard(latestReconnectSnapshot(t, hub2).Interactions, ix.ID); !ok || !snapIx.RequiresReview {
		t.Fatalf("replayed card after restart must keep RequiresReview=true: ok=%v ix=%+v", ok, snapIx)
	}
	cancelReq2()
	<-waitDone2
	s2.FinishInteraction(ix.ID)
}

// setInsertErr makes only the first save of a card fail; nil ends it.
func (m *previewMemStore) setInsertErr(err error) {
	m.hookMu.Lock()
	defer m.hookMu.Unlock()
	m.insertErr = err
}

func requireStoredReview(t *testing.T, st *previewMemStore, id string) {
	t.Helper()
	if rec, err := st.InteractionRecord(t.Context(), id); err != nil || rec == nil || rec.Status != "pending" || !rec.Interaction.RequiresReview {
		t.Fatalf("row = %+v, %v; want it pending with its review", rec, err)
	}
}

// A card that needs a review from the start, as inline preview is off, may fail its first save. The manager saves it
// later, so the same occurrence asked again after a restart, with inline preview back on, still waits for its review.
func TestFailedFirstSaveOfAReviewCardIsRetriedAndSurvivesRestart(t *testing.T) {
	ask := func(ctx context.Context, svc *assistant.Service, ix proto.Interaction) <-chan proto.Resolution {
		done := make(chan proto.Resolution, 1)
		go func() {
			r, _ := sendNodeInteraction(ctx, svc, ix)
			done <- r
		}()
		return done
	}
	for _, tc := range []struct {
		name  string
		save  func(ctx context.Context, svc *assistant.Service, ix proto.Interaction) // what comes after the store is back
		list  bool                                                                    // the node lists the card instead of its hook asking for it
		again bool                                                                    // restart restores the history before the card is asked again
	}{
		{name: "hook, saved by the tick", save: func(context.Context, *assistant.Service, proto.Interaction) { synctest.Sleep(31 * time.Second) }},
		{name: "hook, saved by the tick, restored first", save: func(context.Context, *assistant.Service, proto.Interaction) { synctest.Sleep(31 * time.Second) }, again: true},
		{name: "hook, saved when it asks again", save: func(ctx context.Context, svc *assistant.Service, ix proto.Interaction) {
			ask(ctx, svc, ix)
			synctest.Wait()
		}},
		{name: "hook, saved when the node lists it", save: func(_ context.Context, svc *assistant.Service, ix proto.Interaction) {
			sendCodexListed(t, svc, "mac", ix)
		}},
		{name: "listed, saved by the tick", save: func(context.Context, *assistant.Service, proto.Interaction) { synctest.Sleep(31 * time.Second) }, list: true},
		{name: "listed, saved when listed again", save: func(_ context.Context, svc *assistant.Service, ix proto.Interaction) {
			sendCodexListed(t, svc, "mac", ix)
		}, list: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				_, _, st := seedPreviewOutwardService(t, false)
				hub := newPreviewTestHub()
				svc := newPreviewService(t, hub, st)
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				svc.FleetUp(ctx)
				ix := settleCard("ix_first_save", "main-sess", time.Now().UTC())
				ix.WriteOperation, ix.EditableText = true, ix.MessagePreview.Body

				st.setInsertErr(errors.New("database away"))
				if tc.list {
					sendCodexListed(t, svc, "mac", ix)
				} else {
					ask(ctx, svc, ix)
				}
				synctest.Sleep(time.Minute) // a pass that fails too
				if got, ok := findCard(visibleCards(hub), ix.ID); !ok || !got.RequiresReview {
					t.Fatalf("the card must wait for its review: ok=%v %+v", ok, got)
				}
				if rec, _ := st.InteractionRecord(ctx, ix.ID); rec != nil {
					t.Fatalf("expected no row: %+v", rec)
				}

				setInlinePreview(t, svc, true)
				st.setInsertErr(nil)
				tc.save(ctx, svc, ix)
				requireStoredReview(t, st, ix.ID)
				stop()
				synctest.Wait()

				hub2 := newPreviewTestHub()
				svc2 := newPreviewService(t, hub2, st)
				ctx2, stop2 := context.WithCancel(t.Context())
				defer stop2()
				if tc.again {
					svc2.RestoreInteractions(ctx2)
				}
				done := ask(ctx2, svc2, ix)
				synctest.Wait()
				select {
				case r := <-done:
					t.Fatalf("the restarted manager answered without a review: %+v", r)
				default:
				}
				svc2.FleetUp(ctx2)
				got, ok := findCard(latestReconnectSnapshot(t, hub2).Interactions, ix.ID)
				if !ok || !got.RequiresReview || proto.AutonomousApprovalEligible(got) {
					t.Fatalf("the restarted manager lost the review: ok=%v %+v", ok, got)
				}
				if payload := pushburst.InteractionPayloadIn(i18n.En, got, "box"); payload["requires_review"] != true {
					t.Fatalf("a push may offer a quick Allow: %+v", payload)
				}

				// The same card is allowed on its own when nothing kept its floor, so the wait above is the floor's.
				fresh := newPreviewMemStore()
				putPreviewAssistantSettings(t, fresh, true)
				if err := fresh.PutSetting(ctx2, settings.OutboundUserConfirmKey, false); err != nil {
					t.Fatal(err)
				}
				if r, err := sendNodeInteraction(ctx2, newPreviewService(t, newPreviewTestHub(), fresh), ix); err != nil || r.Allow == nil || !*r.Allow {
					t.Fatalf("control: %+v, %v", r, err)
				}
				stop2()
				synctest.Wait()
			})
		})
	}
}

// A card the node lists is live with its review saved, but the store later lacks that floor. Listing the card again must
// save the floor, so a restarted manager with inline preview back on still waits for the review.
func TestRelistedReviewCardSavesTheFloorTheStoreLacksAndSurvivesRestart(t *testing.T) {
	for _, row := range []bool{true, false} {
		t.Run(fmt.Sprintf("row_exists_%v", row), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				_, _, st := seedPreviewOutwardService(t, false)
				hub := newPreviewTestHub()
				svc := newPreviewService(t, hub, st)
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				svc.FleetUp(ctx)
				ix := settleCard("ix_relisted", "main-sess", time.Now().UTC())
				ix.WriteOperation, ix.EditableText = true, ix.MessagePreview.Body
				sendCodexListed(t, svc, "mac", ix)
				requireStoredReview(t, st, ix.ID)

				st.fmu.Lock()
				if row {
					st.recs[0].Interaction.RequiresReview = false
				} else {
					st.recs = nil
					delete(st.status, ix.ID)
				}
				st.fmu.Unlock()
				synctest.Sleep(time.Minute)
				if rec, _ := st.InteractionRecord(ctx, ix.ID); rec != nil && rec.Interaction.RequiresReview {
					t.Fatal("the floor was saved without another list, so this test does not cover the list")
				}
				setInlinePreview(t, svc, true)
				sendCodexListed(t, svc, "mac", ix)
				requireStoredReview(t, st, ix.ID)
				stop()
				synctest.Wait()

				hub2 := newPreviewTestHub()
				svc2 := newPreviewService(t, hub2, st)
				ctx2, stop2 := context.WithCancel(t.Context())
				defer stop2()
				svc2.RestoreInteractions(ctx2)
				done := make(chan proto.Resolution, 1)
				go func() {
					r, _ := sendNodeInteraction(ctx2, svc2, ix)
					done <- r
				}()
				synctest.Wait()
				select {
				case r := <-done:
					t.Fatalf("the restarted manager answered without a review: %+v", r)
				default:
				}
				svc2.FleetUp(ctx2)
				got, ok := findCard(latestReconnectSnapshot(t, hub2).Interactions, ix.ID)
				if !ok || !got.RequiresReview || proto.AutonomousApprovalEligible(got) {
					t.Fatalf("the restarted manager lost the review: ok=%v %+v", ok, got)
				}
				stop2()
				synctest.Wait()
			})
		})
	}
}

// The real store reopens a row startup cancelled for a card that is not resumable, and no row that ended otherwise.
func TestReviewFloorReopensOnlyARowStartupCancelledPostgres(t *testing.T) {
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	database, err := db.Open(t.Context(), url, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	st := repositorystore.New(database)
	for _, tc := range []struct {
		name string
		end  func(proto.Interaction) error
		want error
	}{
		{"startup", func(proto.Interaction) error { _, _, err := st.ExpireStaleInteractions(t.Context()); return err }, nil},
		{"dismissed", func(ix proto.Interaction) error {
			return st.FinishInteraction(t.Context(), ix.ID, "cancelled", &proto.Resolution{Dismiss: true})
		}, codexq.ErrReviewFloorNotRecorded},
		{"resolved", func(ix proto.Interaction) error { return st.FinishInteraction(t.Context(), ix.ID, "resolved", nil) }, codexq.ErrReviewFloorNotRecorded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ix := settleCard("ix_"+tc.name, "codex-sess", time.Now().UTC().Truncate(time.Microsecond))
			ix.Resumable = false
			if err := st.InsertInteraction(t.Context(), ix); err != nil {
				t.Fatal(err)
			}
			if err := tc.end(ix); err != nil {
				t.Fatal(err)
			}
			before, err := st.InteractionRecord(t.Context(), ix.ID)
			if err != nil || before == nil || before.Status == "pending" {
				t.Fatalf("row = %+v, %v; want it ended", before, err)
			}
			ix.RequiresReview = true
			if err := codexq.RecordRequiresReview(t.Context(), st, ix); !errors.Is(err, tc.want) {
				t.Fatalf("RecordRequiresReview = %v, want %v", err, tc.want)
			}
			rec, err := st.InteractionRecord(t.Context(), ix.ID)
			if err != nil || rec == nil {
				t.Fatalf("row = %+v, %v", rec, err)
			}
			if reopened := rec.Status == "pending" && rec.Interaction.RequiresReview; reopened != (tc.want == nil) {
				t.Fatalf("row = %+v, want reopened=%v", rec, tc.want == nil)
			}
		})
	}
}
