package nodecua

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// batchFakeHelper is a configurable control helper over net.Pipe: it serves a semantic tree and can refuse selected
// tree or act calls by stable code. blockActRemaining counts act calls that hang until the client closes the
// connection (the node's step deadline), modeling an unresponsive helper.
type batchFakeHelper struct {
	mu                   sync.Mutex
	seen                 []proto.PersonaControlRequest
	tree                 *proto.PersonaControlTree
	treeCode             string
	screen               *proto.PersonaControlScreen
	screenSeq            []*proto.PersonaControlScreen
	actCodes             []string
	actCalls             int
	blockActRemaining    int
	blockScreenRemaining int
	screenImage          []byte
}

func (h *batchFakeHelper) serve(conn net.Conn) {
	_ = json.NewEncoder(conn).Encode(controlHello{Type: "hello", ProtocolVersion: controlProtocolVersion, Accessibility: "granted"})
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var req controlWireRequest
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			return
		}
		h.mu.Lock()
		h.seen = append(h.seen, req.PersonaControlRequest)
		result := proto.PersonaControlResult{OK: true, Op: req.Op}
		imageB64 := ""
		switch req.Op {
		case "open_lease":
			if req.MinEpoch > 0 {
				result.LeaseEpoch = req.MinEpoch
			} else {
				result.LeaseEpoch = 1
			}
		case "screen":
			if h.blockScreenRemaining > 0 {
				h.blockScreenRemaining--
				h.mu.Unlock()
				closed := make(chan struct{})
				go func() {
					buf := make([]byte, 1)
					_, _ = conn.Read(buf)
					close(closed)
				}()
				select {
				case <-closed:
				case <-time.After(30 * time.Second):
				}
				return
			}
			switch {
			case len(h.screenSeq) > 0:
				result.Screen = h.screenSeq[0]
				h.screenSeq = h.screenSeq[1:]
			case h.screen != nil:
				result.Screen = h.screen
			default:
				result.Screen = &proto.PersonaControlScreen{Apps: []proto.PersonaControlScreenApp{}, Windows: []proto.PersonaControlScreenWindow{}}
			}
			if req.Capture && len(h.screenImage) > 0 {
				imageB64 = base64.StdEncoding.EncodeToString(h.screenImage)
			}
		case "tree":
			if h.treeCode != "" {
				result.OK = false
				result.Code = h.treeCode
				result.Reason = "helper tree refusal"
			} else {
				result.Tree = h.tree
			}
		case "act":
			h.actCalls++
			code := ""
			if len(h.actCodes) > 0 {
				code = h.actCodes[0]
				h.actCodes = h.actCodes[1:]
			}
			if code == "" && h.blockActRemaining > 0 {
				h.blockActRemaining--
				h.mu.Unlock()
				// Hold the response until the node deadline closes the connection; the watcher read detects that
				// close without consuming another request (the scanner is blocked on the same pipe read).
				closed := make(chan struct{})
				go func() {
					buf := make([]byte, 1)
					_, _ = conn.Read(buf)
					close(closed)
				}()
				select {
				case <-closed:
				case <-time.After(30 * time.Second):
				}
				return
			}
			if code != "" {
				result.OK = false
				result.Code = code
				result.Reason = "helper act refusal"
			}
		}
		h.mu.Unlock()
		_ = json.NewEncoder(conn).Encode(controlWireResponse{Type: "result", ID: req.ID, ImageB64: imageB64, PersonaControlResult: result})
	}
}

func batchTestTree() *proto.PersonaControlTree {
	return &proto.PersonaControlTree{
		App: "TextEdit", PID: 42, WindowID: 4242, Revision: 7, RootRef: "e:1",
		Elements: []proto.PersonaControlElement{
			{Ref: "e:1", Role: "AXButton", Title: "Save", Enabled: true},
			{Ref: "e:2", Role: "AXTextField", Title: "Name", Enabled: true, Focused: true},
		},
	}
}

func newBatchTestService(t *testing.T, h *batchFakeHelper) *controlService {
	t.Helper()
	old := currentControlDialer()
	SetControlDialer(controlDialerFunc(func(context.Context) (net.Conn, error) {
		server, client := net.Pipe()
		go h.serve(server)
		return client, nil
	}))
	t.Cleanup(func() { SetControlDialer(old) })
	svc := newControlService()
	svc.protectedTarget = func(string, int, int) bool { return false }
	return svc
}

func openBatchLease(t *testing.T, svc *controlService, app string, approval int64) {
	t.Helper()
	lease, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "open_lease", Session: "s", App: app, ApprovalRevision: approval,
	})
	if err != nil || !lease.OK {
		t.Fatalf("open_lease = %+v err=%v", lease, err)
	}
	tree, err := svc.Control(context.Background(), proto.PersonaControlRequest{Op: "tree", Session: "s", App: app})
	if err != nil || !tree.OK || tree.Tree == nil {
		t.Fatalf("tree = %+v err=%v", tree, err)
	}
}

func TestControlBatchTypedStepsAndReceipt(t *testing.T) {
	h := &batchFakeHelper{tree: batchTestTree()}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)

	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, ID: "save", Query: "Save", Role: "AXButton", TimeoutMS: 1000},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "$save"}},
			{Kind: proto.ControlBatchKindWait, Condition: "element_exists", Ref: "$save", TimeoutMS: 1000},
			{Kind: proto.ControlBatchKindAssert, Assertion: "title_equals", Expected: "Save", Ref: "e:1"},
			{Kind: proto.ControlBatchKindRecover, TimeoutMS: 500, Fallback: &proto.ControlBatchStep{
				Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "press", Key: "escape"},
			}},
		},
	}
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7,
	})
	if err != nil || !res.OK || res.Batch == nil {
		t.Fatalf("batch = %+v err=%v", res, err)
	}
	r := res.Batch
	if !r.OK || r.Halted || r.Executed != 4 || len(r.Steps) != 5 {
		t.Fatalf("receipt = %+v", r)
	}
	wantStatus := []proto.ControlBatchStepStatus{
		proto.ControlBatchStatusOK, proto.ControlBatchStatusOK, proto.ControlBatchStatusOK,
		proto.ControlBatchStatusOK, proto.ControlBatchStatusSkipped,
	}
	for i, step := range r.Steps {
		if step.Index != i || step.Status != wantStatus[i] {
			t.Fatalf("step %d = %+v, want status %s", i, step, wantStatus[i])
		}
		if step.LeaseEpoch != 1 || step.TreeRevision != 7 {
			t.Fatalf("step %d missing revision binding: %+v", i, step)
		}
	}
	if r.Steps[0].ResolvedRef != "e:1" || r.Steps[4].Code != "recover_not_needed" {
		t.Fatalf("find/recover receipts = %+v %+v", r.Steps[0], r.Steps[4])
	}
	if r.ApprovalRevision != 1 || r.LeaseEpoch != 1 || r.TreeRevision != 7 {
		t.Fatalf("receipt revisions = %+v", r)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.actCalls != 1 {
		t.Fatalf("act calls = %d, want 1", h.actCalls)
	}
	for _, seen := range h.seen {
		if seen.Op == "act" && (seen.Action == nil || seen.Action.Ref != "e:1") {
			t.Fatalf("bound find ref not applied to act: %+v", seen.Action)
		}
	}
}

