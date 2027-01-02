package wincontrol

// server.go is the helper side of the control_protocol_version 1 JSON protocol. It speaks the same hello/request/
// result envelopes as the macOS Persona Input helper, so nodecua's existing control client, arbiter, lease/epoch
// checks and batch executor drive it without protocol changes. The server is the only place that touches the platform
// seam for a connection: it enforces protected targets, lock/screen safety, epoch fences and deterministic input
// release on preempt, release, close, disconnect and error.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

type wireHello struct {
	Type            string `json:"type"`
	ProtocolVersion int    `json:"control_protocol_version"`
	PID             int    `json:"pid,omitempty"`
	Accessibility   string `json:"accessibility,omitempty"`
}

type wireRequest struct {
	Type string `json:"type"`
	ID   int64  `json:"id"`
	proto.PersonaControlRequest
}

type wireResponse struct {
	Type     string `json:"type"`
	ID       int64  `json:"id"`
	Error    string `json:"error,omitempty"`
	ImageB64 string `json:"image_b64,omitempty"`
	proto.PersonaControlResult
}

type serverLease struct {
	epoch    int64
	owner    string
	target   target
	approval int64
	treeRev  int64
}

type treeState struct {
	tree     *proto.PersonaControlTree
	elements []proto.PersonaControlElement
}

// server is the shared helper state behind one Host. It is safe for concurrent use and keeps the lease, held input
// and tree history across reconnects.
type server struct {
	mu sync.Mutex

	platform  platform
	tracker   *treeTracker
	trees     map[string]*treeState
	treeOrder []string

	conn net.Conn

	nextEpoch   int64
	closedEpoch int64
	humanEpoch  int64
	lease       *serverLease

	input      inputBackend
	controller *inputController
	lastErr    string

	humanWatchCancel    context.CancelFunc
	humanWatchGen       uint64
	humanPreemptedEpoch int64
	watchMu             sync.Mutex
	watchSeq            uint64
}

func newServer(platform platform) *server {
	if platform == nil {
		platform = unavailablePlatform{}
	}
	return &server{
		platform: platform,
		tracker:  newTreeTracker(treeMaxTrackedKey),
		trees:    make(map[string]*treeState),
	}
}

// serveConn runs the control protocol on one connection until EOF or error, then releases all held input.
func (s *server) serveConn(conn net.Conn) {
	helloCtx, cancel := context.WithTimeout(context.Background(), statusProbeTimeout)
	caps := s.platform.capabilities(helloCtx)
	cancel()

	s.mu.Lock()
	if s.conn != nil && s.conn != conn {
		// A replacement connection fences the old session fail-closed: release held input and close its backend
		// before serving the new connection, so a reconnect race cannot leave sticky keys.
		ctx := context.Background()
		s.stopHumanWatchLocked()
		s.closeInputLocked(ctx)
		if s.lease != nil {
			s.closedEpoch = s.lease.epoch
			s.lease = nil
		}
		s.resetTreesLocked()
	}
	s.conn = conn
	s.mu.Unlock()

	hello := wireHello{
		Type:            "hello",
		ProtocolVersion: protocolVersion,
		PID:             os.Getpid(),
		Accessibility:   caps.Accessibility,
	}
	if err := writeWireLine(conn, hello); err != nil {
		s.disconnect(conn)
		return
	}

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		line := scanner.Bytes()
		var req wireRequest
		if err := json.Unmarshal(line, &req); err != nil {
			_ = writeWireLine(conn, wireResponse{Type: "error", ID: 0, Error: "invalid control request"})
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
		result := s.handle(ctx, req.PersonaControlRequest)
		cancel()
		resp := wireResponse{Type: "result", ID: req.ID, PersonaControlResult: result}
		if err := writeWireLine(conn, resp); err != nil {
			break
		}
	}
	s.disconnect(conn)
}

func writeWireLine(conn net.Conn, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	_, err = conn.Write(raw)
	return err
}

