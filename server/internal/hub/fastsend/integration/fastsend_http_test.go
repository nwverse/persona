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
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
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
	testOwnerToken = "fastsend-owner-token-0001"
	testMgrToken   = "jb_fastsend_mgr_token_0001"
	testMachineID  = "box-1"
	testSessionID  = "asst-main"
)

func setClientHeaders(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+testOwnerToken)
	req.Header.Set("X-Persona-Client", "cli/dev")
	req.Header.Set("X-Persona-Client-Protocol", strconv.Itoa(max(1, proto.MinClientProtocol)))
	req.Header.Set("X-Persona-Min-Hub-Protocol", strconv.Itoa(proto.Protocol))
	req.Header.Set("X-Persona-App-Build", strconv.Itoa(max(1, proto.MinAppBuild)))
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

type recordedSend struct {
	ClientMsgID string
	Text        string
	Model       string
}

type mockAssistantNode struct {
	mu               sync.Mutex
	sends            []recordedSend
	sendParamsDelay  time.Duration
	sendParamsModel  string
	sendParamsBlocks chan struct{}
	nodeDelay        time.Duration
	nodeBlocks       chan struct{}
}

func (m *mockAssistantNode) recorded() []recordedSend {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]recordedSend, len(m.sends))
	copy(out, m.sends)
	return out
}

func (m *mockAssistantNode) setSendParams(delay time.Duration, model string, blocks chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sendParamsDelay = delay
	m.sendParamsModel = model
	m.sendParamsBlocks = blocks
}

func (m *mockAssistantNode) setNodeDelivery(delay time.Duration, blocks chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nodeDelay = delay
	m.nodeBlocks = blocks
}