func TestControlBatchRecoverRunsOnceOnFailure(t *testing.T) {
	h := &batchFakeHelper{tree: batchTestTree(), actCodes: []string{"element_unavailable"}}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)

	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
			{Kind: proto.ControlBatchKindRecover, TimeoutMS: 500, Fallback: &proto.ControlBatchStep{
				Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "press", Key: "escape"},
			}},
		},
	}
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
	})
	if err != nil || !res.OK || res.Batch == nil {
		t.Fatalf("batch with recover = %+v err=%v", res, err)
	}
	if res.Batch.Executed != 2 || len(res.Batch.Steps) != 2 {
		t.Fatalf("receipt = %+v", res.Batch)
	}
	if res.Batch.Steps[0].Status != "failed" || res.Batch.Steps[0].Code != "element_unavailable" {
		t.Fatalf("failed step = %+v", res.Batch.Steps[0])
	}
	if res.Batch.Steps[1].Status != "ok" || !res.Batch.Steps[1].RecoverUsed {
		t.Fatalf("recover step = %+v", res.Batch.Steps[1])
	}
}

func TestControlBatchRecoverTimeoutBoundsFallback(t *testing.T) {
	// The batch budget is deliberately large: a fallback that omits its own timeout must be cut off by the recover
	// step's timeout_ms, not allowed to consume the whole remaining batch budget.
	cases := []struct {
		name              string
		recoverTimeoutMS  int
		fallbackTimeoutMS int
		wantUpperMS       int64
	}{
		{name: "recover timeout caps an unset fallback timeout", recoverTimeoutMS: 300, fallbackTimeoutMS: 0, wantUpperMS: 2500},
		{name: "explicit shorter fallback timeout wins", recoverTimeoutMS: 1000, fallbackTimeoutMS: 150, wantUpperMS: 1500},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &batchFakeHelper{
				tree:              batchTestTree(),
				actCodes:          []string{"element_unavailable"},
				blockActRemaining: 1,
			}
			svc := newBatchTestService(t, h)
			openBatchLease(t, svc, "TextEdit", 1)

			fallback := proto.ControlBatchStep{
				Kind:   proto.ControlBatchKindAct,
				Action: &proto.PersonaControlAction{Op: "press", Key: "escape"},
			}
			if tc.fallbackTimeoutMS > 0 {
				fallback.TimeoutMS = tc.fallbackTimeoutMS
			}
			batch := proto.ControlBatch{
				ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 10000,
				Steps: []proto.ControlBatchStep{
					{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
					{Kind: proto.ControlBatchKindRecover, TimeoutMS: tc.recoverTimeoutMS, Fallback: &fallback},
				},
			}
			start := time.Now()
			res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
				Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
			})
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("transport error: %v", err)
			}
			if res == nil || res.OK || res.Code != controlCodeTimeout || res.Batch == nil || !res.Batch.Halted {
				t.Fatalf("batch = %+v, want halted %s", res, controlCodeTimeout)
			}
			if len(res.Batch.Steps) != 2 {
				t.Fatalf("receipt = %+v", res.Batch)
			}
			failed := res.Batch.Steps[0]
			recover := res.Batch.Steps[1]
			if failed.Status != proto.ControlBatchStatusFailed || failed.Code != "element_unavailable" {
				t.Fatalf("trigger step = %+v", failed)
			}
			if recover.Kind != proto.ControlBatchKindRecover ||
				recover.Status != proto.ControlBatchStatusFailed ||
				recover.Code != controlCodeTimeout || !recover.RecoverUsed {
				t.Fatalf("recover receipt = %+v, want failed timeout with recover_used", recover)
			}
			if recover.ElapsedMS <= 0 || recover.ElapsedMS > tc.wantUpperMS {
				t.Fatalf("recover elapsed %dms exceeds the bound %dms (batch budget 10000ms): %+v",
					recover.ElapsedMS, tc.wantUpperMS, recover)
			}
			if elapsed > time.Duration(tc.wantUpperMS)*time.Millisecond {
				t.Fatalf("batch elapsed %s exceeds the recover bound %dms; the fallback waited for the batch budget",
					elapsed, tc.wantUpperMS)
			}
		})
	}
}

func TestControlBatchHaltsFailClosedOnHumanPreemption(t *testing.T) {
	h := &batchFakeHelper{tree: batchTestTree(), actCodes: []string{"", "human_preempted"}}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)

	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:2"}},
			{Kind: proto.ControlBatchKindAssert, Assertion: "exists", Ref: "e:1"},
		},
	}
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
	})
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if res.OK || res.Code != controlCodeHumanPreempted || res.Batch == nil || !res.Batch.Halted {
		t.Fatalf("preempted batch = %+v", res)
	}
	if res.Batch.Steps[0].Status != "ok" || res.Batch.Steps[1].Status != "failed" ||
		res.Batch.Steps[1].Code != controlCodeHumanPreempted || res.Batch.Steps[2].Status != "skipped" {
		t.Fatalf("receipt steps = %+v", res.Batch.Steps)
	}
	if mods, buttons := svc.arbiter.Held(); len(mods) != 0 || len(buttons) != 0 {
		t.Fatalf("held after preempt: %v %v", mods, buttons)
	}

	// A batch started after a local human preemption is refused before any step with a receipt.
	openBatchLease(t, svc, "TextEdit", 1)
	if _, err := svc.Control(context.Background(), proto.PersonaControlRequest{Op: "preempt"}); err != nil {
		t.Fatal(err)
	}
	_, leaseEpoch, _, _, _ := svc.arbiter.Status()
	batch2 := batch
	batch2.LeaseEpoch = leaseEpoch + 1
	res2, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res2.OK || res2.Batch == nil || !res2.Batch.Halted || res2.Batch.Code != controlCodeHumanPreempted {
		t.Fatalf("stale batch = %+v", res2)
	}
	if len(res2.Batch.Steps) != len(batch2.Steps) || res2.Batch.Steps[0].Status != "failed" ||
		res2.Batch.Steps[1].Status != "skipped" {
		t.Fatalf("stale batch receipts = %+v", res2.Batch.Steps)
	}
}

func TestControlBatchHaltsOnProtectedApp(t *testing.T) {
	old := currentControlDialer()
	SetControlDialer(nil)
	t.Cleanup(func() { SetControlDialer(old) })

	svc := newControlService()
	svc.protectedTarget = func(string, int, int) bool { return true }
	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, Ref: "e:1"},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
		},
	}
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", App: "System Settings", Batch: &batch,
	})
	if err != nil || res.OK || res.Code != controlCodeProtected {
		t.Fatalf("protected batch = %+v err=%v", res, err)
	}
	if res.Batch == nil || !res.Batch.Halted || res.Batch.Steps[0].Code != controlCodeProtected ||
		res.Batch.Steps[1].Status != "skipped" {
		t.Fatalf("protected receipt = %+v", res.Batch)
	}

	// A pid-only target with no resolver is fail-closed, and a resolved protected pid is refused.
	svc2 := newControlService()
	svc2.protectedTarget = func(app string, _, _ int) bool { return app == "System Settings" }
	svc2.resolveAppByPID = nil
	res2, err := svc2.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", PID: 4242, Batch: &batch,
	})
	if err != nil || res2.OK || res2.Code != controlCodeProtected {
		t.Fatalf("unresolved pid batch = %+v err=%v", res2, err)
	}
	svc2.resolveAppByPID = func(int) (string, string) { return "System Settings", "com.apple.systempreferences" }
	res3, err := svc2.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", PID: 4242, Batch: &batch,
	})
	if err != nil || res3.OK || res3.Code != controlCodeProtected {
		t.Fatalf("resolved protected pid batch = %+v err=%v", res3, err)
	}
}

