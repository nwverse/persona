package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	skydivecore "github.com/nwverse/persona/server/internal/skydive/contract"
)

func validBatch(lease, approval int64) proto.ControlBatch {
	return proto.ControlBatch{
		ApprovalRevision: approval,
		LeaseEpoch:       lease,
		TreeRevision:     1,
		TotalTimeoutMS:   5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, ID: "ok", Role: "AXButton", Title: "Continue"},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "$ok"}},
		},
	}
}

type fakeHost struct {
	mu        sync.Mutex
	known     map[string]bool
	canonical map[string]string
	capable   bool
	calls     int
	resolved  int
	last      string
	outcome   BatchOutcome
	err       error
	block     bool
	started   chan struct{}
	unblock   chan struct{}
	cancelled atomic.Int32
}

func (f *fakeHost) ResolveMachine(machine string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolved++
	if id, ok := f.canonical[machine]; ok {
		return id, true
	}
	if f.known == nil {
		return machine, true
	}
	if f.known[machine] {
		return machine, true
	}
	return "", false
}

func (f *fakeHost) SkydiveCapable(string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.capable
}

func (f *fakeHost) Facts(string) (bool, string) { return true, "" }

func (f *fakeHost) Backend(string) (string, bool, string) { return "persona_native", false, "" }

func (f *fakeHost) Batch(ctx context.Context, machine, session, conversation, app string, batch proto.ControlBatch) ([]byte, error) {
	f.mu.Lock()
	f.calls++
	block := f.block
	started := f.started
	unblock := f.unblock
	outcome, err := f.outcome, f.err
	f.mu.Unlock()
	if block {
		close(started)
		select {
		case <-unblock:
		case <-ctx.Done():
			f.cancelled.Add(1)
			return nil, ctx.Err()
		}
	}
	if err != nil {
		return nil, err
	}
	out := proto.PersonaControlResult{
		OK: outcome.Receipt.OK, Code: string(outcome.Code), Reason: outcome.Reason, HumanEpoch: outcome.HumanEpoch,
		Accepted: outcome.Receipt.Executed, LeaseEpoch: outcome.Receipt.LeaseEpoch,
		ApprovalRevision: outcome.Receipt.ApprovalRevision, TreeRevision: outcome.Receipt.TreeRevision,
	}
	if outcome.Receipt.Steps != nil || outcome.Receipt.Halted {
		receipt := outcome.Receipt
		out.Batch = &receipt
	}
	return json.Marshal(out)
}

func TestValidateBatchProtectedAppAndSecretBoundary(t *testing.T) {
	if err := ValidateBatch("", validBatch(1, 1)); err != nil {
		t.Fatalf("valid batch refused: %v", err)
	}
	// System Settings is a protected app in the repository's protected app policy.
	err := ValidateBatch("System Settings", validBatch(1, 1))
	var se *skydivecore.Error
	if !errors.As(err, &se) || se.Code != skydivecore.CodeProtectedApp {
		t.Fatalf("protected app = %v, want protected_app", err)
	}
	secret := validBatch(1, 1)
	secret.Steps = []proto.ControlBatchStep{{Kind: proto.ControlBatchKindFind, Query: "op://vault/item/password"}}
	if err := ValidateBatch("", secret); !errors.As(err, &se) || se.Code != skydivecore.CodeSecretPlaintext {
		t.Fatalf("secret plaintext = %v, want secret_plaintext_refused", err)
	}
	bad := validBatch(1, 1)
	bad.ApprovalRevision = 0
	if err := ValidateBatch("", bad); !errors.As(err, &se) || se.Code != skydivecore.CodeBatchInvalid {
		t.Fatalf("invalid batch = %v, want batch_invalid", err)
	}
}