func (m *mockAssistantNode) connect(t *testing.T, baseURL string) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cli := &bus.Client{
		Hub:         baseURL,
		Token:       testMgrToken,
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
				blocks := m.sendParamsBlocks
				m.mu.Unlock()
				if blocks != nil {
					select {
					case <-blocks:
					case <-rctx.Done():
						return nil, rctx.Err()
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
			case devicewire.MethodCall:
				var call devicewire.NodeCall
				if err := json.Unmarshal(params, &call); err != nil {
					return nil, err
				}
				if call.Method == "session.send" {
					m.mu.Lock()
					delay := m.nodeDelay
					blocks := m.nodeBlocks
					m.mu.Unlock()
					if blocks != nil {
						select {
						case <-blocks:
						case <-rctx.Done():
							return nil, rctx.Err()
						}
					}
					if delay > 0 {
						select {
						case <-time.After(delay):
						case <-rctx.Done():
							return nil, rctx.Err()
						}
					}
					var body map[string]any
					_ = json.Unmarshal(call.Params, &body)
					id, _ := body["client_msg_id"].(string)
					text, _ := body["text"].(string)
					model, _ := body["model"].(string)
					m.mu.Lock()
					m.sends = append(m.sends, recordedSend{ClientMsgID: id, Text: text, Model: model})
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
	// Report online machine and assistant session so Hub routes sends to our mock manager.
	if err := cli.Notify(devicewire.EventState, devicewire.States{
		Machines: []devicewire.State{{
			Machine:     proto.Machine{ID: testMachineID, Name: "Box 1", Online: true},
			Connected:   true,
			ConnectedAt: time.Now().UTC(),
		}},
	}); err != nil {
		cancel()
		t.Fatalf("notify devices.state: %v", err)
	}
	if err := cli.Notify(assistantwire.EventFleetSessions, assistantwire.FleetSessions{
		MachineID: wireids.MachineID(testMachineID),
		Sessions: []proto.Session{{
			SessionID: testSessionID,
			Assistant: true,
			Status:    proto.StatusIdle,
			Agent:     "claude",
		}},
	}); err != nil {
		cancel()
		t.Fatalf("notify fleet.sessions: %v", err)
	}
	// Wait until Hub exposes both the online machine and the assistant session.
	deadline := time.Now().Add(10 * time.Second)
	sessionReady := false
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest(http.MethodGet, baseURL+"/api/v1/sessions", nil)
		setClientHeaders(req)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && bytes.Contains(b, []byte(testSessionID)) {
				sessionReady = true
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !sessionReady {
		cancel()
		t.Fatalf("hub did not expose assistant session %s within 10s", testSessionID)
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

func seedFastSendHubDB(t *testing.T, hubDSN string) {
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
	}, sha256Hex(testMgrToken)); err != nil {
		t.Fatal(err)
	}
}

func startHubProcess(t *testing.T, home, addr, hubDSN string) (baseURL string, stop func()) {
	t.Helper()
	cfgRaw, err := json.Marshal(map[string]any{
		"listen":       addr,
		"database_url": hubDSN,
		"token":        testOwnerToken,
		"assistant":    map[string]any{"external": true},
		"machines":     []map[string]any{{"id": testMachineID, "name": "Box 1", "type": "ssh"}},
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
		done <- hub.Run(ctx, update.Build{Version: "v0.0.0-fastsend-test"})
	}()
	baseURL = "http://" + addr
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
			t.Fatalf("hub.Run exited before health became ready: %v", err)
		case <-deadline:
			cancel()
			<-done
			t.Fatal("hub health did not become ready in time")
		case <-tick.C:
		}
	}
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Fatal("hub.Run did not stop in time")
		}
	}
	t.Cleanup(stop)
	return baseURL, stop
}

func postMessage(t *testing.T, baseURL, opID, text string) (int, []byte, time.Duration) {
	t.Helper()
	payload, _ := json.Marshal(map[string]any{
		"text":          text,
		"client_msg_id": opID,
	})
	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/v1/sessions/"+testMachineID+"/"+testSessionID+"/messages", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	setClientHeaders(req)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Persona-Op-Id", opID)
	started := time.Now()
	resp, err := http.DefaultClient.Do(req)
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("POST messages(%s): %v", opID, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body, elapsed
}

func waitForDeliveries(t *testing.T, mock *mockAssistantNode, want int, timeout time.Duration) []recordedSend {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		got := mock.recorded()
		if len(got) >= want {
			return got
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d deliveries; got %d (%+v)", want, len(mock.recorded()), mock.recorded())
	return nil
}

// Scenario 1: Existing orphan pending client_ops placeholder is recognized and taken over atomically
// without waiting 10s, acks <3s, and delivers strictly once even under concurrent retries.
func TestFastSendOrphanPendingTakeoverDeliversOnceUnder3s(t *testing.T) {
	baseDSN := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if baseDSN == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	hubDSN, _ := upgradetest.Database(t, baseDSN, db.HubSet)
	seedFastSendHubDB(t, hubDSN)

	home := t.TempDir()
	addr := upgradetest.Address(t)
	baseURL, _ := startHubProcess(t, home, addr, hubDSN)

	mock := &mockAssistantNode{}
	mock.connect(t, baseURL)

	// Seed an orphan pending message row directly in Postgres (no active executor in Hub).
	const opID = "aaaa1111-1111-4111-8111-111111111111"
	const text = "recover orphan pending"
	target := devicewire.ClientOpTarget("/api/v1/sessions/"+testMachineID+"/"+testSessionID+"/messages", "")
	rawPayload, _ := json.Marshal(map[string]any{"text": text, "client_msg_id": opID})
	_, preparedParams := clientop.Prepare("message", opID, rawPayload)
	digest := devicewire.ClientOpDigest("message", target, true, preparedParams)

	store, err := db.Open(t.Context(), hubDSN, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	if _, claimed, err := store.BeginClientOp(t.Context(), db.ClientOp{
		ID: opID, DeviceID: "", Kind: "message", Target: target, Digest: digest,
	}); err != nil || !claimed {
		store.Close()
		t.Fatalf("seed orphan client_op: claimed=%v err=%v", claimed, err)
	}
	store.Close()

	// Fire 4 concurrent retries with the orphan op ID: all must return 200 {"queued":true} in <3s,
	// and the node must receive the message strictly 1 time.
	var wg sync.WaitGroup
	var okCount atomic.Int32
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, body, elapsed := postMessage(t, baseURL, opID, text)
			if status != http.StatusOK || !bytes.Contains(body, []byte(`"queued":true`)) {
				t.Errorf("orphan retry status=%d body=%s", status, body)
				return
			}
			if elapsed >= 3*time.Second {
				t.Errorf("orphan retry took %v (>= 3s)", elapsed)
				return
			}
			okCount.Add(1)
		}()
	}
	wg.Wait()
	if got := okCount.Load(); got != 4 {
		t.Fatalf("successful orphan retries = %d, want 4", got)
	}

	got := waitForDeliveries(t, mock, 1, 5*time.Second)
	time.Sleep(250 * time.Millisecond)
	if all := mock.recorded(); len(all) != 1 || all[0].ClientMsgID != opID || all[0].Text != text {
		t.Fatalf("deliveries = %+v, want strictly 1 for %s (%+v)", all, opID, got)
	}
}

// Scenario 2: Message is persisted and acked <3s while delivery is blocked; Hub process is killed
// before delivery completes, then a new Hub process starts on the same DB and delivers strictly once.
func TestFastSendProcessKillRestartRecoveryDeliversOnce(t *testing.T) {
	baseDSN := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if baseDSN == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	hubDSN, _ := upgradetest.Database(t, baseDSN, db.HubSet)
	seedFastSendHubDB(t, hubDSN)

	home := t.TempDir()
	addr := upgradetest.Address(t)
	baseURL, stopHub1 := startHubProcess(t, home, addr, hubDSN)

	mock := &mockAssistantNode{}
	block := make(chan struct{})
	mock.setSendParams(0, "", block)
	stopMgr1 := mock.connect(t, baseURL)

	const opID = "bbbb2222-2222-4222-8222-222222222222"
	const text = "survive hub crash"
	status, body, elapsed := postMessage(t, baseURL, opID, text)
	if status != http.StatusOK || !bytes.Contains(body, []byte(`"queued":true`)) {
		t.Fatalf("POST before kill: status=%d body=%s", status, body)
	}
	if elapsed >= 3*time.Second {
		t.Fatalf("POST before kill took %v (>= 3s)", elapsed)
	}
	if n := len(mock.recorded()); n != 0 {
		t.Fatalf("expected 0 deliveries before kill, got %d", n)
	}

	// Kill Hub #1 and disconnect manager while SendParams is still blocked (before ClaimSend).
	stopHub1()
	stopMgr1()

	// Unblock SendParams and boot Hub #2 against the exact same Postgres DB.
	mock.setSendParams(0, "recovered-model", nil)
	addr2 := upgradetest.Address(t)
	baseURL2, _ := startHubProcess(t, home, addr2, hubDSN)
	mock.connect(t, baseURL2)

	waitForDeliveries(t, mock, 1, 8*time.Second)
	time.Sleep(300 * time.Millisecond)
	all := mock.recorded()
	if len(all) != 1 || all[0].ClientMsgID != opID || all[0].Text != text {
		t.Fatalf("deliveries after restart = %+v, want strictly 1 for %s", all, opID)
	}
}

// Scenario 3: App retries the exact same op ID 7 times consecutively and concurrently (17:10 incident).
// Every retry acks <3s with 200 {"queued":true}, and the node receives strictly 1 delivery.
func TestFastSendSevenAppRetriesWithSameOpIDDeliversOnceUnder3s(t *testing.T) {
	baseDSN := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if baseDSN == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	hubDSN, _ := upgradetest.Database(t, baseDSN, db.HubSet)
	seedFastSendHubDB(t, hubDSN)

	home := t.TempDir()
	addr := upgradetest.Address(t)
	baseURL, _ := startHubProcess(t, home, addr, hubDSN)

	mock := &mockAssistantNode{}
	mock.setSendParams(200*time.Millisecond, "sonnet-live", nil)
	mock.connect(t, baseURL)

	const opID = "cccc3333-3333-4333-8333-333333333333"
	const text = "seven retries single delivery"

	// 4 consecutive retries + 3 concurrent retries = 7 total retries with the identical op ID.
	for i := range 4 {
		status, body, elapsed := postMessage(t, baseURL, opID, text)
		if status != http.StatusOK || !bytes.Contains(body, []byte(`"queued":true`)) {
			t.Fatalf("retry #%d: status=%d body=%s", i+1, status, body)
		}
		if elapsed >= 3*time.Second {
			t.Fatalf("retry #%d took %v (>= 3s)", i+1, elapsed)
		}
	}
	var wg sync.WaitGroup
	for i := 4; i < 7; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			status, body, elapsed := postMessage(t, baseURL, opID, text)
			if status != http.StatusOK || !bytes.Contains(body, []byte(`"queued":true`)) {
				t.Errorf("concurrent retry #%d: status=%d body=%s", n+1, status, body)
				return
			}
			if elapsed >= 3*time.Second {
				t.Errorf("concurrent retry #%d took %v (>= 3s)", n+1, elapsed)
			}
		}(i)
	}
	wg.Wait()

	waitForDeliveries(t, mock, 1, 5*time.Second)
	time.Sleep(300 * time.Millisecond)
	all := mock.recorded()
	if len(all) != 1 || all[0].ClientMsgID != opID || all[0].Text != text {
		t.Fatalf("7 retries produced %d deliveries (%+v), want strictly 1", len(all), all)
	}
}