func TestControlBatchBindsRevisions(t *testing.T) {
	h := &batchFakeHelper{tree: batchTestTree()}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)

	base := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{{Kind: proto.ControlBatchKindAssert, Assertion: "exists", Ref: "e:1"}},
	}
	cases := []struct {
		name    string
		mutate  func(*proto.PersonaControlRequest, *proto.ControlBatch)
		wantErr string
	}{
		{"envelope approval mismatch", func(r *proto.PersonaControlRequest, b *proto.ControlBatch) {
			r.ApprovalRevision = 2
		}, controlCodeApprovalStale},
		{"envelope lease mismatch", func(r *proto.PersonaControlRequest, b *proto.ControlBatch) {
			r.LeaseEpoch = 9
		}, controlCodeStaleEpoch},
		{"envelope tree mismatch", func(r *proto.PersonaControlRequest, b *proto.ControlBatch) {
			r.TreeRevision = 99
		}, controlCodeTreeStale},
		{"live tree mismatch", func(r *proto.PersonaControlRequest, b *proto.ControlBatch) {
			b.TreeRevision = 8
		}, controlCodeTreeStale},
		{"invalid batch", func(r *proto.PersonaControlRequest, b *proto.ControlBatch) {
			b.Steps = nil
		}, controlCodeInvalidRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := base
			req := proto.PersonaControlRequest{Op: "batch", Session: "s", App: "TextEdit", Batch: &b}
			tc.mutate(&req, &b)
			res, err := svc.Control(context.Background(), req)
			if err != nil || res.OK || res.Code != tc.wantErr {
				t.Fatalf("batch = %+v err=%v, want code %s", res, err, tc.wantErr)
			}
		})
	}
}

func TestControlBatchPreservesAmbiguousTarget(t *testing.T) {
	tree := batchTestTree()
	tree.Elements = append(tree.Elements, proto.PersonaControlElement{Ref: "e:3", Role: "AXButton", Title: "Save", Enabled: true})
	h := &batchFakeHelper{tree: tree}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)

	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, Role: "AXButton", Title: "Save"},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
		},
	}
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || res.Code != "ambiguous_target" || res.Batch == nil || !res.Batch.Halted {
		t.Fatalf("ambiguous batch = %+v", res)
	}
	if res.Batch.Steps[0].Code != "ambiguous_target" || res.Batch.Steps[1].Status != "skipped" {
		t.Fatalf("ambiguous receipts = %+v", res.Batch.Steps)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.actCalls != 0 {
		t.Fatalf("ambiguous target ran an act: %d", h.actCalls)
	}

	// A helper-level ambiguous_target refusal on tree is preserved and never wrapped as a successful tree.
	h2 := &batchFakeHelper{tree: batchTestTree(), treeCode: "ambiguous_target"}
	svc2 := newBatchTestService(t, h2)
	openBatchLeaseExpectFailure := func() {
		t.Helper()
		if lease, err := svc2.Control(context.Background(), proto.PersonaControlRequest{
			Op: "open_lease", Session: "s", App: "TextEdit", ApprovalRevision: 1,
		}); err != nil || !lease.OK {
			t.Fatalf("lease = %+v err=%v", lease, err)
		}
	}
	openBatchLeaseExpectFailure()
	res2, err := svc2.Control(context.Background(), proto.PersonaControlRequest{Op: "tree", App: "TextEdit"})
	if err != nil || res2.OK || res2.Code != "ambiguous_target" || res2.Tree != nil {
		t.Fatalf("helper ambiguous tree = %+v err=%v", res2, err)
	}
}

func TestControlBatchCandidateGovernanceWrapper(t *testing.T) {
	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
		},
	}
	candidate := proto.NewControlBatchCandidate(batch, "System Settings", "trace-1")
	if err := ValidateControlBatchCandidate(candidate); err == nil || !strings.Contains(err.Error(), "protected app") {
		t.Fatalf("protected candidate = %v", err)
	}
	clean := proto.NewControlBatchCandidate(batch, "TextEdit", "trace-2")
	if err := ValidateControlBatchCandidate(clean); err != nil {
		t.Fatalf("clean candidate: %v", err)
	}
	if _, err := PromoteControlBatchCandidate(clean, "", 1); err == nil {
		t.Fatal("promotion without approver succeeded")
	}
	promoted, err := PromoteControlBatchCandidate(clean, "owner", 4)
	if err != nil || promoted.Approval != proto.ControlBatchApprovalApproved || promoted.OwnerApprovalRevision != 4 {
		t.Fatalf("promotion = %+v err=%v", promoted, err)
	}
}

func TestControlBatchFindFillByIDConsumesSecretOnce(t *testing.T) {
	oldTaker := fillTaker
	ticket := "batch-fill-ticket-1"
	used := 0
	fillTaker = func(got string) [][]byte {
		if got != ticket || used > 0 {
			return nil
		}
		used++
		return [][]byte{[]byte("s3cret")}
	}
	t.Cleanup(func() { fillTaker = oldTaker })

	h := &batchFakeHelper{tree: batchTestTree()}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)
	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, ID: "pw", Query: "Name", Role: "AXTextField", TimeoutMS: 1000},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "fill", Ref: "$pw", FillMode: proto.ControlFillModeSecret}},
		},
	}
	req := proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7,
	}
	sec := &proto.ComputerSecretFill{
		Ticket: ticket, App: "com.apple.TextEdit",
		Items: []proto.BrowserSecretItem{{Ref: "$pw", Kind: proto.SecretKindConcealed}},
	}
	res, err := svc.ControlWithSecrets(context.Background(), req, sec)
	if err != nil || !res.OK || res.Batch == nil || !res.Batch.OK || res.Batch.Executed != 2 {
		t.Fatalf("find -> fill($id) = %+v err=%v", res, err)
	}
	if len(res.Batch.Steps) != 2 || res.Batch.Steps[0].Status != "ok" || res.Batch.Steps[1].Status != "ok" {
		t.Fatalf("receipt = %+v", res.Batch.Steps)
	}
	h.mu.Lock()
	sawFill := false
	for _, seen := range h.seen {
		if seen.Op == "act" && seen.Action != nil {
			sawFill = true
			if seen.Action.Op != "fill" || seen.Action.Ref != "e:2" || seen.Action.Text != "s3cret" {
				h.mu.Unlock()
				t.Fatalf("bound fill action = %+v", seen.Action)
			}
		}
	}
	h.mu.Unlock()
	if !sawFill || used != 1 {
		t.Fatalf("sawFill=%v ticketUses=%d, want true/1", sawFill, used)
	}

	// Reusing the same one-time ticket on a second batch fails closed before any step runs.
	replay, err := svc.ControlWithSecrets(context.Background(), req, sec)
	if err != nil {
		t.Fatalf("replay transport error: %v", err)
	}
	if replay.OK || replay.Code != "secret_unavailable" || replay.Batch == nil || !replay.Batch.Halted || replay.Batch.Executed != 0 {
		t.Fatalf("ticket replay = %+v batch=%+v", replay, replay.Batch)
	}

	// A missing ticket also fails closed with secret_unavailable.
	missing, err := svc.ControlWithSecrets(context.Background(), req, nil)
	if err != nil {
		t.Fatalf("missing ticket transport error: %v", err)
	}
	if missing.OK || missing.Code != "secret_unavailable" || missing.Batch == nil || !missing.Batch.Halted {
		t.Fatalf("missing ticket = %+v batch=%+v", missing, missing.Batch)
	}
}