func TestRunBatchRequiresCapabilityAndMatchingLease(t *testing.T) {
	host := &fakeHost{capable: true, outcome: BatchOutcome{Receipt: proto.ControlBatchReceipt{OK: true, Executed: 2}}}
	svc := NewService(host)
	if _, err := svc.RunBatch(context.Background(), "mac-1", "s", "c", "", validBatch(2, 1)); err == nil {
		t.Fatal("batch without an active lease must fail closed")
	}
	if _, err := svc.SetMode("mac-1", skydivecore.ModeAutopilot, 2, 1, ""); err != nil {
		t.Fatal(err)
	}
	out, err := svc.RunBatch(context.Background(), "mac-1", "s", "c", "", validBatch(2, 1))
	if err != nil {
		t.Fatalf("RunBatch: %v", err)
	}
	if !out.Receipt.OK || host.calls != 1 {
		t.Fatalf("outcome = %+v, calls = %d", out, host.calls)
	}
	host.mu.Lock()
	host.capable = false
	host.mu.Unlock()
	if _, err := svc.RunBatch(context.Background(), "mac-1", "s", "c", "", validBatch(2, 1)); err == nil {
		t.Fatal("missing persona_skydive_v1 capability must fail closed")
	}
}

func TestEmergencyStopCancelsInFlightBatchImmediately(t *testing.T) {
	host := &fakeHost{capable: true, block: true, started: make(chan struct{}), unblock: make(chan struct{})}
	svc := NewService(host)
	if _, err := svc.SetMode("mac-1", skydivecore.ModeAutopilot, 3, 2, ""); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := svc.RunBatch(context.Background(), "mac-1", "s", "c", "", validBatch(3, 2))
		done <- err
	}()
	<-host.started
	report, stopErr := svc.EmergencyStop("mac-1", "owner stop")
	if stopErr != nil {
		t.Fatal(stopErr)
	}
	if report.Cancelled != 1 {
		t.Fatalf("cancelled = %d, want 1", report.Cancelled)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("in-flight batch must be cancelled by emergency stop")
		}
	case <-time.After(time.Second):
		t.Fatal("in-flight batch was not cancelled")
	}
	if host.cancelled.Load() != 1 {
		t.Fatalf("host saw %d cancellations", host.cancelled.Load())
	}
	st := svc.controllers["mac-1"].Snapshot()
	if st.Mode != skydivecore.ModeEmergencyStop || st.Phase != skydivecore.PhaseStopped || !st.Revoked {
		t.Fatalf("state = %+v", st)
	}
	if _, err := svc.RunBatch(context.Background(), "mac-1", "s", "c", "", validBatch(3, 2)); err == nil {
		t.Fatal("stopped controller accepted a batch")
	}
}

func TestHumanPreemptedOutcomeDowngradesAutopilot(t *testing.T) {
	host := &fakeHost{capable: true, outcome: BatchOutcome{Code: skydivecore.CodeHumanPreempted, Reason: "human input", HumanEpoch: 9}}
	svc := NewService(host)
	if _, err := svc.SetMode("mac-1", skydivecore.ModeAutopilot, 4, 2, ""); err != nil {
		t.Fatal(err)
	}
	if !svc.controllers["mac-1"].Queue("later click") {
		t.Fatal("autopilot should queue")
	}
	_, err := svc.RunBatch(context.Background(), "mac-1", "s", "c", "", validBatch(4, 2))
	var se *skydivecore.Error
	if !errors.As(err, &se) || se.Code != skydivecore.CodeHumanPreempted {
		t.Fatalf("err = %v, want human_preempted", err)
	}
	st := svc.controllers["mac-1"].Snapshot()
	if st.Mode != skydivecore.ModeCopilot || st.Phase != skydivecore.PhasePaused || !st.HumanPreempted || st.Queued != 0 || st.HumanEpoch != 9 {
		t.Fatalf("state = %+v", st)
	}
}

