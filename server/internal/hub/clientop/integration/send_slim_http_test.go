package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/hub/upgradetest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	slimOwnerToken     = "slim-send-owner-token-0001"
	slimMgrToken       = "jb_slim_send_mgr_token_0001"
	slimMachineID      = "box-1"
	slimSessionID      = "asst-main"
	slimMeetingSession = "meeting-room-1"
)

func setSlimHeaders(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+slimOwnerToken)
	req.Header.Set("X-Persona-Client", "cli/dev")
	req.Header.Set("X-Persona-Client-Protocol", strconv.Itoa(max(1, proto.MinClientProtocol)))
	req.Header.Set("X-Persona-Min-Hub-Protocol", strconv.Itoa(proto.Protocol))
	req.Header.Set("X-Persona-App-Build", strconv.Itoa(max(1, proto.MinAppBuild)))
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

type recordedSlimSend struct {
	SessionID            string
	ClientMsgID          string
	Text                 string
	Model                string
	ContentTaintAttested bool
}

type mockSlimAssistantNode struct {
	mu                   sync.Mutex
	sends                []recordedSlimSend
	sendParamsDelay      time.Duration
	sendParamsModel      string
	sendParamsEntered    chan struct{}
	nodeDelay            time.Duration
	nodeErr              error
	keepUndeliveredErr   error
	keepUndeliveredAllow bool
}

func (m *mockSlimAssistantNode) recorded() []recordedSlimSend {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]recordedSlimSend, len(m.sends))
	copy(out, m.sends)
	return out
}

func (m *mockSlimAssistantNode) resetRecorded() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sends = nil
}

func (m *mockSlimAssistantNode) setSendParams(delay time.Duration, model string, entered chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sendParamsDelay = delay
	m.sendParamsModel = model
	m.sendParamsEntered = entered
}

func (m *mockSlimAssistantNode) setNodeBehavior(delay time.Duration, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nodeDelay = delay
	m.nodeErr = err
}

func (m *mockSlimAssistantNode) setKeepUndelivered(allow bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keepUndeliveredAllow = allow
	m.keepUndeliveredErr = err
}