func TestControlBatchDuplicateFillReuseFailsClosed(t *testing.T) {
	oldTaker := fillTaker
	ticket := "batch-fill-ticket-dup"
	used := 0
	fillTaker = func(got string) [][]byte {
		if got != ticket || used > 0 {
			return nil
		}
		used++
		return [][]byte{[]byte("s3cret")}
	}
	t.Cleanup(func() { fillTaker = oldTaker })

	h := &batchFakeHelper{tree: batchTestTree()}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)
	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, ID: "pw", Query: "Name", Role: "AXTextField", TimeoutMS: 1000},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "fill", Ref: "$pw", FillMode: proto.ControlFillModeSecret}},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "fill", Ref: "$pw", FillMode: proto.ControlFillModeSecret}},
		},
	}
	sec := &proto.ComputerSecretFill{
		Ticket: ticket, App: "com.apple.TextEdit",
		Items: []proto.BrowserSecretItem{{Ref: "$pw", Kind: proto.SecretKindConcealed}},
	}
	res, err := svc.ControlWithSecrets(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7,
	}, sec)
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if res.OK || res.Code != "secret_unavailable" || res.Batch == nil || !res.Batch.Halted {
		t.Fatalf("duplicate fill reuse = %+v batch=%+v", res, res.Batch)
	}
	if len(res.Batch.Steps) != 3 || res.Batch.Steps[0].Status != "ok" || res.Batch.Steps[1].Status != "ok" ||
		res.Batch.Steps[2].Status != "failed" || res.Batch.Steps[2].Code != "secret_unavailable" {
		t.Fatalf("receipt steps = %+v", res.Batch.Steps)
	}
	h.mu.Lock()
	acts := h.actCalls
	h.mu.Unlock()
	if acts != 1 || used != 1 {
		t.Fatalf("act calls=%d ticket uses=%d, want 1/1", acts, used)
	}
}

func TestControlBatchMissingOrMismatchedSecretTicketFailsClosed(t *testing.T) {
	oldTaker := fillTaker
	fillTaker = func(string) [][]byte { return [][]byte{[]byte("s3cret")} }
	t.Cleanup(func() { fillTaker = oldTaker })

	h := &batchFakeHelper{tree: batchTestTree()}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)
	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, ID: "pw", Query: "Name", Role: "AXTextField", TimeoutMS: 1000},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "fill", Ref: "$pw", FillMode: proto.ControlFillModeSecret}},
		},
	}
	req := proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7,
	}
	wrong := &proto.ComputerSecretFill{
		Ticket: "ticket-wrong-ref", App: "com.apple.TextEdit",
		Items: []proto.BrowserSecretItem{{Ref: "e:2", Kind: proto.SecretKindConcealed}},
	}
	res, err := svc.ControlWithSecrets(context.Background(), req, wrong)
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if res.OK || res.Code != "secret_unavailable" || res.Batch == nil || !res.Batch.Halted || res.Batch.Executed != 0 {
		t.Fatalf("mismatched ticket = %+v batch=%+v", res, res.Batch)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.actCalls != 0 {
		t.Fatalf("mismatched ticket still executed %d act call(s)", h.actCalls)
	}
}

func TestPersonaNativeStatusAvailableWithoutCuaDriver(t *testing.T) {
	oldSvc := controlSvc
	oldDialer := currentControlDialer()
	oldCua := cuaBin
	h := &batchFakeHelper{tree: batchTestTree()}
	t.Cleanup(func() {
		controlSvc.dropSession()
		controlSvc = oldSvc
		SetControlDialer(oldDialer)
		cuaBin = oldCua
	})
	cuaBin = func() string { return "" }
	controlSvc = newControlService()
	SetControlDialer(controlDialerFunc(func(context.Context) (net.Conn, error) {
		server, client := net.Pipe()
		go h.serve(server)
		return client, nil
	}))

	status := computerStatusFor(context.Background(), personaNativeBackend)
	if status.Backend != personaNativeBackend || status.PersonaControl == nil || !status.PersonaControl.Available {
		t.Fatalf("persona_native status with helper = %+v", status)
	}
	if !status.Installed || !status.Ready {
		t.Fatalf("helper available without Cua Driver must report installed and ready: %+v", status)
	}
	if status.Note == "" || !strings.Contains(status.Note, "persona_native") || strings.Contains(status.Note, "Cua Driver") {
		t.Fatalf("persona_native note = %q", status.Note)
	}
	auto := computerStatusFor(context.Background(), "auto")
	if auto.Backend != personaNativeBackend || !auto.Installed || !auto.Ready || auto.Note != status.Note {
		t.Fatalf("auto status with persona helper = %+v", auto)
	}
}

func TestPersonaNativeBackendSelectionAndStatus(t *testing.T) {
	oldSvc := controlSvc
	oldDialer := currentControlDialer()
	t.Cleanup(func() {
		controlSvc = oldSvc
		SetControlDialer(oldDialer)
	})
	controlSvc = newControlService()
	SetControlDialer(nil)

	unavailable := computerStatusFor(context.Background(), personaNativeBackend)
	if unavailable.Backend != personaNativeBackend || unavailable.PersonaControl == nil || unavailable.PersonaControl.Available {
		t.Fatalf("unavailable persona_native status = %+v", unavailable)
	}
	if unavailable.Ready || unavailable.Note == "" {
		t.Fatalf("unavailable persona_native must fail closed with an actionable note: %+v", unavailable)
	}
	auto := computerStatusFor(context.Background(), "auto")
	if auto.Backend == personaNativeBackend {
		t.Fatalf("auto picked unavailable persona_native: %+v", auto)
	}
	if cua := computerStatusFor(context.Background(), "cua"); cua.Backend != "cua" {
		t.Fatalf("cua status = %+v", cua)
	}
	if lcu := computerStatusFor(context.Background(), "lcu"); lcu.Backend != "lcu" {
		t.Fatalf("lcu status = %+v", lcu)
	}

	h := &batchFakeHelper{tree: batchTestTree()}
	SetControlDialer(controlDialerFunc(func(context.Context) (net.Conn, error) {
		server, client := net.Pipe()
		go h.serve(server)
		return client, nil
	}))
	available := computerStatusFor(context.Background(), personaNativeBackend)
	if available.Backend != personaNativeBackend || available.PersonaControl == nil || !available.PersonaControl.Available {
		t.Fatalf("available persona_native status = %+v", available)
	}
	auto2 := computerStatusFor(context.Background(), "auto")
	if auto2.Backend != personaNativeBackend {
		t.Fatalf("auto did not prefer available persona_native: %+v", auto2)
	}

	// Explicit persona_native refuses computer.inspect instead of running Cua Driver.
	if _, err := Inspect(context.Background(), json.RawMessage(`{"backend":"persona_native"}`)); err == nil ||
		!strings.Contains(err.Error(), "persona_native") {
		t.Fatalf("Inspect explicit persona_native err = %v", err)
	}

	// Auto routes a served tool (tree) to the native kernel when the helper is available.
	controlSvc = newControlService()
	res, err := Call(context.Background(), json.RawMessage(`{"backend":"auto","tool":"tree","args":{"app":"TextEdit"}}`), nil)
	if err != nil || res == nil || !strings.Contains(string(res.Output), `"tree"`) {
		t.Fatalf("Call auto tree = %+v err=%v", res, err)
	}
	controlSvc.dropSession()
}