// disconnect releases all held input and closes the portal/X11 input session when the owning connection ends. A
// superseded connection never disturbs the current one.
func (s *server) disconnect(conn net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != conn {
		return
	}
	s.conn = nil
	ctx := context.Background()
	s.stopHumanWatchLocked()
	s.closeInputLocked(ctx)
	if s.lease != nil {
		s.closedEpoch = s.lease.epoch
		s.lease = nil
	}
	s.resetTreesLocked()
}

func (s *server) handle(ctx context.Context, req proto.PersonaControlRequest) proto.PersonaControlResult {
	switch req.Op {
	case "open_lease":
		return s.handleOpenLease(ctx, req)
	case "act":
		return s.handleAct(ctx, req)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch req.Op {
	case "status":
		st := s.statusLocked(ctx)
		return proto.PersonaControlResult{OK: true, Op: req.Op, Status: &st}
	case "tree":
		return s.handleTreeLocked(ctx, req)
	case "screen":
		return s.handleScreenLocked(ctx, req)
	case "preempt":
		return s.handlePreemptLocked(ctx, req)
	case "reconnect":
		return s.handleReconnectLocked(ctx, req)
	case "release", "release_lease":
		return s.handleReleaseLocked(ctx, req, false)
	case "close":
		return s.handleReleaseLocked(ctx, req, true)
	case "safe_release":
		return s.handleSafeReleaseLocked(ctx, req)
	default:
		return s.refuseLocked(req.Op, codeInvalidRequest, "unknown control op "+req.Op)
	}
}

func (s *server) statusLocked(ctx context.Context) proto.PersonaControlStatus {
	caps := s.platform.capabilities(ctx)
	arbiter := "idle"
	switch {
	case s.lease != nil:
		arbiter = "leased"
	case s.humanEpoch > 0:
		arbiter = "human"
	}
	lastErr := caps.LastError
	if lastErr == "" {
		lastErr = s.lastErr
	}
	return proto.PersonaControlStatus{
		Available:        caps.Available,
		Backend:          backendName,
		ProtocolVersion:  protocolVersion,
		Accessibility:    caps.Accessibility,
		Arbiter:          arbiter,
		LeaseEpoch:       s.leaseEpochLocked(),
		HumanEpoch:       s.humanEpoch,
		ApprovalRevision: s.approvalLocked(),
		TreeRevision:     s.treeRevisionLocked(),
		DiffSupported:    false,
		DisplayBackend:   proto.PersonaDisplayBackend(caps.DisplayBackend),
		Consent:          proto.PersonaConsentState(caps.Consent),
		LastError:        proto.PersonaControlError(lastErr),
	}
}

func (s *server) leaseEpochLocked() int64 {
	if s.lease == nil {
		return 0
	}
	return s.lease.epoch
}

func (s *server) approvalLocked() int64 {
	if s.lease == nil {
		return 0
	}
	return s.lease.approval
}

func (s *server) treeRevisionLocked() int64 {
	if s.lease == nil {
		return s.tracker.Revision()
	}
	if s.lease.treeRev != 0 {
		return s.lease.treeRev
	}
	return s.tracker.Revision()
}

func (s *server) refuseLocked(op, code, reason string) proto.PersonaControlResult {
	s.lastErr = reason
	return proto.PersonaControlResult{OK: false, Op: op, Code: code, Reason: reason}
}

func (s *server) refusalFromErrorLocked(op string, err error) proto.PersonaControlResult {
	var ae *actionError
	if errors.As(err, &ae) {
		return s.refuseLocked(op, ae.code, ae.reason)
	}
	switch {
	case errors.Is(err, errProtected):
		return s.refuseLocked(op, codeProtected, "protected target")
	case errors.Is(err, errUnavailable):
		return s.refuseLocked(op, codeUnavailable, err.Error())
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return s.refuseLocked(op, codeUnavailable, "control request timed out")
	default:
		return s.refuseLocked(op, codeUnavailable, err.Error())
	}
}

func (s *server) checkLockLocked(ctx context.Context) (string, string) {
	lock, err := s.platform.Lock(ctx)
	if err != nil {
		if errors.Is(err, errUnavailable) {
			return codeUnavailable, "screen lock state is unavailable"
		}
		return codeProtected, "screen lock state could not be verified"
	}
	if !lock.Known {
		return codeProtected, "screen lock state could not be verified"
	}
	if lock.Locked {
		if lock.Reason != "" {
			return codeProtected, lock.Reason
		}
		return codeProtected, "screen is locked"
	}
	return "", ""
}

func (s *server) checkLiveSafetyLocked(ctx context.Context) (string, string) {
	if code, reason := s.checkLockLocked(ctx); code != "" {
		return code, reason
	}
	snapshot, err := s.platform.Screen(ctx)
	if err != nil {
		if errors.Is(err, errUnavailable) {
			return codeUnavailable, "screen state could not be verified: " + err.Error()
		}
		return codeProtected, "protected screen could not be verified"
	}
	if protected, reason := screenProtected(snapshot); protected {
		return codeProtected, reason
	}
	return "", ""
}

func (s *server) ensureInputLocked(ctx context.Context) error {
	if s.controller != nil {
		return nil
	}
	backend, err := s.platform.Input(ctx)
	if err != nil {
		return err
	}
	if backend == nil {
		return errUnavailable
	}
	s.input = backend
	s.controller = newInputController(backend)
	return nil
}

func (s *server) closeInputLocked(ctx context.Context) {
	relCtx, cancel := releaseContext(ctx)
	defer cancel()
	if s.controller != nil {
		s.controller.safeRelease(relCtx)
		s.controller = nil
	}
	if s.input != nil {
		_ = s.input.Close(relCtx)
		s.input = nil
	}
}

func (s *server) ensureHumanWatch(ctx context.Context) error {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	s.mu.Lock()
	if s.humanWatchCancel != nil {
		s.mu.Unlock()
		return nil
	}
	s.watchSeq++
	gen := s.watchSeq
	watchCtx, cancel := context.WithCancel(context.Background())
	s.humanWatchGen = gen
	s.humanWatchCancel = cancel
	s.mu.Unlock()

	if err := s.platform.WatchHumanInput(watchCtx, func() { s.onHumanInput(gen) }); err != nil {
		cancel()
		s.mu.Lock()
		if s.humanWatchGen == gen && s.humanWatchCancel != nil {
			s.humanWatchGen++
			s.humanWatchCancel = nil
		}
		s.mu.Unlock()
		return err
	}
	s.mu.Lock()
	active := s.humanWatchGen == gen && s.humanWatchCancel != nil
	if !active {
		s.humanWatchGen++
		s.humanWatchCancel = nil
	}
	s.mu.Unlock()
	if !active {
		cancel()
		return fmt.Errorf("%w: human input watch was stopped during startup", errUnavailable)
	}
	return nil
}

func (s *server) stopHumanWatchLocked() {
	if s.humanWatchCancel != nil {
		s.humanWatchCancel()
		s.humanWatchCancel = nil
	}
	s.humanWatchGen++
}

func (s *server) onHumanInput(gen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if gen != s.humanWatchGen || s.humanWatchCancel == nil {
		return
	}
	ctx := context.Background()
	if s.lease == nil {
		if s.controller != nil {
			s.controller.safeRelease(ctx)
		}
		return
	}
	if s.controller != nil {
		s.controller.safeRelease(ctx)
	}
	s.closedEpoch = s.lease.epoch
	s.humanPreemptedEpoch = s.lease.epoch
	s.deleteSessionTreesLocked(s.lease.owner)
	s.lease = nil
	s.humanEpoch++
}

func (s *server) touchTreeLocked(key string) {
	for i, existing := range s.treeOrder {
		if existing == key {
			s.treeOrder = append(s.treeOrder[:i], s.treeOrder[i+1:]...)
			break
		}
	}
	s.treeOrder = append(s.treeOrder, key)
}

func (s *server) storeTreeLocked(key string, state *treeState) {
	s.trees[key] = state
	s.touchTreeLocked(key)
	for len(s.trees) > treeMaxTrackedKey && len(s.treeOrder) > 0 {
		oldest := s.treeOrder[0]
		s.treeOrder = s.treeOrder[1:]
		delete(s.trees, oldest)
	}
}

func (s *server) deleteSessionTreesLocked(session string) {
	prefix := session + "\x00"
	kept := s.treeOrder[:0]
	for _, key := range s.treeOrder {
		if strings.HasPrefix(key, prefix) {
			delete(s.trees, key)
			continue
		}
		kept = append(kept, key)
	}
	s.treeOrder = kept
}

func (s *server) resetTreesLocked() {
	s.trees = make(map[string]*treeState)
	s.treeOrder = nil
}

func (s *server) handleOpenLease(ctx context.Context, req proto.PersonaControlRequest) proto.PersonaControlResult {
	s.mu.Lock()
	if req.ApprovalRevision <= 0 {
		res := s.refuseLocked(req.Op, codeApprovalStale, "approval_revision is required")
		s.mu.Unlock()
		return res
	}
	if targetProtected(target{App: req.App, PID: req.PID, WindowID: req.WindowID}) {
		res := s.refuseLocked(req.Op, codeProtected, "protected app")
		s.mu.Unlock()
		return res
	}
	if code, reason := s.checkLiveSafetyLocked(ctx); code != "" {
		res := s.refuseLocked(req.Op, code, reason)
		s.mu.Unlock()
		return res
	}
	needWatch := s.humanWatchCancel == nil
	s.mu.Unlock()
	if needWatch {
		if err := s.ensureHumanWatch(ctx); err != nil {
			s.mu.Lock()
			res := s.refusalFromErrorLocked(req.Op, err)
			s.mu.Unlock()
			return res
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.handleOpenLeaseLocked(ctx, req)
}

func (s *server) handleOpenLeaseLocked(ctx context.Context, req proto.PersonaControlRequest) proto.PersonaControlResult {
	if req.ApprovalRevision <= 0 {
		return s.refuseLocked(req.Op, codeApprovalStale, "approval_revision is required")
	}
	if targetProtected(target{App: req.App, PID: req.PID, WindowID: req.WindowID}) {
		return s.refuseLocked(req.Op, codeProtected, "protected app")
	}
	if code, reason := s.checkLiveSafetyLocked(ctx); code != "" {
		return s.refuseLocked(req.Op, code, reason)
	}
	if s.humanWatchCancel == nil {
		return s.refuseLocked(req.Op, codeUnavailable, "human input watch is unavailable")
	}
	if err := s.ensureInputLocked(ctx); err != nil {
		return s.refusalFromErrorLocked(req.Op, err)
	}
	safetyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestTimeout)
	code, reason := s.checkLiveSafetyLocked(safetyCtx)
	cancel()
	if code != "" {
		return s.refuseLocked(req.Op, code, reason)
	}

	target := target{App: req.App, PID: req.PID, WindowID: req.WindowID}
	if s.lease != nil {
		if s.lease.owner != req.Session {
			res := s.refuseLocked(req.Op, codeLeaseBusy, "another session owns the control lease")
			res.LeaseEpoch = s.lease.epoch
			res.ApprovalRevision = s.lease.approval
			return res
		}
		if s.lease.target == target && s.lease.approval == req.ApprovalRevision && req.MinEpoch <= s.lease.epoch {
			return proto.PersonaControlResult{
				OK:               true,
				Op:               req.Op,
				LeaseEpoch:       s.lease.epoch,
				HumanEpoch:       s.humanEpoch,
				ApprovalRevision: s.lease.approval,
				TreeRevision:     s.lease.treeRev,
			}
		}
	}

	var releasedMods, releasedButtons []string
	if s.controller != nil {
		releasedMods, releasedButtons = s.controller.safeRelease(ctx)
	}
	if s.lease != nil {
		s.closedEpoch = s.lease.epoch
		s.deleteSessionTreesLocked(s.lease.owner)
	}
	epoch := req.MinEpoch
	if epoch <= s.nextEpoch {
		epoch = s.nextEpoch + 1
	}
	if epoch <= 0 {
		epoch = 1
	}
	s.nextEpoch = epoch
	s.humanPreemptedEpoch = 0
	s.lease = &serverLease{epoch: epoch, owner: req.Session, target: target, approval: req.ApprovalRevision}
	return proto.PersonaControlResult{
		OK:                true,
		Op:                req.Op,
		LeaseEpoch:        epoch,
		HumanEpoch:        s.humanEpoch,
		ApprovalRevision:  req.ApprovalRevision,
		ReleasedModifiers: releasedMods,
		ReleasedButtons:   releasedButtons,
		SafeReleased:      len(releasedMods) > 0 || len(releasedButtons) > 0,
	}
}

func treeKey(session string, target target) string {
	return strings.Join([]string{
		session,
		strings.ToLower(strings.TrimSpace(target.App)),
		fmt.Sprintf("%d", target.PID),
		fmt.Sprintf("%d", target.WindowID),
	}, "\x00")
}

func (s *server) handleTreeLocked(ctx context.Context, req proto.PersonaControlRequest) proto.PersonaControlResult {
	target := target{App: req.App, PID: req.PID, WindowID: req.WindowID}
	if targetProtected(target) {
		return s.refuseLocked(req.Op, codeProtected, "protected app")
	}
	if code, reason := s.checkLiveSafetyLocked(ctx); code != "" {
		return s.refuseLocked(req.Op, code, reason)
	}
	snapshot, err := s.platform.Tree(ctx, target)
	if err != nil {
		return s.refusalFromErrorLocked(req.Op, err)
	}
	if isProtectedWindowsApp(snapshot.App, "") {
		return s.refuseLocked(req.Op, codeProtected, "protected app")
	}
	elements, rootRef := buildSemanticTree(snapshot)
	key := treeKey(req.Session, target)
	revision, changed, removed := s.tracker.Apply(key, elements)
	app := strings.TrimSpace(snapshot.App)
	if app == "" {
		app = req.App
	}
	pid := snapshot.PID
	if pid == 0 {
		pid = req.PID
	}
	windowID := snapshot.WindowID
	if windowID == 0 {
		windowID = req.WindowID
	}
	tree := &proto.PersonaControlTree{
		App:      app,
		PID:      pid,
		WindowID: windowID,
		Revision: revision,
		RootRef:  rootRef,
		Elements: elements,
		Removed:  removed,
		Changed:  changed,
		Window:   sanitizeWindow(snapshot.Window),
	}
	s.storeTreeLocked(key, &treeState{tree: tree, elements: elements})
	if s.lease != nil && req.Session == s.lease.owner && target == s.lease.target && revision > s.lease.treeRev {
		s.lease.treeRev = revision
	}
	return proto.PersonaControlResult{
		OK:               true,
		Op:               req.Op,
		Tree:             tree,
		TreeRevision:     revision,
		LeaseEpoch:       s.leaseEpochLocked(),
		HumanEpoch:       s.humanEpoch,
		ApprovalRevision: s.approvalLocked(),
	}
}

func (s *server) handleScreenLocked(ctx context.Context, req proto.PersonaControlRequest) proto.PersonaControlResult {
	if code, reason := s.checkLockLocked(ctx); code != "" {
		return s.refuseLocked(req.Op, code, reason)
	}
	snapshot, err := s.platform.Screen(ctx)
	if err != nil {
		return s.refusalFromErrorLocked(req.Op, err)
	}
	if protected, reason := screenProtected(snapshot); protected {
		return s.refuseLocked(req.Op, codeProtected, reason)
	}
	return proto.PersonaControlResult{
		OK: true,
		Op: req.Op,
		Screen: &proto.PersonaControlScreen{
			Apps:    snapshot.Apps,
			Windows: snapshot.Windows,
		},
		LeaseEpoch:       s.leaseEpochLocked(),
		HumanEpoch:       s.humanEpoch,
		ApprovalRevision: s.approvalLocked(),
		TreeRevision:     s.treeRevisionLocked(),
	}
}

func leaseTargetMatches(lease *serverLease, req proto.PersonaControlRequest) bool {
	if lease == nil {
		return false
	}
	t := lease.target
	if t.PID != 0 && req.PID != 0 && t.PID != req.PID {
		return false
	}
	if t.WindowID != 0 && req.WindowID != 0 && t.WindowID != req.WindowID {
		return false
	}
	if t.App != "" && req.App != "" && t.App != req.App {
		return false
	}
	return true
}

func (s *server) handleAct(ctx context.Context, req proto.PersonaControlRequest) proto.PersonaControlResult {
	s.mu.Lock()
	needWatch := s.lease != nil && req.LeaseEpoch == s.lease.epoch && s.humanWatchCancel == nil
	s.mu.Unlock()
	if needWatch {
		if err := s.ensureHumanWatch(ctx); err != nil {
			s.mu.Lock()
			res := s.refusalFromErrorLocked(req.Op, err)
			s.mu.Unlock()
			return res
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.handleActLocked(ctx, req)
}

func (s *server) handleActLocked(ctx context.Context, req proto.PersonaControlRequest) proto.PersonaControlResult {
	if s.lease == nil || req.LeaseEpoch != s.lease.epoch {
		if s.lease == nil && s.humanPreemptedEpoch != 0 && req.LeaseEpoch == s.humanPreemptedEpoch {
			return s.refuseLocked(req.Op, codeHumanPreempted, "human input preempted the lease")
		}
		return s.refuseLocked(req.Op, codeStaleEpoch, "lease epoch is stale")
	}
	if targetProtected(s.lease.target) || targetProtected(target{App: req.App, PID: req.PID, WindowID: req.WindowID}) {
		return s.refuseLocked(req.Op, codeProtected, "protected app")
	}
	if !leaseTargetMatches(s.lease, req) {
		return s.refuseLocked(req.Op, codeTargetMismatch, "target does not match the lease")
	}
	if code, reason := s.checkLiveSafetyLocked(ctx); code != "" {
		return s.refuseLocked(req.Op, code, reason)
	}
	if s.humanWatchCancel == nil {
		return s.refuseLocked(req.Op, codeUnavailable, "human input watch is unavailable")
	}
	if err := s.ensureInputLocked(ctx); err != nil {
		return s.refusalFromErrorLocked(req.Op, err)
	}

	actions := make([]proto.PersonaControlAction, 0, len(req.Actions)+1)
	if req.Action != nil {
		actions = append(actions, *req.Action)
	}
	actions = append(actions, req.Actions...)
	if len(actions) == 0 {
		return s.refuseLocked(req.Op, codeInvalidRequest, "no action")
	}

	key := treeKey(req.Session, s.lease.target)
	state := s.trees[key]
	lookup := func(ref string) (proto.PersonaControlElement, bool) {
		if state == nil {
			return proto.PersonaControlElement{}, false
		}
		for i := range state.elements {
			if state.elements[i].Ref == ref {
				return state.elements[i], true
			}
		}
		return proto.PersonaControlElement{}, false
	}
	accepted := 0
	abort := func(res proto.PersonaControlResult) proto.PersonaControlResult {
		res.Accepted = accepted
		if s.controller != nil {
			mods, buttons := s.controller.safeRelease(ctx)
			if len(mods) > 0 {
				res.ReleasedModifiers = mods
			}
			if len(buttons) > 0 {
				res.ReleasedButtons = buttons
			}
			if len(mods) > 0 || len(buttons) > 0 {
				res.SafeReleased = true
			}
		}
		return res
	}
	for i := range actions {
		act := actions[i]
		if code, reason := s.checkLiveSafetyLocked(ctx); code != "" {
			return abort(s.refuseLocked(req.Op, code, reason))
		}
		if ref := strings.TrimSpace(act.Ref); ref != "" {
			if state == nil || state.tree == nil {
				return abort(s.refuseLocked(req.Op, codeElementNotFound, "no semantic tree for target"))
			}
			if req.TreeRevision != 0 && req.TreeRevision != state.tree.Revision {
				return abort(s.refuseLocked(req.Op, codeTreeStale, "tree_revision does not match the current tree"))
			}
			if s.lease.treeRev != 0 && req.TreeRevision != 0 && req.TreeRevision != s.lease.treeRev {
				return abort(s.refuseLocked(req.Op, codeTreeStale, "tree_revision does not match the lease"))
			}
			if _, ok := lookup(ref); !ok {
				return abort(s.refuseLocked(req.Op, codeElementNotFound, "element not found: "+ref))
			}
		}
		if err := s.controller.execute(ctx, act, lookup); err != nil {
			return abort(s.refusalFromErrorLocked(req.Op, err))
		}
		accepted++
	}
	return proto.PersonaControlResult{
		OK:               true,
		Op:               req.Op,
		LeaseEpoch:       s.lease.epoch,
		HumanEpoch:       s.humanEpoch,
		ApprovalRevision: s.lease.approval,
		TreeRevision:     s.lease.treeRev,
		Accepted:         accepted,
		QueueDepth:       len(actions),
	}
}

func (s *server) handlePreemptLocked(ctx context.Context, req proto.PersonaControlRequest) proto.PersonaControlResult {
	var mods, buttons []string
	if s.controller != nil {
		mods, buttons = s.controller.safeRelease(ctx)
	}
	if s.lease != nil {
		s.closedEpoch = s.lease.epoch
		s.deleteSessionTreesLocked(s.lease.owner)
		s.lease = nil
	}
	if req.Session != "" {
		s.deleteSessionTreesLocked(req.Session)
	}
	s.humanEpoch++
	return proto.PersonaControlResult{
		OK:                true,
		Op:                req.Op,
		HumanEpoch:        s.humanEpoch,
		ReleasedModifiers: mods,
		ReleasedButtons:   buttons,
		SafeReleased:      true,
	}
}

func (s *server) handleReconnectLocked(ctx context.Context, req proto.PersonaControlRequest) proto.PersonaControlResult {
	var mods, buttons []string
	if s.controller != nil {
		mods, buttons = s.controller.safeRelease(ctx)
	}
	if s.lease != nil {
		s.closedEpoch = s.lease.epoch
		s.deleteSessionTreesLocked(s.lease.owner)
		s.lease = nil
	}
	if req.Session != "" {
		s.deleteSessionTreesLocked(req.Session)
	}
	return proto.PersonaControlResult{
		OK:                true,
		Op:                req.Op,
		LeaseEpoch:        req.LeaseEpoch,
		HumanEpoch:        s.humanEpoch,
		ReleasedModifiers: mods,
		ReleasedButtons:   buttons,
		SafeReleased:      true,
	}
}

func (s *server) handleReleaseLocked(ctx context.Context, req proto.PersonaControlRequest, closeSession bool) proto.PersonaControlResult {
	var mods, buttons []string
	if s.controller != nil {
		mods, buttons = s.controller.safeRelease(ctx)
	}
	if s.lease != nil && (closeSession || req.LeaseEpoch == 0 || req.LeaseEpoch == s.lease.epoch) {
		s.closedEpoch = s.lease.epoch
		s.deleteSessionTreesLocked(s.lease.owner)
		s.lease = nil
	}
	if closeSession || s.lease == nil {
		if req.Session != "" {
			s.deleteSessionTreesLocked(req.Session)
		}
	}
	if closeSession {
		s.stopHumanWatchLocked()
		s.closeInputLocked(ctx)
	}
	return proto.PersonaControlResult{
		OK:                true,
		Op:                req.Op,
		LeaseEpoch:        s.leaseEpochLocked(),
		HumanEpoch:        s.humanEpoch,
		ReleasedModifiers: mods,
		ReleasedButtons:   buttons,
		SafeReleased:      true,
	}
}

func (s *server) handleSafeReleaseLocked(ctx context.Context, req proto.PersonaControlRequest) proto.PersonaControlResult {
	var mods, buttons []string
	if s.controller != nil {
		var keys []string
		button := ""
		if req.Action != nil {
			keys = req.Action.Modifiers
			button = req.Action.Button
		}
		mods, buttons = s.controller.releaseSpecific(ctx, keys, button)
	}
	sort.Strings(mods)
	sort.Strings(buttons)
	return proto.PersonaControlResult{
		OK:                true,
		Op:                req.Op,
		LeaseEpoch:        s.leaseEpochLocked(),
		HumanEpoch:        s.humanEpoch,
		ReleasedModifiers: mods,
		ReleasedButtons:   buttons,
		SafeReleased:      true,
	}
}