// Scenario 4 & 5: Under simulated saturated background pool + 5s slow DB/context load,
// 10 consecutive sends all ack <3s and deliver strictly FIFO (1 time each), followed by async
// SendParams timeout degrading to the last-known cached context without blocking delivery.
func TestFastSendTenConsecutiveFIFOAndContextTimeoutFallback(t *testing.T) {
	baseDSN := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if baseDSN == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	t.Setenv("PERSONA_HUB_DB_MAX_CONNS", "2")
	t.Setenv("PERSONA_HUB_DB_CONTROL_CONNS", "1")
	t.Setenv("PERSONA_HUB_DB_SEND_CONNS", "4")

	hubDSN, _ := upgradetest.Database(t, baseDSN, db.HubSet)
	seedFastSendHubDB(t, hubDSN)

	home := t.TempDir()
	addr := upgradetest.Address(t)
	baseURL, _ := startHubProcess(t, home, addr, hubDSN)

	mock := &mockAssistantNode{}
	// First SendParams call simulates a 5s slow DB/context preparation while background pool is saturated;
	// subsequent messages run at 100ms so all 10 drain quickly in strict FIFO order.
	var firstSlow atomic.Bool
	mock.setSendParams(100*time.Millisecond, "cached-model-v1", nil)
	mock.connect(t, baseURL)

	// Open synthetic background DB load occupying 6 connections with 5s pg_sleep queries.
	bgPool, err := pgxpool.New(t.Context(), hubDSN)
	if err != nil {
		t.Fatalf("open synthetic bg load pool: %v", err)
	}
	defer bgPool.Close()
	bgCtx, bgCancel := context.WithCancel(t.Context())
	defer bgCancel()
	var bgWG sync.WaitGroup
	bgReady := make(chan struct{}, 6)
	for range 6 {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			bgReady <- struct{}{}
			_, _ = bgPool.Exec(bgCtx, `SELECT pg_sleep(5)`)
		}()
	}
	for range 6 {
		<-bgReady
	}
	// Also hold a 5s slow SendParams on message #1 before reverting to 100ms.
	if firstSlow.CompareAndSwap(false, true) {
		mock.setSendParams(5*time.Second, "cached-model-v1", nil)
	}

	// Send 10 consecutive messages under saturated background pool + 5s slow DB/context:
	// EVERY HTTP ack must stay <3s, and all 10 must arrive in strict FIFO order (strictly 1 time each).
	wantIDs := make([]string, 0, 10)
	var maxAck time.Duration
	for i := 1; i <= 10; i++ {
		opID := fmt.Sprintf("dddd4444-4444-4444-8444-%012d", i)
		wantIDs = append(wantIDs, opID)
		status, body, elapsed := postMessage(t, baseURL, opID, fmt.Sprintf("fifo-msg-%d", i))
		if elapsed > maxAck {
			maxAck = elapsed
		}
		t.Logf("HTTP fastsend #%d under 5s slow DB + bg saturation: status=%d ack=%v", i, status, elapsed)
		if status != http.StatusOK || !bytes.Contains(body, []byte(`"queued":true`)) {
			t.Fatalf("fifo #%d: status=%d body=%s", i, status, body)
		}
		if elapsed >= 3*time.Second {
			t.Fatalf("fifo #%d took %v (>= 3s)", i, elapsed)
		}
		if i == 1 {
			// After #1 is already queued and running its 5s slow SendParams, let #2..#10 prepare at 100ms.
			mock.setSendParams(100*time.Millisecond, "cached-model-v1", nil)
		}
	}
	t.Logf("HTTP 10-send batch max_ack=%v (all < 3s)", maxAck)

	got10 := waitForDeliveries(t, mock, 10, 20*time.Second)
	bgCancel()
	bgWG.Wait()
	gotIDs := make([]string, len(got10))
	for i, s := range got10 {
		gotIDs[i] = s.ClientMsgID
	}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("FIFO order mismatch:\ngot  %v\nwant %v", gotIDs, wantIDs)
	}

	// Now hang SendParams beyond the Hub's async context preparation timeout (8s):
	// HTTP must still ack <3s, and background delivery must degrade to last-known context ("cached-model-v1").
	hang := make(chan struct{})
	defer close(hang)
	mock.setSendParams(0, "should-not-arrive", hang)

	const fallbackID = "eeee5555-5555-4555-8555-555555555555"
	status, body, elapsed := postMessage(t, baseURL, fallbackID, "after-context-timeout")
	if status != http.StatusOK || !bytes.Contains(body, []byte(`"queued":true`)) {
		t.Fatalf("fallback send: status=%d body=%s", status, body)
	}
	if elapsed >= 3*time.Second {
		t.Fatalf("fallback send ack took %v (>= 3s)", elapsed)
	}

	got11 := waitForDeliveries(t, mock, 11, 15*time.Second)
	last := got11[10]
	if last.ClientMsgID != fallbackID || last.Text != "after-context-timeout" || last.Model != "cached-model-v1" {
		t.Fatalf("fallback delivery = %+v, want id=%s model=cached-model-v1", last, fallbackID)
	}
	time.Sleep(250 * time.Millisecond)
	if len(mock.recorded()) != 11 {
		t.Fatalf("unexpected duplicate delivery after fallback: total=%d", len(mock.recorded()))
	}
}