func TestResolveAppByPIDFromValidMissingAndInvalid(t *testing.T) {
	calls := 0
	lookup := func(pid int) (string, string, bool) {
		calls++
		switch pid {
		case 4242:
			return "  TextEdit  ", "  com.apple.TextEdit  ", true
		case 4343:
			return "", "com.example.BundleOnly", true
		default:
			return "", "", false
		}
	}
	if app, bundle := resolveAppByPIDFrom(4242, lookup); app != "TextEdit" || bundle != "com.apple.TextEdit" {
		t.Fatalf("valid pid = %q %q", app, bundle)
	}
	if app, bundle := resolveAppByPIDFrom(4343, lookup); app != "com.example.BundleOnly" || bundle != "com.example.BundleOnly" {
		t.Fatalf("bundle-only pid = %q %q", app, bundle)
	}
	if app, bundle := resolveAppByPIDFrom(9999, lookup); app != "" || bundle != "" {
		t.Fatalf("missing pid = %q %q, want fail-closed empty", app, bundle)
	}
	before := calls
	for _, pid := range []int{0, -1, -4242} {
		if app, bundle := resolveAppByPIDFrom(pid, lookup); app != "" || bundle != "" {
			t.Fatalf("non-positive pid %d = %q %q, want empty", pid, app, bundle)
		}
	}
	if calls != before { // non-positive pids must not reach lookup
		t.Fatalf("non-positive pid reached lookup: calls %d -> %d", before, calls)
	}
	if app, bundle := resolveAppByPIDFrom(4242, nil); app != "" || bundle != "" {
		t.Fatalf("nil lookup = %q %q, want fail-closed empty", app, bundle)
	}
}

func TestDefaultResolveAppByPIDWiringAndFailClosedTree(t *testing.T) {
	old := lookupRunningAppByPID
	t.Cleanup(func() { lookupRunningAppByPID = old })
	lookupRunningAppByPID = func(pid int) (string, string, bool) {
		switch pid {
		case 4242:
			return "TextEdit", "com.apple.TextEdit", true
		case 4343:
			return "Settings", "com.apple.systempreferences", true
		default:
			return "", "", false
		}
	}
	svc := newControlService()
	if svc.resolveAppByPID == nil {
		t.Fatal("newControlService did not wire the default pid resolver")
	}
	if app, bundle := svc.resolveAppByPID(4242); app != "TextEdit" || bundle != "com.apple.TextEdit" {
		t.Fatalf("wired resolver = %q %q", app, bundle)
	}

	// Dead pid fails closed before dialing the helper.
	SetControlDialer(nil)
	dead, err := svc.Control(context.Background(), proto.PersonaControlRequest{Op: "tree", PID: 9999})
	if err != nil || dead.OK || dead.Code != controlCodeProtected {
		t.Fatalf("dead pid tree = %+v err=%v", dead, err)
	}
	// Non-positive pid is rejected without resolution.
	invalid, err := svc.Control(context.Background(), proto.PersonaControlRequest{Op: "tree", PID: -7})
	if err != nil || invalid.OK || invalid.Code != controlCodeProtected {
		t.Fatalf("invalid pid tree = %+v err=%v", invalid, err)
	}
	// Resolved bundle identity protects an app whose display name alone is not canonical.
	svc.protectedTarget = func(app string, _, _ int) bool { return app == "com.apple.systempreferences" }
	protected, err := svc.Control(context.Background(), proto.PersonaControlRequest{Op: "tree", PID: 4343})
	if err != nil || protected.OK || protected.Code != controlCodeProtected {
		t.Fatalf("protected resolved bundle tree = %+v err=%v", protected, err)
	}
}

func TestResolveAppByPIDValidTreeReachesHelper(t *testing.T) {
	oldLookup, oldDial := lookupRunningAppByPID, currentControlDialer()
	t.Cleanup(func() {
		lookupRunningAppByPID = oldLookup
		SetControlDialer(oldDial)
	})
	lookupRunningAppByPID = func(pid int) (string, string, bool) {
		if pid == 4242 {
			return "TextEdit", "com.apple.TextEdit", true
		}
		return "", "", false
	}
	h := &batchFakeHelper{tree: batchTestTree()}
	SetControlDialer(controlDialerFunc(func(context.Context) (net.Conn, error) {
		server, client := net.Pipe()
		go h.serve(server)
		return client, nil
	}))
	svc := newControlService()
	svc.protectedTarget = func(string, int, int) bool { return false }
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{Op: "tree", PID: 4242})
	if err != nil || !res.OK || res.Tree == nil {
		t.Fatalf("valid pid tree = %+v err=%v", res, err)
	}
}

func TestResolveAppByWindowIDFromValidMissingAndInvalid(t *testing.T) {
	calls := 0
	lookup := func(windowID int) (string, string, bool) {
		calls++
		switch windowID {
		case 7070:
			return "  TextEdit  ", "  com.apple.TextEdit  ", true
		case 7071:
			return "", "com.example.BundleOnly", true
		default:
			return "", "", false
		}
	}
	if app, bundle := resolveAppByWindowIDFrom(7070, lookup); app != "TextEdit" || bundle != "com.apple.TextEdit" {
		t.Fatalf("valid window = %q %q", app, bundle)
	}
	if app, bundle := resolveAppByWindowIDFrom(7071, lookup); app != "com.example.BundleOnly" || bundle != "com.example.BundleOnly" {
		t.Fatalf("bundle-only window = %q %q", app, bundle)
	}
	if app, bundle := resolveAppByWindowIDFrom(9999, lookup); app != "" || bundle != "" {
		t.Fatalf("missing window = %q %q, want fail-closed empty", app, bundle)
	}
	before := calls
	for _, windowID := range []int{0, -1, -7070} {
		if app, bundle := resolveAppByWindowIDFrom(windowID, lookup); app != "" || bundle != "" {
			t.Fatalf("non-positive window %d = %q %q, want empty", windowID, app, bundle)
		}
	}
	if calls != before {
		t.Fatalf("non-positive window reached lookup: calls %d -> %d", before, calls)
	}
	if app, bundle := resolveAppByWindowIDFrom(7070, nil); app != "" || bundle != "" {
		t.Fatalf("nil lookup = %q %q, want fail-closed empty", app, bundle)
	}
}