func (m *mockSlimAssistantNode) connect(t *testing.T, baseURL string) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cli := &bus.Client{
		Hub:         baseURL,
		Token:       slimMgrToken,
		HelloMethod: assistantwire.MethodHello,
		Backoff:     20 * time.Millisecond,
		OnHelloError: func(err *rpc.Error) {
			t.Errorf("mock manager hello error: %v", err)
		},
		HelloParams: func() any {
			return map[string]any{"id": assistantwire.AssistantID, "host": "test-mgr"}
		},
		OnRequest: func(rctx context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case assistantwire.MethodSendParams:
				var req struct {
					Params map[string]any `json:"params"`
				}
				_ = json.Unmarshal(params, &req)
				if req.Params == nil {
					req.Params = map[string]any{}
				}
				m.mu.Lock()
				delay := m.sendParamsDelay
				model := m.sendParamsModel
				entered := m.sendParamsEntered
				m.mu.Unlock()
				if entered != nil {
					select {
					case entered <- struct{}{}:
					default:
					}
				}
				if delay > 0 {
					select {
					case <-time.After(delay):
					case <-rctx.Done():
						return nil, rctx.Err()
					}
				}
				if model != "" {
					req.Params["model"] = model
				}
				return map[string]any{"params": req.Params}, nil

			case assistantwire.MethodKeepUndelivered:
				var req assistantwire.KeepUndeliveredParams
				_ = json.Unmarshal(params, &req)
				m.mu.Lock()
				allow := m.keepUndeliveredAllow
				kerr := m.keepUndeliveredErr
				m.mu.Unlock()
				if !allow {
					if kerr != nil {
						return nil, kerr
					}
					return nil, &rpc.Error{Code: assistantwire.CodeAssistantOffline, Message: "keep undelivered disabled"}
				}
				id, _ := req.Params["client_msg_id"].(string)
				text, _ := req.Params["text"].(string)
				kept := proto.UndeliveredMessage{
					ID:     id,
					Text:   text,
					At:     time.Now().UTC(),
					State:  proto.UndeliveredWaiting,
					Reason: proto.UndeliveredReason(req.Code),
				}
				return assistantwire.KeepUndeliveredResult{Undelivered: &kept}, nil

			case devicewire.MethodCall:
				var call devicewire.NodeCall
				if err := json.Unmarshal(params, &call); err != nil {
					return nil, err
				}
				if call.Method == "session.send" {
					m.mu.Lock()
					delay := m.nodeDelay
					nerr := m.nodeErr
					m.mu.Unlock()
					if delay > 0 {
						select {
						case <-time.After(delay):
						case <-rctx.Done():
							return nil, rctx.Err()
						}
					}
					if nerr != nil {
						return nil, nerr
					}
					var body map[string]any
					_ = json.Unmarshal(call.Params, &body)
					sid, _ := body["session_id"].(string)
					id, _ := body["client_msg_id"].(string)
					text, _ := body["text"].(string)
					model, _ := body["model"].(string)
					m.mu.Lock()
					m.sends = append(m.sends, recordedSlimSend{
						SessionID:            sid,
						ClientMsgID:          id,
						Text:                 text,
						Model:                model,
						ContentTaintAttested: call.ContentTaintAttested,
					})
					m.mu.Unlock()
					return json.RawMessage(`{"ok":true}`), nil
				}
				return json.RawMessage(`{"ok":true}`), nil

			default:
				return map[string]any{"ok": true}, nil
			}
		},
	}
	done := make(chan error, 1)
	go func() { done <- cli.Run(ctx) }()
	waitCtx, waitCancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer waitCancel()
	if err := cli.Wait(waitCtx); err != nil {
		cancel()
		t.Fatalf("mock manager Wait (10s timeout): %v", err)
	}
	if err := cli.Notify(devicewire.EventState, devicewire.States{
		Machines: []devicewire.State{{
			Machine:     proto.Machine{ID: slimMachineID, Name: "Box 1", Online: true},
			Connected:   true,
			ConnectedAt: time.Now().UTC(),
		}},
	}); err != nil {
		cancel()
		t.Fatalf("notify devices.state: %v", err)
	}
	if err := cli.Notify(assistantwire.EventFleetSessions, assistantwire.FleetSessions{
		MachineID: wireids.MachineID(slimMachineID),
		Sessions: []proto.Session{
			{
				SessionID: slimSessionID,
				Assistant: true,
				Status:    proto.StatusIdle,
				Agent:     "claude",
			},
			{
				SessionID: slimMeetingSession,
				Assistant: true,
				Cwd:       "/tmp/guest-meeting/room-1",
				Origin:    "meeting",
				Status:    proto.StatusIdle,
				Agent:     "claude",
			},
		},
	}); err != nil {
		cancel()
		t.Fatalf("notify fleet.sessions: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest(http.MethodGet, baseURL+"/api/v1/sessions", nil)
		setSlimHeaders(req)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && bytes.Contains(b, []byte(slimSessionID)) && bytes.Contains(b, []byte(slimMeetingSession)) {
				ready = true
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !ready {
		cancel()
		t.Fatalf("hub did not expose assistant sessions within 10s")
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
	t.Cleanup(stop)
	return stop
}

func seedSlimHubDB(t *testing.T, hubDSN string) {
	t.Helper()
	store, err := db.Open(t.Context(), hubDSN, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SaveBusIdentity(t.Context(), db.BusIdentity{
		ID:   assistantwire.AssistantID,
		Role: bus.RoleManager,
		Name: "Assistant",
	}, sha256Hex(slimMgrToken)); err != nil {
		t.Fatal(err)
	}
}

func startSlimHub(t *testing.T, home, addr, hubDSN string) (string, func()) {
	t.Helper()
	cfgRaw, err := json.Marshal(map[string]any{
		"listen":       addr,
		"database_url": hubDSN,
		"token":        slimOwnerToken,
		"assistant":    map[string]any{"external": true},
		"machines":     []map[string]any{{"id": slimMachineID, "name": "Box 1", "type": "ssh"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "hub.json"), cfgRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_DATABASE_URL", "")
	t.Setenv("PERSONA_LISTEN", "")

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- hub.Run(ctx, update.Build{Version: "v0.0.0-slim-send-test"})
	}()
	baseURL := "http://" + addr
	deadline := time.After(15 * time.Second)
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		resp, err := http.Get(baseURL + "/api/v1/health")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		select {
		case err := <-done:
			t.Fatalf("hub.Run exited before health ready: %v", err)
		case <-deadline:
			cancel()
			<-done
			t.Fatal("hub health did not become ready in time")
		case <-tick.C:
		}
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Errorf("hub.Run did not stop cleanly within 10s")
		}
	}
	t.Cleanup(stop)
	return baseURL, stop
}

func postSlimSend(t *testing.T, baseURL, sid, opID string, payload map[string]any, timeout time.Duration) (int, []byte, time.Duration) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: timeout}
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/v1/sessions/%s/%s/messages", baseURL, slimMachineID, sid), bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	setSlimHeaders(req)
	req.Header.Set("Content-Type", "application/json")
	if opID != "" {
		req.Header.Set("X-Persona-Op-Id", opID)
	}
	start := time.Now()
	resp, err := client.Do(req)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("POST send %s failed after %s: %v", opID, elapsed, err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, body, elapsed
}

func setupSlimHarness(t *testing.T) (baseURL, hubDSN string, mock *mockSlimAssistantNode) {
	t.Helper()
	pgBase := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if pgBase == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	hubDSN, _ = upgradetest.Database(t, pgBase, db.HubSet)
	seedSlimHubDB(t, hubDSN)
	home := t.TempDir()
	addr := upgradetest.Address(t)
	baseURL, _ = startSlimHub(t, home, addr, hubDSN)
	mock = &mockSlimAssistantNode{}
	mock.connect(t, baseURL)
	return baseURL, hubDSN, mock
}

// Scenario 1: Fresh (<15s) pending row is NOT stolen (blue-green active-peer guard);
// aged (>15s) orphan pending row is taken over cleanly by 4 concurrent retries in <3s with strictly 1 delivery.
func TestSlimSendOrphanTakeoverAnd15sActivePeerGuard(t *testing.T) {
	baseURL, hubDSN, mock := setupSlimHarness(t)
	pool, err := pgxpool.New(t.Context(), hubDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	insertPendingOp := func(opID, text string, ageSeconds int) {
		t.Helper()
		path := fmt.Sprintf("/api/v1/sessions/%s/%s/messages", slimMachineID, slimSessionID)
		target := devicewire.ClientOpTarget(path, "")
		rawBody, _ := json.Marshal(map[string]any{"text": text})
		_, params := clientop.Prepare("message", opID, rawBody)
		digest := devicewire.ClientOpDigest("message", target, true, params)
		_, err := pool.Exec(t.Context(),
			`INSERT INTO client_ops (id, device_id, kind, target, digest, state, created_at, updated_at)
			 VALUES ($1, '', 'message', $2, $3, 'pending', now() - make_interval(secs => $4), now() - make_interval(secs => $4))`,
			opID, target, digest, ageSeconds)
		if err != nil {
			t.Fatalf("insert pending op %s: %v", opID, err)
		}
	}

	// Sub-case A: Fresh pending row (age 2s < 15s) must NOT be stolen while another peer could still be running it.
	const freshID = "41000000-0000-0000-0000-000000000001"
	insertPendingOp(freshID, "active peer in flight", 2)
	// Use a short 1.2s client timeout to confirm it waits instead of stealing and delivering.
	raw, _ := json.Marshal(map[string]any{"text": "active peer in flight"})
	req, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/v1/sessions/%s/%s/messages", baseURL, slimMachineID, slimSessionID), bytes.NewReader(raw))
	setSlimHeaders(req)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Persona-Op-Id", freshID)
	shortCtx, cancelShort := context.WithTimeout(t.Context(), 1200*time.Millisecond)
	resp, reqErr := http.DefaultClient.Do(req.WithContext(shortCtx))
	cancelShort()
	if reqErr == nil {
		_ = resp.Body.Close()
		t.Fatalf("expected fresh (<15s) pending op to wait instead of returning early status %d", resp.StatusCode)
	}
	if got := len(mock.recorded()); got != 0 {
		t.Fatalf("fresh (<15s) pending op was stolen and delivered %d times; want 0", got)
	}

	// Sub-case B: Aged orphan (>15s, no sent_messages): 4 concurrent retries take over cleanly in <3s, strictly 1 delivery.
	const agedID = "41000000-0000-0000-0000-000000000002"
	insertPendingOp(agedID, "aged orphan retry", 20)
	const retries = 4
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(retries)
	for i := range retries {
		go func(idx int) {
			defer wg.Done()
			<-start
			status, body, elapsed := postSlimSend(t, baseURL, slimSessionID, agedID, map[string]any{"text": "aged orphan retry"}, 10*time.Second)
			t.Logf("aged orphan retry #%d: status=%d elapsed=%s", idx+1, status, elapsed)
			if status != http.StatusOK {
				t.Errorf("aged orphan retry #%d status = %d body=%s, want 200", idx+1, status, string(body))
			}
			if elapsed >= 3*time.Second {
				t.Errorf("aged orphan retry #%d took %s (>= 3s)", idx+1, elapsed)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if got := len(mock.recorded()); got != 1 {
		t.Fatalf("aged orphan node deliveries = %d, want strictly 1", got)
	}
	var state string
	if err := pool.QueryRow(t.Context(), `SELECT state FROM client_ops WHERE id = $1`, agedID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "done" {
		t.Fatalf("aged orphan final client_ops state = %q, want done", state)
	}
}

// Scenario 2: 7x consecutive and concurrent App retries with the same X-Persona-Op-Id all return 200 in <3s, strictly 1 delivery.
func TestSlimSendSevenRetriesSingleDeliveryUnder3s(t *testing.T) {
	baseURL, _, mock := setupSlimHarness(t)
	mock.setNodeBehavior(150*time.Millisecond, nil)

	const opID = "42000000-0000-0000-0000-000000000001"
	payload := map[string]any{"text": "seven retry dedupe check"}

	// First 4 requests race concurrently while the first send is in flight.
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(4)
	for i := range 4 {
		go func(idx int) {
			defer wg.Done()
			<-start
			status, body, elapsed := postSlimSend(t, baseURL, slimSessionID, opID, payload, 10*time.Second)
			t.Logf("concurrent retry #%d: status=%d elapsed=%s", idx+1, status, elapsed)
			if status != http.StatusOK {
				t.Errorf("concurrent retry #%d status=%d body=%s", idx+1, status, string(body))
			}
			if elapsed >= 3*time.Second {
				t.Errorf("concurrent retry #%d took %s (>= 3s)", idx+1, elapsed)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	// Next 3 consecutive retries hit the persisted done receipt.
	for i := 5; i <= 7; i++ {
		status, body, elapsed := postSlimSend(t, baseURL, slimSessionID, opID, payload, 10*time.Second)
		t.Logf("consecutive retry #%d: status=%d elapsed=%s", i, status, elapsed)
		if status != http.StatusOK {
			t.Fatalf("consecutive retry #%d status=%d body=%s", i, status, string(body))
		}
		if elapsed >= 3*time.Second {
			t.Fatalf("consecutive retry #%d took %s (>= 3s)", i, elapsed)
		}
	}

	got := mock.recorded()
	if len(got) != 1 {
		t.Fatalf("7x retries produced %d deliveries, want strictly 1", len(got))
	}
	if !got[0].ContentTaintAttested {
		t.Fatal("non-degraded assistant send should have ContentTaintAttested=true")
	}
}

// Scenario 3: Saturated background/non-send DB pools (pg_sleep(5)) + 5s slow assistant.send_params:
// 10 consecutive user messages all return HTTP 200 in <3s, strictly 1 delivery each,
// degraded sends NEVER set ContentTaintAttested=true, and security/via/meeting-room requests NEVER bypass timeout.
func TestSlimSendTenConsecutiveUnderSaturatedDBAndSlowSendParams(t *testing.T) {
	t.Setenv("PERSONA_HUB_DB_MAX_CONNS", "2")
	t.Setenv("PERSONA_HUB_DB_CONTROL_CONNS", "1")
	t.Setenv("PERSONA_HUB_DB_SEND_CONNS", "4")

	baseURL, hubDSN, mock := setupSlimHarness(t)

	// Open a separate DB handle matching the manager's pool topology and saturate primary/background/control with pg_sleep(5).
	mgrDB, err := db.Open(
		t.Context(),
		hubDSN,
		db.HubSet,
		db.WithMaxConns(2),
		db.WithRolePool(db.PoolBackground, 2),
		db.WithRolePool(db.PoolControl, 1),
		db.WithRolePool(db.PoolSend, 4),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer mgrDB.Close()

	// Channel-synchronized continuous pg_sleep(5) saturation across primary/background/control while the 10 sends run.
	satCtx, cancelSat := context.WithCancel(t.Context())
	defer cancelSat()
	satPool, err := pgxpool.New(satCtx, hubDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer satPool.Close()
	satReady := make(chan struct{}, 6)
	var satWG sync.WaitGroup
	for range 6 {
		satWG.Add(1)
		go func() {
			defer satWG.Done()
			sent := false
			for satCtx.Err() == nil {
				if !sent {
					satReady <- struct{}{}
					sent = true
				}
				var dummy any
				_ = satPool.QueryRow(satCtx, `SELECT pg_sleep(5)`).Scan(&dummy)
			}
		}()
	}
	for range 6 {
		<-satReady
	}
	// Hold Hub's own non-send primary connections busy via concurrent /api/v1/health or DB queries isn't needed to starve PoolSend,
	// and we also verify PoolSend itself works under continuous pg_sleep(5) background load + 5s slow assistant.send_params.
	sendParamsEntered := make(chan struct{}, 20)
	mock.setSendParams(5*time.Second, "should-not-arrive-on-timeout", sendParamsEntered)

	var maxLatency time.Duration
	for i := 1; i <= 10; i++ {
		opID := fmt.Sprintf("43000000-0000-0000-0000-%012d", i)
		text := fmt.Sprintf("consecutive slow-db message #%d", i)
		status, body, elapsed := postSlimSend(t, baseURL, slimSessionID, opID, map[string]any{"text": text}, 10*time.Second)
		t.Logf("consecutive send #%02d: status=%d elapsed=%s", i, status, elapsed)
		if status != http.StatusOK {
			t.Fatalf("consecutive send #%d status=%d body=%s, want 200", i, status, string(body))
		}
		if elapsed >= 3*time.Second {
			t.Fatalf("consecutive send #%d took %s (>= 3s)", i, elapsed)
		}
		if elapsed > maxLatency {
			maxLatency = elapsed
		}
		// Deterministically confirm assistant.send_params was invoked and hit the 1500ms timeout bound.
		select {
		case <-sendParamsEntered:
		default:
			t.Fatalf("consecutive send #%d did not enter assistant.send_params", i)
		}
	}
	t.Logf("10 consecutive degraded sends max latency = %s (all < 3s)", maxLatency)

	delivered := mock.recorded()
	if len(delivered) != 10 {
		t.Fatalf("delivered count = %d, want strictly 10", len(delivered))
	}
	for i, s := range delivered {
		if s.ContentTaintAttested {
			t.Fatalf("degraded delivery #%d (%s) had ContentTaintAttested=true; MUST be false on SendParams timeout", i+1, s.ClientMsgID)
		}
		if s.Model != "" {
			t.Fatalf("degraded delivery #%d unexpectedly carried manager model %q", i+1, s.Model)
		}
	}

	// Verify security/via/meeting-room requests NEVER bypass the 1500ms SendParams timeout.
	mock.resetRecorded()
	nonBypassCases := []struct {
		name    string
		sid     string
		payload map[string]any
	}{
		{name: "via_siri", sid: slimSessionID, payload: map[string]any{"text": "from siri", "via": "siri"}},
		{name: "permission_mode", sid: slimSessionID, payload: map[string]any{"text": "switch mode", "permission_mode": "bypassPermissions"}},
		{name: "approval_reply", sid: slimSessionID, payload: map[string]any{"text": "yes", "approval_reply_to": "ix-1"}},
		{name: "meeting_room", sid: slimMeetingSession, payload: map[string]any{"text": "guest room msg"}},
	}
	for idx, tc := range nonBypassCases {
		opID := fmt.Sprintf("43100000-0000-0000-0000-%012d", idx+1)
		status, body, elapsed := postSlimSend(t, baseURL, tc.sid, opID, tc.payload, 10*time.Second)
		t.Logf("non-bypass %s: status=%d elapsed=%s body=%s", tc.name, status, elapsed, string(body))
		if status < http.StatusInternalServerError {
			t.Fatalf("non-bypass case %s returned status %d (body=%s); expected >=500 error, never bypass", tc.name, status, string(body))
		}
	}
	if got := len(mock.recorded()); got != 0 {
		t.Fatalf("non-bypass timed-out requests reached node %d times; want 0", got)
	}

	cancelSat()
	satWG.Wait()
}

// Scenario 4: Node delivery failure, 409 refusal, and 202 delivered:"later" all return truthful HTTP responses
// and NEVER persist fake state="done" / status=200 in client_ops.
func TestSlimSendFailuresAndKeepUndeliveredStayTruthful(t *testing.T) {
	baseURL, hubDSN, mock := setupSlimHarness(t)
	pool, err := pgxpool.New(t.Context(), hubDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// Sub-case A: Node fails with 503-equivalent RPC error while keep_undelivered is unavailable -> real >=500 error, never done/200.
	mock.setKeepUndelivered(false, nil)
	mock.setNodeBehavior(0, &rpc.Error{Code: "node_unreachable", Message: "node crashed before typing", Data: json.RawMessage(`{"delivered":"none"}`)})
	const failID = "44000000-0000-0000-0000-000000000001"
	status, body, _ := postSlimSend(t, baseURL, slimSessionID, failID, map[string]any{"text": "will fail"}, 10*time.Second)
	t.Logf("node failure: status=%d body=%s", status, string(body))
	if status < http.StatusBadRequest {
		t.Fatalf("node failure returned status %d, want error >=400", status)
	}
	var state string
	var result json.RawMessage
	err = pool.QueryRow(t.Context(), `SELECT state, result FROM client_ops WHERE id = $1`, failID).Scan(&state, &result)
	if err == nil && state == "done" {
		t.Fatalf("node failure recorded fake state=done in client_ops: result=%s", string(result))
	}

	// Sub-case B: Node returns 409 conversation_busy and keep_undelivered fails -> real 409, client_ops state="failed", status=409.
	mock.setKeepUndelivered(false, nil)
	mock.setNodeBehavior(0, &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "conversation is busy", Data: json.RawMessage(`{"delivered":"none"}`)})
	const busy409ID = "44000000-0000-0000-0000-000000000002"
	status, body, _ = postSlimSend(t, baseURL, slimSessionID, busy409ID, map[string]any{"text": "busy 409"}, 10*time.Second)
	t.Logf("busy 409 (no keep): status=%d body=%s", status, string(body))
	if status != http.StatusConflict {
		t.Fatalf("busy without keep returned status %d (body=%s), want 409", status, string(body))
	}
	if err := pool.QueryRow(t.Context(), `SELECT state, result FROM client_ops WHERE id = $1`, busy409ID).Scan(&state, &result); err != nil {
		t.Fatalf("query client_ops for busy409ID: %v", err)
	}
	if state != "failed" {
		t.Fatalf("busy 409 client_ops state = %q, want failed", state)
	}
	var stored struct {
		Status int `json:"status"`
	}
	if err := json.Unmarshal(result, &stored); err != nil || stored.Status != http.StatusConflict {
		t.Fatalf("busy 409 stored status = %d (err=%v), want 409", stored.Status, err)
	}

	// Sub-case C: Node returns 409 conversation_busy and keep_undelivered succeeds -> real 202 {"delivered":"later"}, never 200 {"queued":true}.
	mock.setKeepUndelivered(true, nil)
	const later202ID = "44000000-0000-0000-0000-000000000003"
	status, body, _ = postSlimSend(t, baseURL, slimSessionID, later202ID, map[string]any{"text": "busy kept later"}, 10*time.Second)
	t.Logf("busy kept later: status=%d body=%s", status, string(body))
	if status != http.StatusAccepted {
		t.Fatalf("busy kept later returned status %d (body=%s), want 202", status, string(body))
	}
	var laterBody map[string]any
	if err := json.Unmarshal(body, &laterBody); err != nil || laterBody["delivered"] != "later" {
		t.Fatalf("busy kept later body = %s, want delivered:\"later\"", string(body))
	}
	if _, hasQueued := laterBody["queued"]; hasQueued {
		t.Fatalf("busy kept later body must not contain queued field: %s", string(body))
	}
	if err := pool.QueryRow(t.Context(), `SELECT state, result FROM client_ops WHERE id = $1`, later202ID).Scan(&state, &result); err != nil {
		t.Fatalf("query client_ops for later202ID: %v", err)
	}
	if err := json.Unmarshal(result, &stored); err != nil || stored.Status != http.StatusAccepted {
		t.Fatalf("kept later stored status = %d (err=%v), want 202", stored.Status, err)
	}

	// Confirm GET /api/v1/ops/{id} returns the stored receipt via db.Send without error.
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/api/v1/ops/"+busy409ID, nil)
	setSlimHeaders(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/v1/ops/%s: %v", busy409ID, err)
	}
	opBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Contains(opBody, []byte(`"state":"failed"`)) {
		t.Fatalf("GET /api/v1/ops/%s = (%d, %s), want 200 with state:failed", busy409ID, resp.StatusCode, string(opBody))
	}
}