func TestStateReadDoesNotGrowControllersAndRejectsBadMachine(t *testing.T) {
	host := &fakeHost{capable: false, known: map[string]bool{}}
	svc := NewService(host)
	st, available, err := svc.State("unknown-machine")
	if !isMachineNotFound(err) || st.Mode != skydivecore.ModeCopilot || st.Phase != skydivecore.PhaseRunning || available {
		t.Fatalf("unknown state = %+v available=%v err=%v", st, available, err)
	}
	if _, _, _ = svc.State("unknown-machine"); len(svc.controllers) != 0 {
		t.Fatalf("read-only state created %d controller entries", len(svc.controllers))
	}
	mux := http.NewServeMux()
	RegisterRoutes(mux, svc)
	host.mu.Lock()
	host.resolved = 0
	host.mu.Unlock()
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v1/skydive/state", nil},
		{http.MethodGet, "/api/v1/skydive/state?machine=" + strings.Repeat("a", 129), nil},
		{http.MethodGet, "/api/v1/skydive/state?machine=" + url.QueryEscape("mac\x01studio"), nil},
		{http.MethodPost, "/api/v1/skydive/mode", map[string]any{"machine": "mac\tstudio", "mode": "copilot"}},
		{http.MethodPost, "/api/v1/skydive/emergency-stop", map[string]any{"machine": strings.Repeat("\u673a", 129)}},
		{http.MethodPost, "/api/v1/skydive/reset", map[string]any{"machine": ""}},
		{http.MethodPost, "/api/v1/machines/mac%01studio/skydive/batch", map[string]any{"batch": validBatch(1, 1)}},
	} {
		var buf bytes.Buffer
		if tc.body != nil {
			if err := json.NewEncoder(&buf).Encode(tc.body); err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(tc.method, tc.path, &buf)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"bad_machine"`) {
			t.Fatalf("%s %s = %d %s, want 400 bad_machine", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
	if len(svc.controllers) != 0 || host.resolved != 0 {
		t.Fatalf("rejected requests created %d controller entries or called host %d times", len(svc.controllers), host.resolved)
	}
	// Any other raw name is resolved first; unknown names are machine_not_found (404) without an allocation.
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v1/skydive/state?machine=unknown-machine", nil},
		{http.MethodGet, "/api/v1/skydive/state?machine=bad%2Fname", nil},
		{http.MethodPost, "/api/v1/skydive/mode", map[string]any{"machine": "bad machine", "mode": "copilot"}},
		{http.MethodPost, "/api/v1/skydive/emergency-stop", map[string]any{"machine": "../escape"}},
		{http.MethodPost, "/api/v1/machines/bad%2Fname/skydive/batch", map[string]any{"batch": validBatch(1, 1)}},
	} {
		var buf bytes.Buffer
		if tc.body != nil {
			if err := json.NewEncoder(&buf).Encode(tc.body); err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(tc.method, tc.path, &buf)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"code":"machine_not_found"`) {
			t.Fatalf("%s %s = %d %s, want 404 machine_not_found", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
	if len(svc.controllers) != 0 {
		t.Fatalf("unknown machines created %d controller entries", len(svc.controllers))
	}
}

func TestHTTPRoutes(t *testing.T) {
	host := &fakeHost{capable: true, outcome: BatchOutcome{Receipt: proto.ControlBatchReceipt{OK: true, Executed: 2}}}
	svc := NewService(host)
	mux := http.NewServeMux()
	RegisterRoutes(mux, svc)

	do := func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, path, &buf)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	if code, _ := do(http.MethodGet, "/api/v1/skydive/state", nil); code != http.StatusBadRequest {
		t.Fatalf("state without machine = %d", code)
	}
	code, out := do(http.MethodGet, "/api/v1/skydive/state?machine=mac-1", nil)
	if code != http.StatusOK || out["available"] != true {
		t.Fatalf("state = %d %v", code, out)
	}
	code, out = do(http.MethodPost, "/api/v1/skydive/mode", map[string]any{"machine": "mac-1", "mode": "autopilot", "lease_epoch": 5, "approval_revision": 2})
	if code != http.StatusOK {
		t.Fatalf("mode autopilot = %d %v", code, out)
	}
	code, out = do(http.MethodPost, "/api/v1/machines/mac-1/skydive/batch", map[string]any{
		"session": "s", "conversation": "c", "batch": validBatch(5, 2),
	})
	if code != http.StatusOK {
		t.Fatalf("batch = %d %v", code, out)
	}
	// Unknown "secrets" field is refused fail-closed.
	code, _ = do(http.MethodPost, "/api/v1/machines/mac-1/skydive/batch", map[string]any{
		"session": "s", "conversation": "c", "batch": validBatch(5, 2), "secrets": []any{map[string]any{"ref": "op://x"}},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("batch with secrets = %d, want 400", code)
	}
	code, out = do(http.MethodPost, "/api/v1/skydive/emergency-stop", map[string]any{"machine": "mac-1", "reason": "owner"})
	if code != http.StatusOK {
		t.Fatalf("emergency stop = %d %v", code, out)
	}
	code, out = do(http.MethodGet, "/api/v1/skydive/state?machine=mac-1", nil)
	st, _ := out["state"].(map[string]any)
	if code != http.StatusOK || st["mode"] != "emergency_stop" || st["phase"] != "stopped" {
		t.Fatalf("state after stop = %d %v", code, out)
	}
	// Batch after stop is refused fail-closed.
	code, out = do(http.MethodPost, "/api/v1/machines/mac-1/skydive/batch", map[string]any{
		"session": "s", "conversation": "c", "batch": validBatch(5, 2),
	})
	if code != http.StatusConflict || out["code"] != "skydive_stopped" {
		t.Fatalf("batch after stop = %d %v", code, out)
	}
	// Owner reset clears the emergency stop latch back to running co-pilot with a new generation and no lease.
	code, out = do(http.MethodPost, "/api/v1/skydive/reset", map[string]any{"machine": "mac-1", "reason": "owner reset"})
	if code != http.StatusOK {
		t.Fatalf("reset = %d %v", code, out)
	}
	st, _ = out["state"].(map[string]any)
	if st["mode"] != "copilot" || st["phase"] != "running" || st["generation"] != float64(1) || st["revoked_lease"] != nil {
		t.Fatalf("state after reset = %d %v", code, out)
	}
	// The old batch cannot replay after reset: co-pilot refuses it before any lease check.
	code, out = do(http.MethodPost, "/api/v1/machines/mac-1/skydive/batch", map[string]any{
		"session": "s", "conversation": "c", "batch": validBatch(5, 2),
	})
	if code != http.StatusBadRequest || out["code"] != "invalid_mode" {
		t.Fatalf("old batch after reset = %d %v", code, out)
	}
	// Autopilot requires a fresh lease, and the old lease epoch is refused.
	code, out = do(http.MethodPost, "/api/v1/skydive/mode", map[string]any{"machine": "mac-1", "mode": "autopilot"})
	if code != http.StatusBadRequest || out["code"] != "lease_required" {
		t.Fatalf("autopilot after reset without lease = %d %v", code, out)
	}
	code, out = do(http.MethodPost, "/api/v1/skydive/mode", map[string]any{"machine": "mac-1", "mode": "autopilot", "lease_epoch": 5, "approval_revision": 2})
	if code != http.StatusConflict || out["code"] != "stale_lease_epoch" {
		t.Fatalf("autopilot with old lease after reset = %d %v", code, out)
	}
	code, out = do(http.MethodPost, "/api/v1/skydive/mode", map[string]any{"machine": "mac-1", "mode": "autopilot", "lease_epoch": 6, "approval_revision": 2})
	if code != http.StatusOK {
		t.Fatalf("autopilot with new lease after reset = %d %v", code, out)
	}
	code, out = do(http.MethodPost, "/api/v1/machines/mac-1/skydive/batch", map[string]any{
		"session": "s", "conversation": "c", "batch": validBatch(5, 2),
	})
	if code != http.StatusConflict || out["code"] != "stale_lease_epoch" {
		t.Fatalf("old batch after new lease = %d %v", code, out)
	}
	if code, _ := do(http.MethodPost, "/api/v1/skydive/reset", map[string]any{}); code != http.StatusBadRequest {
		t.Fatalf("reset without machine = %d, want 400", code)
	}
}

func TestResetAfterHumanPreemptionReturnsToCopilot(t *testing.T) {
	host := &fakeHost{capable: true, outcome: BatchOutcome{Code: skydivecore.CodeHumanPreempted, Reason: "human input", HumanEpoch: 4}}
	svc := NewService(host)
	if _, err := svc.SetMode("mac-1", skydivecore.ModeAutopilot, 4, 2, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunBatch(context.Background(), "mac-1", "s", "c", "", validBatch(4, 2)); err == nil {
		t.Fatal("human preemption must refuse the batch")
	}
	st, resetErr := svc.Reset("mac-1")
	if resetErr != nil {
		t.Fatal(resetErr)
	}
	if st.Mode != skydivecore.ModeCopilot || st.Phase != skydivecore.PhaseRunning || st.HumanPreempted || st.Revoked || st.Generation != 1 || st.HumanEpoch != 4 {
		t.Fatalf("reset state = %+v", st)
	}
	if err := svc.AuthorizeBatch("mac-1", validBatch(4, 2)); err == nil {
		t.Fatal("old batch bindings must be stale after reset")
	}
}

func TestUnknownMachineIDsNeverAllocateControllers(t *testing.T) {
	host := &fakeHost{capable: true, known: map[string]bool{"known-machine": true}, canonical: map[string]string{"Known Alias": "known-machine"}}
	svc := NewService(host)
	const workers = 8
	const each = 32
	var wg sync.WaitGroup
	errs := make(chan string, workers*each)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				id := "unknown-machine-" + strings.Repeat("x", i%8) + "-" + string(rune('a'+i%26)) + "-" + strconv.Itoa(i)
				if _, _, err := svc.State(id); !isMachineNotFound(err) {
					errs <- "State(" + id + ") = " + errString(err)
					return
				}
				if _, err := svc.SetMode(id, skydivecore.ModeCopilot, 0, 0, ""); !isMachineNotFound(err) {
					errs <- "SetMode(" + id + ") = " + errString(err)
					return
				}
				if _, err := svc.EmergencyStop(id, "owner"); !isMachineNotFound(err) {
					errs <- "EmergencyStop(" + id + ") = " + errString(err)
					return
				}
				if _, err := svc.HumanPreempted(id, int64(i+1)); !isMachineNotFound(err) {
					errs <- "HumanPreempted(" + id + ") = " + errString(err)
					return
				}
				if _, err := svc.Reset(id); !isMachineNotFound(err) {
					errs <- "Reset(" + id + ") = " + errString(err)
					return
				}
				if err := svc.AuthorizeBatch(id, validBatch(1, 1)); !isMachineNotFound(err) {
					errs <- "AuthorizeBatch(" + id + ") = " + errString(err)
					return
				}
				if _, err := svc.RegisterInFlight(id, func() {}); !isMachineNotFound(err) {
					errs <- "RegisterInFlight(" + id + ") = " + errString(err)
					return
				}
				if _, err := svc.RunBatch(context.Background(), id, "s", "c", "", validBatch(1, 1)); !isMachineNotFound(err) {
					errs <- "RunBatch(" + id + ") = " + errString(err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}
	svc.mu.Lock()
	got := len(svc.controllers)
	svc.mu.Unlock()
	if got != 0 {
		t.Fatalf("unknown machine ids allocated %d controller entries", got)
	}
	// A known alias is canonicalized: one controller under the canonical id only.
	if _, err := svc.SetMode("Known Alias", skydivecore.ModeCopilot, 0, 0, ""); err != nil {
		t.Fatalf("known alias SetMode: %v", err)
	}
	svc.mu.Lock()
	_, canonical := svc.controllers["known-machine"]
	_, alias := svc.controllers["Known Alias"]
	n := len(svc.controllers)
	svc.mu.Unlock()
	if !canonical || alias || n != 1 {
		t.Fatalf("alias allocation: canonical=%v alias=%v entries=%d", canonical, alias, n)
	}
}

func TestHTTPResolvesDisplayNamesAcrossRoutes(t *testing.T) {
	host := &fakeHost{
		capable:   true,
		known:     map[string]bool{"mac-1": true},
		canonical: map[string]string{"Mac Studio": "mac-1", "MacBook M5 Pro": "mac-1"},
		outcome:   BatchOutcome{Receipt: proto.ControlBatchReceipt{OK: true, Executed: 1}},
	}
	svc := NewService(host)
	mux := http.NewServeMux()
	RegisterRoutes(mux, svc)
	do := func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, path, &buf)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	statePath := "/api/v1/skydive/state?" + url.Values{"machine": {"Mac Studio"}}.Encode()
	if code, out := do(http.MethodGet, statePath, nil); code != http.StatusOK || out["available"] != true {
		t.Fatalf("state Mac Studio = %d %v", code, out)
	}
	if code, out := do(http.MethodPost, "/api/v1/skydive/mode", map[string]any{"machine": "Mac Studio", "mode": "autopilot", "lease_epoch": 5, "approval_revision": 2}); code != http.StatusOK {
		t.Fatalf("mode Mac Studio = %d %v", code, out)
	}
	if code, out := do(http.MethodPost, "/api/v1/machines/Mac%20Studio/skydive/batch", map[string]any{
		"session": "s", "conversation": "c", "batch": validBatch(5, 2),
	}); code != http.StatusOK {
		t.Fatalf("batch Mac Studio = %d %v", code, out)
	}
	if code, out := do(http.MethodPost, "/api/v1/skydive/emergency-stop", map[string]any{"machine": "MacBook M5 Pro", "reason": "owner"}); code != http.StatusOK {
		t.Fatalf("stop MacBook M5 Pro = %d %v", code, out)
	}
	if code, out := do(http.MethodPost, "/api/v1/skydive/reset", map[string]any{"machine": "Mac Studio"}); code != http.StatusOK {
		t.Fatalf("reset Mac Studio = %d %v", code, out)
	}
	if code, out := do(http.MethodPost, "/api/v1/skydive/mode", map[string]any{"machine": "MacBook M5 Pro", "mode": "autopilot", "lease_epoch": 6, "approval_revision": 2}); code != http.StatusOK {
		t.Fatalf("mode MacBook M5 Pro = %d %v", code, out)
	}
	if code, out := do(http.MethodPost, "/api/v1/machines/MacBook%20M5%20Pro/skydive/batch", map[string]any{
		"session": "s", "conversation": "c", "batch": validBatch(6, 2),
	}); code != http.StatusOK {
		t.Fatalf("batch MacBook M5 Pro = %d %v", code, out)
	}
	svc.mu.Lock()
	_, canonical := svc.controllers["mac-1"]
	n := len(svc.controllers)
	svc.mu.Unlock()
	if !canonical || n != 1 {
		t.Fatalf("display names allocated canonical=%v entries=%d", canonical, n)
	}
}

func TestResolveMachineRejectsInvalidCanonicalIDWithoutAllocation(t *testing.T) {
	host := &fakeHost{capable: true, canonical: map[string]string{"Bad Display": "../escape", "Control": "mac\x01"}}
	svc := NewService(host)
	checks := []struct {
		name string
		call func() error
	}{
		{"State", func() error { _, _, err := svc.State("Bad Display"); return err }},
		{"SetMode", func() error { _, err := svc.SetMode("Control", skydivecore.ModeCopilot, 0, 0, ""); return err }},
		{"EmergencyStop", func() error { _, err := svc.EmergencyStop("Bad Display", "owner"); return err }},
		{"HumanPreempted", func() error { _, err := svc.HumanPreempted("Bad Display", 3); return err }},
		{"Reset", func() error { _, err := svc.Reset("Bad Display"); return err }},
		{"RegisterInFlight", func() error { _, err := svc.RegisterInFlight("Control", func() {}); return err }},
		{"AuthorizeBatch", func() error { return svc.AuthorizeBatch("Bad Display", validBatch(1, 1)) }},
		{"RunBatch", func() error {
			_, err := svc.RunBatch(context.Background(), "Control", "s", "c", "", validBatch(1, 1))
			return err
		}},
	}
	for _, tc := range checks {
		if err := tc.call(); !isMachineNotFound(err) {
			t.Fatalf("%s invalid canonical = %v, want machine_not_found", tc.name, err)
		}
	}
	svc.mu.Lock()
	n := len(svc.controllers)
	svc.mu.Unlock()
	if n != 0 {
		t.Fatalf("invalid canonical id allocated %d controller entries", n)
	}
}

func TestObserveComputerStatusPreemptsOnNewerHumanEpoch(t *testing.T) {
	host := &fakeHost{capable: true, known: map[string]bool{"mac-1": true}, canonical: map[string]string{"MacBook": "mac-1"}}
	svc := NewService(host)
	if _, err := svc.SetMode("MacBook", skydivecore.ModeAutopilot, 7, 2, ""); err != nil {
		t.Fatal(err)
	}
	svc.ObserveComputerStatus("MacBook", nil, &proto.Computer{PersonaControl: &proto.PersonaControlStatus{HumanEpoch: 9}})
	st, _, err := svc.State("MacBook")
	if err != nil || st.Mode != skydivecore.ModeCopilot || st.Phase != skydivecore.PhasePaused || !st.HumanPreempted || st.HumanEpoch != 9 {
		t.Fatalf("state after observed epoch = %+v err=%v", st, err)
	}
	eg, ok := svc.controllers["mac-1"]
	if !ok {
		t.Fatal("observed machine has no controller")
	}
	before := eg.Snapshot()
	svc.ObserveComputerStatus("MacBook", &proto.Computer{PersonaControl: &proto.PersonaControlStatus{HumanEpoch: 9}}, &proto.Computer{PersonaControl: &proto.PersonaControlStatus{HumanEpoch: 9}})
	svc.ObserveComputerStatus("Unknown", nil, &proto.Computer{PersonaControl: &proto.PersonaControlStatus{HumanEpoch: 12}})
	if after := eg.Snapshot(); after != before {
		t.Fatalf("non-advancing or unknown status changed state: before=%+v after=%+v", before, after)
	}
}

func errString(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}

func isMachineNotFound(err error) bool {
	var se *skydivecore.Error
	return errors.As(err, &se) && se.Code == skydivecore.CodeMachineNotFound
}

func TestSetModeRenewsLeaseBindingWithoutRegression(t *testing.T) {
	host := &fakeHost{capable: true}
	svc := NewService(host)
	if _, err := svc.SetMode("mac-1", skydivecore.ModeAutopilot, 5, 2, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetMode("mac-1", skydivecore.ModeAutopilot, 5, 3, ""); err != nil {
		t.Fatalf("same-lease approval renewal refused: %v", err)
	}
	if st := svc.controllers["mac-1"].Snapshot(); st.Mode != skydivecore.ModeAutopilot || st.LeaseEpoch != 5 || st.ApprovalRevision != 3 {
		t.Fatalf("state after approval renewal = %+v", st)
	}
	if err := svc.AuthorizeBatch("mac-1", validBatch(5, 3)); err != nil {
		t.Fatalf("renewed approval refused: %v", err)
	}
	var se *skydivecore.Error
	if err := svc.AuthorizeBatch("mac-1", validBatch(5, 2)); !errors.As(err, &se) || se.Code != skydivecore.CodeStaleApproval {
		t.Fatalf("old approval authorized: %v", err)
	}
	if _, err := svc.SetMode("mac-1", skydivecore.ModeAutopilot, 5, 2, ""); !errors.As(err, &se) || se.Code != skydivecore.CodeStaleApproval {
		t.Fatalf("stale approval renewal = %v, want stale_approval_revision", err)
	}
	if st := svc.controllers["mac-1"].Snapshot(); st.LeaseEpoch != 5 || st.ApprovalRevision != 3 {
		t.Fatalf("stale approval regressed state = %+v", st)
	}
	if _, err := svc.SetMode("mac-1", skydivecore.ModeAutopilot, 6, 1, ""); err != nil {
		t.Fatalf("newer lease refused: %v", err)
	}
	if _, err := svc.SetMode("mac-1", skydivecore.ModeAutopilot, 5, 9, ""); !errors.As(err, &se) || se.Code != skydivecore.CodeStaleLease {
		t.Fatalf("stale lease renewal = %v, want stale_lease_epoch", err)
	}
	if st := svc.controllers["mac-1"].Snapshot(); st.LeaseEpoch != 6 || st.ApprovalRevision != 1 {
		t.Fatalf("stale lease regressed state = %+v", st)
	}
}