func TestWindowOnlyTargetProtectedAndFailClosed(t *testing.T) {
	oldDial := currentControlDialer()
	SetControlDialer(nil)
	t.Cleanup(func() { SetControlDialer(oldDial) })

	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, Ref: "e:1"},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
		},
	}
	requests := func() []proto.PersonaControlRequest {
		return []proto.PersonaControlRequest{
			{Op: "open_lease", Session: "s", WindowID: 4242, ApprovalRevision: 1},
			{Op: "tree", Session: "s", WindowID: 4242},
			{Op: "act", Session: "s", WindowID: 4242, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
			{Op: "batch", Session: "s", WindowID: 4242, Batch: &batch},
		}
	}

	oldLookup := lookupRunningAppByWindowID
	t.Cleanup(func() { lookupRunningAppByWindowID = oldLookup })
	lookupRunningAppByWindowID = func(windowID int) (string, string, bool) {
		if windowID == 4242 {
			return "TextEdit", "com.apple.TextEdit", true
		}
		return "", "", false
	}
	wired := newControlService()
	if wired.resolveAppByWindowID == nil {
		t.Fatal("newControlService did not wire the default window resolver")
	}
	if app, bundle := wired.resolveAppByWindowID(4242); app != "TextEdit" || bundle != "com.apple.TextEdit" {
		t.Fatalf("wired window resolver = %q %q", app, bundle)
	}
	if dead, err := wired.Control(context.Background(), proto.PersonaControlRequest{Op: "tree", WindowID: 9999}); err != nil ||
		dead.OK || dead.Code != controlCodeProtected || !strings.Contains(dead.Reason, "target window could not be resolved") {
		t.Fatalf("dead window-only tree = %+v err=%v", dead, err)
	}

	// An unresolved window-only target is fail-closed for every path, matching pid-only behavior.
	svc := newControlService()
	svc.resolveAppByWindowID = nil
	for _, req := range requests() {
		res, err := svc.Control(context.Background(), req)
		if err != nil || res.OK || res.Code != controlCodeProtected || !strings.Contains(res.Reason, "target window could not be resolved") {
			t.Fatalf("unresolved window-only %s = %+v err=%v", req.Op, res, err)
		}
	}

	// A resolved protected window-only target is refused even when only the bundle id matches.
	svc.resolveAppByWindowID = func(windowID int) (string, string) {
		if windowID == 4242 {
			return "System Settings", "com.apple.systempreferences"
		}
		return "", ""
	}
	svc.protectedTarget = func(app string, _, _ int) bool { return app == "com.apple.systempreferences" }
	for _, req := range requests() {
		res, err := svc.Control(context.Background(), req)
		if err != nil || res.OK || res.Code != controlCodeProtected {
			t.Fatalf("protected window-only %s = %+v err=%v", req.Op, res, err)
		}
		if req.Op != "open_lease" && !strings.Contains(res.Reason, "protected app") {
			t.Fatalf("protected window-only %s reason = %q", req.Op, res.Reason)
		}
	}
}

func TestResolveAppByWindowIDValidTreeReachesHelper(t *testing.T) {
	h := &batchFakeHelper{tree: batchTestTree()}
	svc := newBatchTestService(t, h)
	svc.resolveAppByWindowID = func(windowID int) (string, string) {
		if windowID == 4242 {
			return "TextEdit", "com.apple.TextEdit"
		}
		return "", ""
	}
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{Op: "tree", Session: "s", WindowID: 4242})
	if err != nil || !res.OK || res.Tree == nil {
		t.Fatalf("valid window-only tree = %+v err=%v", res, err)
	}
}

func TestMixedAppAndIDTargetsCannotBypassProtectedChecks(t *testing.T) {
	oldDial := currentControlDialer()
	SetControlDialer(nil)
	t.Cleanup(func() { SetControlDialer(oldDial) })

	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindAssert, Assertion: "exists", Ref: "e:1"},
		},
	}
	makeReq := func(op, app string, pid, window int) proto.PersonaControlRequest {
		req := proto.PersonaControlRequest{Op: op, Session: "s", App: app, PID: pid, WindowID: window}
		switch op {
		case "open_lease":
			req.ApprovalRevision = 1
		case "act":
			req.Action = &proto.PersonaControlAction{Op: "click", Ref: "e:1"}
		case "batch":
			b := batch
			req.Batch = &b
		}
		return req
	}
	ops := []string{"open_lease", "tree", "act", "batch"}
	notes := func(int) (string, string) { return "Notes", "com.apple.Notes" }
	mail := func(int) (string, string) { return "Mail", "com.apple.mail" }
	protected := func(int) (string, string) { return "System Settings", "com.apple.systempreferences" }
	unresolved := func(int) (string, string) { return "", "" }

	cases := []struct {
		name           string
		app            string
		pid, window    int
		pidResolver    func(int) (string, string)
		windowResolver func(int) (string, string)
	}{
		{"benign app + protected window_id", "Notes", 0, 4242, nil, protected},
		{"benign app + protected pid", "Notes", 101, 0, protected, nil},
		{"benign app + mismatched pid identity", "Notes", 101, 0, mail, nil},
		{"benign app + mismatched window identity", "Notes", 0, 4242, nil, mail},
		{"benign app + mismatched pid/window pair", "Notes", 101, 4242, notes, mail},
		{"benign app + unresolved pid", "Notes", 101, 0, unresolved, nil},
		{"benign app + unresolved window_id", "Notes", 0, 4242, nil, unresolved},
		{"protected app + matching resolved window_id", "System Settings", 0, 4242, nil, protected},
		{"protected app + matching resolved pid", "System Settings", 101, 0, protected, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := newControlService()
			svc.resolveAppByPID = tc.pidResolver
			svc.resolveAppByWindowID = tc.windowResolver
			for _, op := range ops {
				res, err := svc.Control(context.Background(), makeReq(op, tc.app, tc.pid, tc.window))
				if err != nil || res.OK || res.Code != controlCodeProtected {
					t.Fatalf("%s %s = %+v err=%v", tc.name, op, res, err)
				}
			}
		})
	}
}

func TestMatchingAppAndValidIDsAreAllowed(t *testing.T) {
	resolver := func(id int) (string, string) {
		if id == 42 || id == 4242 {
			return "TextEdit", "com.apple.TextEdit"
		}
		return "", ""
	}
	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{{Kind: proto.ControlBatchKindAssert, Assertion: "exists", Ref: "e:1"}},
	}

	t.Run("open_lease", func(t *testing.T) {
		h := &batchFakeHelper{tree: batchTestTree()}
		svc := newBatchTestService(t, h)
		svc.resolveAppByPID, svc.resolveAppByWindowID = resolver, resolver
		res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
			Op: "open_lease", Session: "s", App: "TextEdit", PID: 42, WindowID: 4242, ApprovalRevision: 1,
		})
		if err != nil || !res.OK {
			t.Fatalf("open_lease with matching app and ids = %+v err=%v", res, err)
		}
	})

	t.Run("tree", func(t *testing.T) {
		h := &batchFakeHelper{tree: batchTestTree()}
		svc := newBatchTestService(t, h)
		svc.resolveAppByPID, svc.resolveAppByWindowID = resolver, resolver
		res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
			Op: "tree", Session: "s", App: "TextEdit", PID: 42, WindowID: 4242,
		})
		if err != nil || !res.OK || res.Tree == nil {
			t.Fatalf("tree with matching app and ids = %+v err=%v", res, err)
		}
	})

	t.Run("act", func(t *testing.T) {
		h := &batchFakeHelper{tree: batchTestTree()}
		svc := newBatchTestService(t, h)
		svc.resolveAppByPID, svc.resolveAppByWindowID = resolver, resolver
		openBatchLease(t, svc, "TextEdit", 1)
		res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
			Op: "act", Session: "s", App: "TextEdit", PID: 42, WindowID: 4242, TreeRevision: 7,
			Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"},
		})
		if err != nil || !res.OK {
			t.Fatalf("act with matching app and ids = %+v err=%v", res, err)
		}
	})

	t.Run("batch", func(t *testing.T) {
		h := &batchFakeHelper{tree: batchTestTree()}
		svc := newBatchTestService(t, h)
		svc.resolveAppByPID, svc.resolveAppByWindowID = resolver, resolver
		openBatchLease(t, svc, "TextEdit", 1)
		b := batch
		res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
			Op: "batch", Session: "s", App: "TextEdit", PID: 42, WindowID: 4242,
			ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, Batch: &b,
		})
		if err != nil || !res.OK || res.Batch == nil || !res.Batch.OK {
			t.Fatalf("batch with matching app and ids = %+v err=%v", res, err)
		}
	})
}

func TestControlBatchFillModesAndEmptySetValue(t *testing.T) {
	h := &batchFakeHelper{tree: batchTestTree()}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)
	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, ID: "name", Query: "Name", Role: "AXTextField", TimeoutMS: 1000},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "fill", Ref: "$name", FillMode: proto.ControlFillModeSetValue}},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "fill", Ref: "e:2", Text: "typed", FillMode: proto.ControlFillModeTypeText}},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "fill", Ref: "e:2", Text: "replaced", FillMode: proto.ControlFillModeSetValue}},
		},
	}
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7,
	})
	if err != nil || !res.OK || res.Batch == nil || !res.Batch.OK || res.Batch.Executed != 4 {
		t.Fatalf("batch = %+v err=%v", res, err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var fills []proto.PersonaControlAction
	for _, seen := range h.seen {
		if seen.Op == "act" && seen.Action != nil && seen.Action.Op == "fill" {
			fills = append(fills, *seen.Action)
		}
	}
	if len(fills) != 3 {
		t.Fatalf("fill actions = %+v", fills)
	}
	if fills[0].Ref != "e:2" || fills[0].FillMode != proto.ControlFillModeSetValue || fills[0].Text != "" {
		t.Fatalf("empty set_value action = %+v", fills[0])
	}
	if fills[1].Ref != "e:2" || fills[1].FillMode != proto.ControlFillModeTypeText || fills[1].Text != "typed" {
		t.Fatalf("type_text action = %+v", fills[1])
	}
	if fills[2].Ref != "e:2" || fills[2].FillMode != proto.ControlFillModeSetValue || fills[2].Text != "replaced" {
		t.Fatalf("set_value action = %+v", fills[2])
	}
}

func TestControlBatchProtectedScreenBlocksFrontmostAndMidBatch(t *testing.T) {
	settings := &proto.PersonaControlScreen{
		Apps: []proto.PersonaControlScreenApp{
			{Name: "TextEdit", Bundle: "com.apple.TextEdit", PID: 42, Running: true},
			{Name: "System Settings", Bundle: "com.apple.systempreferences", PID: 7, Running: true, Active: true},
		},
		Windows: []proto.PersonaControlScreenWindow{},
	}
	benign := &proto.PersonaControlScreen{Apps: []proto.PersonaControlScreenApp{}, Windows: []proto.PersonaControlScreenWindow{}}
	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:2"}},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
		},
	}
	t.Run("frontmost protected app initially", func(t *testing.T) {
		h := &batchFakeHelper{tree: batchTestTree(), screen: settings}
		svc := newBatchTestService(t, h)
		openBatchLease(t, svc, "TextEdit", 1)
		res, err := svc.Control(context.Background(), proto.PersonaControlRequest{Op: "batch", Session: "s", App: "TextEdit", Batch: &batch})
		if err != nil || res.OK || res.Code != controlCodeProtected || res.Batch == nil || !res.Batch.Halted {
			t.Fatalf("batch = %+v err=%v", res, err)
		}
		if res.Batch.Steps[0].Code != controlCodeProtected || res.Batch.Steps[1].Status != proto.ControlBatchStatusSkipped {
			t.Fatalf("receipts = %+v", res.Batch.Steps)
		}
		h.mu.Lock()
		acts := h.actCalls
		h.mu.Unlock()
		if acts != 0 {
			t.Fatalf("frontmost protected screen still ran %d act(s)", acts)
		}
	})
	t.Run("protected UI appears mid-batch", func(t *testing.T) {
		h := &batchFakeHelper{tree: batchTestTree(), screenSeq: []*proto.PersonaControlScreen{benign, settings}}
		svc := newBatchTestService(t, h)
		openBatchLease(t, svc, "TextEdit", 1)
		res, err := svc.Control(context.Background(), proto.PersonaControlRequest{Op: "batch", Session: "s", App: "TextEdit", Batch: &batch})
		if err != nil || res.OK || res.Code != controlCodeProtected || res.Batch == nil || !res.Batch.Halted {
			t.Fatalf("batch = %+v err=%v", res, err)
		}
		if res.Batch.Steps[0].Status != proto.ControlBatchStatusOK || res.Batch.Steps[1].Code != controlCodeProtected ||
			res.Batch.Steps[2].Status != proto.ControlBatchStatusSkipped {
			t.Fatalf("receipts = %+v", res.Batch.Steps)
		}
		h.mu.Lock()
		acts := h.actCalls
		h.mu.Unlock()
		if acts != 1 {
			t.Fatalf("mid-batch protected screen ran %d acts, want 1", acts)
		}
	})
}

func TestControlBatchLegacyTicketedFillCompatibility(t *testing.T) {
	oldTaker := fillTaker
	ticket := "batch-fill-ticket-legacy"
	used := 0
	fillTaker = func(got string) [][]byte {
		if got != ticket || used > 0 {
			return nil
		}
		used++
		return [][]byte{[]byte("s3cret")}
	}
	t.Cleanup(func() { fillTaker = oldTaker })

	h := &batchFakeHelper{tree: batchTestTree()}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)
	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, ID: "pw", Query: "Name", Role: "AXTextField", TimeoutMS: 1000},
			// N-1 hub/client shape: omitted fill_mode and empty text select the ticketed secret value.
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "fill", Ref: "$pw"}},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "fill", Ref: "e:1", Text: "plain", FillMode: proto.ControlFillModeTypeText}},
		},
	}
	res, err := svc.ControlWithSecrets(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7,
	}, &proto.ComputerSecretFill{
		Ticket: ticket, App: "com.apple.TextEdit",
		Items: []proto.BrowserSecretItem{{Ref: "$pw", Kind: proto.SecretKindConcealed}},
	})
	if err != nil || !res.OK || res.Batch == nil || !res.Batch.OK || res.Batch.Executed != 3 {
		t.Fatalf("legacy ticketed fill batch = %+v err=%v", res, err)
	}
	h.mu.Lock()
	var fills []proto.PersonaControlAction
	for _, seen := range h.seen {
		if seen.Op == "act" && seen.Action != nil && seen.Action.Op == "fill" {
			fills = append(fills, *seen.Action)
		}
	}
	h.mu.Unlock()
	if len(fills) != 2 {
		t.Fatalf("fill actions = %+v", fills)
	}
	if fills[0].Ref != "e:2" || fills[0].Text != "s3cret" || fills[0].FillMode != proto.ControlFillModeTypeText {
		t.Fatalf("legacy ticketed fill action = %+v", fills[0])
	}
	if fills[1].Ref != "e:1" || fills[1].Text != "plain" || fills[1].FillMode != proto.ControlFillModeTypeText {
		t.Fatalf("explicit type_text action = %+v", fills[1])
	}
	if used != 1 {
		t.Fatalf("ticket uses = %d, want 1", used)
	}
}

func TestControlBatchExplicitNonSecretFillsIsolatedFromTicket(t *testing.T) {
	oldTaker := fillTaker
	ticket := "batch-fill-ticket-isolation"
	used := 0
	fillTaker = func(got string) [][]byte {
		if got != ticket {
			return nil
		}
		used++
		return [][]byte{[]byte("s3cret")}
	}
	t.Cleanup(func() { fillTaker = oldTaker })

	cases := []struct {
		name   string
		action proto.PersonaControlAction
	}{
		{"explicit type_text empty", proto.PersonaControlAction{Op: "fill", Ref: "e:2", FillMode: proto.ControlFillModeTypeText}},
		{"explicit set_value empty", proto.PersonaControlAction{Op: "fill", Ref: "e:2", FillMode: proto.ControlFillModeSetValue}},
		{"explicit type_text with text", proto.PersonaControlAction{Op: "fill", Ref: "e:2", Text: "plain", FillMode: proto.ControlFillModeTypeText}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			used = 0
			h := &batchFakeHelper{tree: batchTestTree()}
			svc := newBatchTestService(t, h)
			openBatchLease(t, svc, "TextEdit", 1)
			action := tc.action
			batch := proto.ControlBatch{
				ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
				Steps: []proto.ControlBatchStep{{Kind: proto.ControlBatchKindAct, Action: &action}},
			}
			res, err := svc.ControlWithSecrets(context.Background(), proto.PersonaControlRequest{
				Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
				ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7,
			}, &proto.ComputerSecretFill{
				Ticket: ticket, App: "com.apple.TextEdit",
				Items: []proto.BrowserSecretItem{{Ref: "e:2", Kind: proto.SecretKindConcealed}},
			})
			if err != nil {
				t.Fatalf("transport error: %v", err)
			}
			if res.OK || res.Code != "secret_unavailable" || res.Batch == nil || !res.Batch.Halted || res.Batch.Executed != 0 {
				t.Fatalf("explicit non-secret fill with ticket = %+v batch=%+v", res, res.Batch)
			}
			h.mu.Lock()
			acts := h.actCalls
			h.mu.Unlock()
			if acts != 0 || used != 0 {
				t.Fatalf("explicit non-secret fill reached act/ticket: acts=%d ticketUses=%d", acts, used)
			}
		})
	}

	// A legacy ticketed fill alongside an explicit empty set_value resolves only the legacy action.
	used = 0
	h := &batchFakeHelper{tree: batchTestTree()}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)
	legacy := proto.PersonaControlAction{Op: "fill", Ref: "$pw"}
	setEmpty := proto.PersonaControlAction{Op: "fill", Ref: "e:1", FillMode: proto.ControlFillModeSetValue}
	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, ID: "pw", Query: "Name", Role: "AXTextField", TimeoutMS: 1000},
			{Kind: proto.ControlBatchKindAct, Action: &legacy},
			{Kind: proto.ControlBatchKindAct, Action: &setEmpty},
		},
	}
	res, err := svc.ControlWithSecrets(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7,
	}, &proto.ComputerSecretFill{
		Ticket: ticket, App: "com.apple.TextEdit",
		Items: []proto.BrowserSecretItem{{Ref: "$pw", Kind: proto.SecretKindConcealed}},
	})
	if err != nil || !res.OK || res.Batch == nil || !res.Batch.OK || res.Batch.Executed != 3 {
		t.Fatalf("mixed legacy/set_value batch = %+v err=%v", res, err)
	}
	h.mu.Lock()
	var fills []proto.PersonaControlAction
	for _, seen := range h.seen {
		if seen.Op == "act" && seen.Action != nil && seen.Action.Op == "fill" {
			fills = append(fills, *seen.Action)
		}
	}
	h.mu.Unlock()
	if len(fills) != 2 {
		t.Fatalf("mixed fill actions = %+v", fills)
	}
	if fills[0].Ref != "e:2" || fills[0].Text != "s3cret" {
		t.Fatalf("legacy fill in mixed batch = %+v", fills[0])
	}
	if fills[1].Ref != "e:1" || fills[1].Text != "" || fills[1].FillMode != proto.ControlFillModeSetValue {
		t.Fatalf("empty set_value in mixed batch = %+v", fills[1])
	}
	if used != 1 {
		t.Fatalf("ticket uses = %d, want 1", used)
	}
}

func TestControlBatchProtectedScreenBoundedByTimeout(t *testing.T) {
	cases := []struct {
		name           string
		totalTimeoutMS int
		stepTimeoutMS  int
	}{
		{"batch budget bounds screen read", 300, 0},
		{"step timeout bounds screen read", 5000, 250},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &batchFakeHelper{tree: batchTestTree(), blockScreenRemaining: 1}
			svc := newBatchTestService(t, h)
			openBatchLease(t, svc, "TextEdit", 1)
			batch := proto.ControlBatch{
				ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: tc.totalTimeoutMS,
				Steps: []proto.ControlBatchStep{
					{Kind: proto.ControlBatchKindAct, TimeoutMS: tc.stepTimeoutMS,
						Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
				},
			}
			start := time.Now()
			res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
				Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
			})
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("transport error: %v", err)
			}
			if res == nil || res.OK || res.Batch == nil || !res.Batch.Halted {
				t.Fatalf("stalled screen batch = %+v", res)
			}
			if res.Code != controlCodeProtected || len(res.Batch.Steps) != 1 ||
				res.Batch.Steps[0].Status != proto.ControlBatchStatusFailed ||
				res.Batch.Steps[0].Code != controlCodeProtected ||
				!strings.Contains(res.Batch.Steps[0].Reason, "protected screen could not be verified") {
				t.Fatalf("stalled screen receipt = %+v", res.Batch.Steps)
			}
			if elapsed > 2*time.Second {
				t.Fatalf("stalled screen read was not bounded by the batch/step timeout: elapsed %s", elapsed)
			}
			h.mu.Lock()
			acts := h.actCalls
			sawScreen := false
			for _, seen := range h.seen {
				if seen.Op == "screen" {
					sawScreen = true
				}
			}
			h.mu.Unlock()
			if acts != 0 || !sawScreen {
				t.Fatalf("stalled screen read acts=%d sawScreen=%v", acts, sawScreen)
			}
		})
	}
}

func TestControlBatchRecoverBlockedWhenScreenTurnsProtected(t *testing.T) {
	settings := &proto.PersonaControlScreen{
		Apps: []proto.PersonaControlScreenApp{
			{Name: "TextEdit", Bundle: "com.apple.TextEdit", PID: 42, Running: true},
			{Name: "System Settings", Bundle: "com.apple.systempreferences", PID: 7, Running: true, Active: true},
		},
		Windows: []proto.PersonaControlScreenWindow{},
	}
	benign := &proto.PersonaControlScreen{Apps: []proto.PersonaControlScreenApp{}, Windows: []proto.PersonaControlScreenWindow{}}
	h := &batchFakeHelper{tree: batchTestTree(), actCodes: []string{"element_unavailable"},
		screenSeq: []*proto.PersonaControlScreen{benign, settings}}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)
	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
			{Kind: proto.ControlBatchKindRecover, TimeoutMS: 500, Fallback: &proto.ControlBatchStep{
				Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "press", Key: "escape"},
			}},
		},
	}
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
	})
	if err != nil || res.OK || res.Code != controlCodeProtected || res.Batch == nil || !res.Batch.Halted {
		t.Fatalf("recover with protected screen = %+v err=%v", res, err)
	}
	if len(res.Batch.Steps) != 2 ||
		res.Batch.Steps[0].Status != proto.ControlBatchStatusFailed || res.Batch.Steps[0].Code != "element_unavailable" ||
		res.Batch.Steps[1].Status != proto.ControlBatchStatusFailed || res.Batch.Steps[1].Code != controlCodeProtected {
		t.Fatalf("recover receipts = %+v", res.Batch.Steps)
	}
	h.mu.Lock()
	acts := h.actCalls
	sawRecoverAct := false
	for _, seen := range h.seen {
		if seen.Op == "act" && seen.Action != nil && seen.Action.Op == "press" {
			sawRecoverAct = true
		}
	}
	h.mu.Unlock()
	if acts != 1 || sawRecoverAct {
		t.Fatalf("recover fallback executed under protected screen: acts=%d sawRecover=%v", acts, sawRecoverAct)
	}
}
