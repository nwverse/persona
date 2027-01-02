package wincontrol

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type fakePlatform struct {
	mu sync.Mutex

	caps      capabilities
	tree      treeSnapshot
	treeErr   error
	screen    screenSnapshot
	screenErr error
	lock      lockState
	lockErr   error
	input     inputBackend
	inputErr  error

	capsCalls     int
	treeCalls     int
	screenCalls   int
	lockCalls     int
	inputCalls    int
	watchCalls    int
	watchErr      error
	humanCallback func()

	syncOldOnWatch        bool
	previousHumanCallback func()
	syncOldFired          int
}

func newFakePlatform() *fakePlatform {
	return &fakePlatform{
		caps:  capabilities{Available: true, DisplayBackend: "windows-uia", Accessibility: "granted", Consent: "not_required"},
		lock:  lockState{Known: true, Locked: false},
		input: newFakeInputBackend(),
		tree: treeSnapshot{
			App: "TextEdit",
			Roots: []rawNode{
				{Role: "push button", Name: "Save", Identifier: "save", Enabled: true, X: 10, Y: 10, Width: 80, Height: 24},
				{Role: "text", Name: "Name", Identifier: "name", Enabled: true, Focused: true, X: 10, Y: 50, Width: 120, Height: 24},
			},
		},
	}
}

func (f *fakePlatform) capabilities(context.Context) capabilities {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.capsCalls++
	return f.caps
}

func (f *fakePlatform) Tree(context.Context, target) (treeSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.treeCalls++
	return f.tree, f.treeErr
}

func (f *fakePlatform) Screen(context.Context) (screenSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.screenCalls++
	snapshot := screenSnapshot{
		Apps:    append([]proto.PersonaControlScreenApp(nil), f.screen.Apps...),
		Windows: append([]proto.PersonaControlScreenWindow(nil), f.screen.Windows...),
	}
	return snapshot, f.screenErr
}

func (f *fakePlatform) Lock(context.Context) (lockState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lockCalls++
	return f.lock, f.lockErr
}

func (f *fakePlatform) Input(context.Context) (inputBackend, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inputCalls++
	if f.inputErr != nil {
		return nil, f.inputErr
	}
	return f.input, nil
}

func (f *fakePlatform) WatchHumanInput(_ context.Context, onHuman func()) error {
	f.mu.Lock()
	f.watchCalls++
	if f.watchErr != nil {
		f.mu.Unlock()
		return f.watchErr
	}
	old := f.humanCallback
	f.previousHumanCallback = old
	f.humanCallback = onHuman
	syncOld := f.syncOldOnWatch
	if syncOld && old != nil {
		f.syncOldFired++
	}
	f.mu.Unlock()
	if syncOld && old != nil {
		// Simulate an old dispatcher goroutine that invokes its callback synchronously before exiting while the
		// replacement watcher is being installed.
		old()
	}
	return nil
}

func (f *fakePlatform) emitHumanInput() {
	f.mu.Lock()
	callback := f.humanCallback
	f.mu.Unlock()
	if callback != nil {
		callback()
	}
}

func (f *fakePlatform) emitPreviousHumanInput() {
	f.mu.Lock()
	callback := f.previousHumanCallback
	f.mu.Unlock()
	if callback != nil {
		callback()
	}
}

func (f *fakePlatform) setSyncOldOnWatch(sync bool) {
	f.mu.Lock()
	f.syncOldOnWatch = sync
	f.mu.Unlock()
}

func (f *fakePlatform) syncOldFiredCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.syncOldFired
}

func (f *fakePlatform) setWatchErr(err error) {
	f.mu.Lock()
	f.watchErr = err
	f.mu.Unlock()
}

func (f *fakePlatform) setCaps(caps capabilities) {
	f.mu.Lock()
	f.caps = caps
	f.mu.Unlock()
}

func (f *fakePlatform) setTree(tree treeSnapshot, err error) {
	f.mu.Lock()
	f.tree, f.treeErr = tree, err
	f.mu.Unlock()
}

func (f *fakePlatform) setScreen(snapshot screenSnapshot, err error) {
	f.mu.Lock()
	f.screen, f.screenErr = snapshot, err
	f.mu.Unlock()
}

func (f *fakePlatform) setLock(lock lockState, err error) {
	f.mu.Lock()
	f.lock, f.lockErr = lock, err
	f.mu.Unlock()
}

func (f *fakePlatform) setInputErr(err error) {
	f.mu.Lock()
	f.inputErr = err
	f.mu.Unlock()
}

func (f *fakePlatform) counts() (caps, tree, screen, lock, input int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.capsCalls, f.treeCalls, f.screenCalls, f.lockCalls, f.inputCalls
}

func (f *fakePlatform) inputEvents() []string {
	backend, ok := f.input.(*fakeInputBackend)
	if !ok {
		return nil
	}
	_, _, events, _ := backend.snapshot()
	return events
}

func (f *fakePlatform) inputDown() ([]string, []string) {
	backend, ok := f.input.(*fakeInputBackend)
	if !ok {
		return nil, nil
	}
	keys, buttons, _, _ := backend.snapshot()
	return keys, buttons
}

type wireClient struct {
	t      *testing.T
	conn   net.Conn
	reader *bufio.Reader
	nextID int64
}

func dialWireClient(t *testing.T, p platform) *wireClient {
	t.Helper()
	host := newHostWithPlatform(p)
	conn, err := host.DialControl(context.Background())
	if err != nil {
		t.Fatalf("DialControl: %v", err)
	}
	client := &wireClient{t: t, conn: conn, reader: bufio.NewReader(conn)}
	line, err := client.reader.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read hello: %v", err)
	}
	var hello wireHello
	if err := json.Unmarshal(line, &hello); err != nil {
		t.Fatalf("decode hello: %v", err)
	}
	if hello.Type != "hello" || hello.ProtocolVersion != protocolVersion {
		t.Fatalf("hello = %+v", hello)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return client
}

func (c *wireClient) call(req proto.PersonaControlRequest) proto.PersonaControlResult {
	c.t.Helper()
	c.nextID++
	raw, err := json.Marshal(wireRequest{Type: "request", ID: c.nextID, PersonaControlRequest: req})
	if err != nil {
		c.t.Fatalf("marshal request: %v", err)
	}
	if _, err := c.conn.Write(append(raw, '\n')); err != nil {
		c.t.Fatalf("write request: %v", err)
	}
	line, err := c.reader.ReadBytes('\n')
	if err != nil {
		c.t.Fatalf("read response: %v", err)
	}
	var resp wireResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		c.t.Fatalf("decode response: %v", err)
	}
	if resp.ID != c.nextID {
		c.t.Fatalf("response id %d != %d", resp.ID, c.nextID)
	}
	if resp.Error != "" {
		c.t.Fatalf("wire error: %s", resp.Error)
	}
	return resp.PersonaControlResult
}

func TestHostStatusCapabilitiesNoSideEffects(t *testing.T) {
	p := newFakePlatform()
	p.setCaps(capabilities{Available: true, DisplayBackend: "windows-uia", Accessibility: "granted", Consent: "not_required"})
	host := newHostWithPlatform(p)
	status := host.ControlStatus(context.Background())
	if !status.Available || status.Backend != backendName || status.ProtocolVersion != protocolVersion ||
		status.Accessibility != "granted" || status.DisplayBackend != "windows-uia" || status.Consent != "not_required" {
		t.Fatalf("status = %+v", status)
	}
	caps, tree, screen, lock, input := p.counts()
	if caps != 1 || tree != 0 || screen != 0 || lock != 0 || input != 0 {
		t.Fatalf("status performed side effects: caps=%d tree=%d screen=%d lock=%d input=%d", caps, tree, screen, lock, input)
	}

	p.setCaps(capabilities{Available: true, DisplayBackend: "windows-uia", Accessibility: "missing", Consent: "not_required"})
	status = host.ControlStatus(context.Background())
	if !status.Available || status.DisplayBackend != "windows-uia" || status.Consent != "not_required" || status.Accessibility != "missing" {
		t.Fatalf("secondary status = %+v", status)
	}

	p.setCaps(capabilities{Available: false, DisplayBackend: "unavailable", Accessibility: "missing", Consent: "unavailable", LastError: "no interactive Windows desktop session"})
	status = host.ControlStatus(context.Background())
	if status.Available || status.DisplayBackend != "unavailable" || !strings.Contains(string(status.LastError), "no interactive Windows desktop session") {
		t.Fatalf("unavailable status = %+v", status)
	}
	if _, err := host.DialControl(context.Background()); !errors.Is(err, errUnavailable) {
		t.Fatalf("DialControl on unavailable host = %v", err)
	}
	if p.inputCalls != 0 {
		t.Fatalf("DialControl triggered input side effects: %d", p.inputCalls)
	}
}

func TestServerProtocolLeaseTreeActPreemptRelease(t *testing.T) {
	p := newFakePlatform()
	client := dialWireClient(t, p)

	status := client.call(proto.PersonaControlRequest{Op: "status"})
	if !status.OK || status.Status == nil || !status.Status.Available || status.Status.DisplayBackend != "windows-uia" || status.Status.Consent != "not_required" {
		t.Fatalf("status = %+v", status)
	}

	lease := client.call(proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1})
	if !lease.OK || lease.LeaseEpoch != 1 {
		t.Fatalf("open_lease = %+v", lease)
	}

	tree1 := client.call(proto.PersonaControlRequest{Op: "tree", Session: "s1", App: "TextEdit"})
	if !tree1.OK || tree1.Tree == nil || tree1.Tree.Revision != 1 || len(tree1.Tree.Elements) != 2 || len(tree1.Tree.Changed) != 2 {
		t.Fatalf("tree1 = %+v", tree1)
	}
	ref := tree1.Tree.Elements[0].Ref
	if !strings.HasPrefix(ref, "e_") {
		t.Fatalf("tree ref = %q", ref)
	}
	tree2 := client.call(proto.PersonaControlRequest{Op: "tree", Session: "s1", App: "TextEdit"})
	if !tree2.OK || tree2.Tree.Revision != 2 || len(tree2.Tree.Changed) != 0 || len(tree2.Tree.Removed) != 0 {
		t.Fatalf("tree2 = %+v", tree2)
	}

	act := client.call(proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: 1, ApprovalRevision: 1, TreeRevision: 2,
		Action: &proto.PersonaControlAction{Op: "click", Ref: ref},
	})
	if !act.OK {
		t.Fatalf("act click = %+v", act)
	}
	events := strings.Join(p.inputEvents(), " ")
	if !strings.Contains(events, "move:50,22") || !strings.Contains(events, "buttondown:left") || !strings.Contains(events, "buttonup:left") {
		t.Fatalf("click events = %s", events)
	}

	down := client.call(proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: 1, ApprovalRevision: 1, TreeRevision: 2,
		Action: &proto.PersonaControlAction{Op: "key_down", Key: "ctrl", Modifiers: []string{"ctrl"}},
	})
	if !down.OK {
		t.Fatalf("key_down = %+v", down)
	}
	down2 := client.call(proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: 1, ApprovalRevision: 1, TreeRevision: 2,
		Action: &proto.PersonaControlAction{Op: "key_down", Key: "shift", Modifiers: []string{"shift"}},
	})
	if !down2.OK {
		t.Fatalf("key_down shift = %+v", down2)
	}
	if keys, _ := p.inputDown(); strings.Join(keys, ",") != "ctrl,shift" {
		t.Fatalf("held keys before preempt = %v", keys)
	}
	preempt := client.call(proto.PersonaControlRequest{Op: "preempt", Session: "s1"})
	if !preempt.OK || !preempt.SafeReleased || strings.Join(preempt.ReleasedModifiers, ",") != "ctrl,shift" || preempt.HumanEpoch != 1 {
		t.Fatalf("preempt = %+v", preempt)
	}
	if keys, buttons := p.inputDown(); len(keys) != 0 || len(buttons) != 0 {
		t.Fatalf("sticky input after preempt: %v %v", keys, buttons)
	}
	stale := client.call(proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: 1, ApprovalRevision: 1, TreeRevision: 2,
		Action: &proto.PersonaControlAction{Op: "click", X: 1, Y: 1},
	})
	if stale.OK || stale.Code != codeStaleEpoch {
		t.Fatalf("stale act after preempt = %+v", stale)
	}

	lease2 := client.call(proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 2, MinEpoch: 2})
	if !lease2.OK || lease2.LeaseEpoch != 2 {
		t.Fatalf("second lease = %+v", lease2)
	}
	release := client.call(proto.PersonaControlRequest{Op: "release", Session: "s1", LeaseEpoch: 2})
	if !release.OK || !release.SafeReleased {
		t.Fatalf("release = %+v", release)
	}
	closeRes := client.call(proto.PersonaControlRequest{Op: "close", Session: "s1", LeaseEpoch: 2})
	if !closeRes.OK || !closeRes.SafeReleased {
		t.Fatalf("close = %+v", closeRes)
	}
	if backend, ok := p.input.(*fakeInputBackend); !ok {
		t.Fatal("missing fake backend")
	} else {
		backend.mu.Lock()
		closed := backend.closed
		backend.mu.Unlock()
		if !closed {
			t.Fatal("close did not close the input backend")
		}
	}
}

func TestServerProtocolBusyMismatchStaleTreeAndRef(t *testing.T) {
	p := newFakePlatform()
	client := dialWireClient(t, p)
	lease := client.call(proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1})
	if !lease.OK {
		t.Fatalf("open_lease = %+v", lease)
	}
	busy := client.call(proto.PersonaControlRequest{Op: "open_lease", Session: "s2", App: "TextEdit", ApprovalRevision: 1})
	if busy.OK || busy.Code != codeLeaseBusy || busy.LeaseEpoch != 1 {
		t.Fatalf("busy lease = %+v", busy)
	}
	renew := client.call(proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1, MinEpoch: 1})
	if !renew.OK || renew.LeaseEpoch != 1 {
		t.Fatalf("renew = %+v", renew)
	}
	tree := client.call(proto.PersonaControlRequest{Op: "tree", Session: "s1", App: "TextEdit"})
	if !tree.OK || tree.Tree == nil {
		t.Fatalf("tree = %+v", tree)
	}

	wrongTree := client.call(proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: 1, ApprovalRevision: 1, TreeRevision: 99,
		Action: &proto.PersonaControlAction{Op: "click", Ref: tree.Tree.Elements[0].Ref},
	})
	if wrongTree.OK || wrongTree.Code != codeTreeStale {
		t.Fatalf("wrong tree revision = %+v", wrongTree)
	}
	wrongTarget := client.call(proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "Other", LeaseEpoch: 1, ApprovalRevision: 1, TreeRevision: tree.Tree.Revision,
		Action: &proto.PersonaControlAction{Op: "click", X: 1, Y: 1},
	})
	if wrongTarget.OK || wrongTarget.Code != codeTargetMismatch {
		t.Fatalf("wrong target = %+v", wrongTarget)
	}
	missingRef := client.call(proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: 1, ApprovalRevision: 1, TreeRevision: tree.Tree.Revision,
		Action: &proto.PersonaControlAction{Op: "click", Ref: "e_missing"},
	})
	if missingRef.OK || missingRef.Code != codeElementNotFound {
		t.Fatalf("missing ref = %+v", missingRef)
	}
	staleEpoch := client.call(proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: 2, ApprovalRevision: 1, TreeRevision: tree.Tree.Revision,
		Action: &proto.PersonaControlAction{Op: "click", X: 1, Y: 1},
	})
	if staleEpoch.OK || staleEpoch.Code != codeStaleEpoch {
		t.Fatalf("stale epoch = %+v", staleEpoch)
	}

	reconnect := client.call(proto.PersonaControlRequest{Op: "reconnect", Session: "s1", LeaseEpoch: 1})
	if !reconnect.OK {
		t.Fatalf("reconnect = %+v", reconnect)
	}
	afterReconnect := client.call(proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: 1, ApprovalRevision: 1, TreeRevision: tree.Tree.Revision,
		Action: &proto.PersonaControlAction{Op: "click", X: 1, Y: 1},
	})
	if afterReconnect.OK || afterReconnect.Code != codeStaleEpoch {
		t.Fatalf("act after reconnect = %+v", afterReconnect)
	}

	lease2 := client.call(proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 3})
	if !lease2.OK || lease2.LeaseEpoch != 2 {
		t.Fatalf("lease2 = %+v", lease2)
	}
	staleRelease := client.call(proto.PersonaControlRequest{Op: "release", Session: "s1", LeaseEpoch: 1})
	if !staleRelease.OK {
		t.Fatalf("stale release = %+v", staleRelease)
	}
	actAfterStaleRelease := client.call(proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: 2, ApprovalRevision: 3,
		Action: &proto.PersonaControlAction{Op: "click", X: 5, Y: 5},
	})
	if !actAfterStaleRelease.OK {
		t.Fatalf("stale release cleared newer lease: %+v", actAfterStaleRelease)
	}
}

func TestServerProtocolUnavailableAndInputError(t *testing.T) {
	p := newFakePlatform()
	p.setCaps(capabilities{Available: false, DisplayBackend: "unavailable", Accessibility: "missing", Consent: "unavailable", LastError: "no interactive Windows desktop session"})
	host := newHostWithPlatform(p)
	if _, err := host.DialControl(context.Background()); !errors.Is(err, errUnavailable) {
		t.Fatalf("DialControl unavailable = %v", err)
	}

	p = newFakePlatform()
	p.setInputErr(errUnavailable)
	client := dialWireClient(t, p)
	res := client.call(proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1})
	if res.OK || res.Code != codeUnavailable {
		t.Fatalf("input unavailable = %+v", res)
	}
	if _, _, _, _, input := p.counts(); input != 1 {
		t.Fatalf("input calls = %d, want 1", input)
	}
	if len(p.inputEvents()) != 0 {
		t.Fatalf("input failure emitted input events: %v", p.inputEvents())
	}
	// A later attempt can retry and succeed once the input backend is available.
	p.setInputErr(nil)
	retry := client.call(proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1})
	if !retry.OK {
		t.Fatalf("retry after input failure = %+v", retry)
	}

	p2 := newFakePlatform()
	p2.setInputErr(actionErr(codeUnavailable, "input backend failed"))
	client2 := dialWireClient(t, p2)
	unavailable := client2.call(proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1})
	if unavailable.OK || unavailable.Code != codeUnavailable {
		t.Fatalf("action error input unavailable = %+v", unavailable)
	}
}

func TestServerProtocolProtectedTargetsAndScreen(t *testing.T) {
	p := newFakePlatform()
	client := dialWireClient(t, p)

	protectedApps := []string{
		"consent.exe",
		"credentialuibroker.exe",
		"logonui.exe",
		"lockapp.exe",
		"smartscreen.exe",
		"lsass.exe",
		"1Password",
		"Bitwarden",
		"KeePass",
		"SystemSettings.exe",
	}
	for _, app := range protectedApps {
		res := client.call(proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: app, ApprovalRevision: 1})
		if res.OK || res.Code != codeProtected {
			t.Fatalf("protected app %q open_lease = %+v", app, res)
		}
		tree := client.call(proto.PersonaControlRequest{Op: "tree", Session: "s1", App: app})
		if tree.OK || tree.Code != codeProtected {
			t.Fatalf("protected app %q tree = %+v", app, tree)
		}
	}
	if _, _, _, _, input := p.counts(); input != 0 {
		t.Fatalf("protected targets triggered input acquisition: %d", input)
	}

	p.setLock(lockState{Locked: true, Known: true}, nil)
	if res := client.call(proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1}); res.OK || res.Code != codeProtected || !strings.Contains(res.Reason, "locked") {
		t.Fatalf("locked open_lease = %+v", res)
	}
	if res := client.call(proto.PersonaControlRequest{Op: "screen", Session: "s1"}); res.OK || res.Code != codeProtected {
		t.Fatalf("locked screen = %+v", res)
	}
	p.setLock(lockState{Known: false}, nil)
	if res := client.call(proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1}); res.OK || res.Code != codeProtected || !strings.Contains(res.Reason, "could not be verified") {
		t.Fatalf("unknown lock open_lease = %+v", res)
	}
	p.setLock(lockState{Known: true, Locked: false}, nil)

	p.setScreen(screenSnapshot{Windows: []proto.PersonaControlScreenWindow{{AppName: "consent.exe", Title: "User Account Control", OnScreen: true}}}, nil)
	if res := client.call(proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1}); res.OK || res.Code != codeProtected || !strings.Contains(res.Reason, "consent.exe") {
		t.Fatalf("protected window open_lease = %+v", res)
	}
	if res := client.call(proto.PersonaControlRequest{Op: "screen", Session: "s1"}); res.OK || res.Code != codeProtected {
		t.Fatalf("protected window screen = %+v", res)
	}
	p.setScreen(screenSnapshot{Apps: []proto.PersonaControlScreenApp{{Name: "1Password.exe", Bundle: "1Password.exe", Running: true, Active: true}}}, nil)
	if res := client.call(proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1}); res.OK || res.Code != codeProtected {
		t.Fatalf("active protected app open_lease = %+v", res)
	}
	// A background password manager with no active window must not block benign apps.
	p.setScreen(screenSnapshot{Apps: []proto.PersonaControlScreenApp{{Name: "keepass.exe", Bundle: "keepass.exe", Running: true}}}, nil)
	if res := client.call(proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1}); !res.OK {
		t.Fatalf("background password manager blocked benign app: %+v", res)
	}
	p.setTree(treeSnapshot{App: "1Password.exe", Roots: []rawNode{{Role: "push button", Name: "Unlock"}}}, nil)
	if res := client.call(proto.PersonaControlRequest{Op: "tree", Session: "s1", App: "TextEdit"}); res.OK || res.Code != codeProtected {
		t.Fatalf("protected tree source = %+v", res)
	}
}

func TestServerProtocolDisconnectReleasesHeldInput(t *testing.T) {
	p := newFakePlatform()
	client := dialWireClient(t, p)
	if res := client.call(proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1}); !res.OK {
		t.Fatalf("open_lease = %+v", res)
	}
	if res := client.call(proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: 1, ApprovalRevision: 1,
		Action: &proto.PersonaControlAction{Op: "key_down", Key: "ctrl", Modifiers: []string{"ctrl"}},
	}); !res.OK {
		t.Fatalf("key_down = %+v", res)
	}
	if keys, _ := p.inputDown(); strings.Join(keys, ",") != "ctrl" {
		t.Fatalf("held keys before disconnect = %v", keys)
	}
	_ = client.conn.Close()
	backend, ok := p.input.(*fakeInputBackend)
	if !ok {
		t.Fatal("missing fake input backend")
	}
	select {
	case <-backend.closedSignal():
	case <-time.After(2 * time.Second):
		t.Fatal("disconnect did not close the input session")
	}
	if keys, buttons := p.inputDown(); len(keys) != 0 || len(buttons) != 0 {
		t.Fatalf("disconnect left sticky input: keys=%v buttons=%v", keys, buttons)
	}
}

func TestServerConcurrentStatusTreeAndActRace(t *testing.T) {
	p := newFakePlatform()
	srv := newServer(p)
	ctx := context.Background()
	open := srv.handle(ctx, proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1})
	if !open.OK {
		t.Fatalf("open_lease = %+v", open)
	}
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 12; i++ {
				switch (id + i) % 3 {
				case 0:
					res := srv.handle(ctx, proto.PersonaControlRequest{Op: "status"})
					if !res.OK || res.Status == nil {
						t.Errorf("status = %+v", res)
					}
				case 1:
					res := srv.handle(ctx, proto.PersonaControlRequest{Op: "tree", Session: "s1", App: "TextEdit"})
					if !res.OK || res.Tree == nil {
						t.Errorf("tree = %+v", res)
					}
				case 2:
					res := srv.handle(ctx, proto.PersonaControlRequest{
						Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: 1, ApprovalRevision: 1,
						Action: &proto.PersonaControlAction{Op: "click", X: 5, Y: 5},
					})
					if !res.OK {
						t.Errorf("act = %+v", res)
					}
				}
			}
		}(worker)
	}
	wg.Wait()
}
func TestScreenEnumerationFailureFailsClosed(t *testing.T) {
	p := newFakePlatform()
	srv := newServer(p)
	ctx := context.Background()
	lease := srv.handle(ctx, proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1})
	if !lease.OK {
		t.Fatalf("open_lease = %+v", lease)
	}

	p.setLock(lockState{Known: false}, nil)
	act := srv.handle(ctx, proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: lease.LeaseEpoch, ApprovalRevision: 1,
		Action: &proto.PersonaControlAction{Op: "click", X: 5, Y: 5},
	})
	if act.OK || act.Code != codeProtected {
		t.Fatalf("act with unknown lock = %+v", act)
	}
	if len(p.inputEvents()) != 0 {
		t.Fatalf("unknown lock emitted input: %v", p.inputEvents())
	}
	p.setLock(lockState{Known: true, Locked: false}, nil)

	cases := []struct {
		name string
		err  error
	}{
		{"partial UI Automation enumeration failure", errors.New("accessibility window state failed: connection closed")},
		{"truncated window list", errors.New("window enumeration truncated: more than 128 windows")},
		{"unavailable screen source", fmt.Errorf("%w: screen snapshot is unavailable", errUnavailable)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p.setScreen(screenSnapshot{}, tc.err)
			before := len(p.inputEvents())
			act := srv.handle(ctx, proto.PersonaControlRequest{
				Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: lease.LeaseEpoch, ApprovalRevision: 1,
				Action: &proto.PersonaControlAction{Op: "click", X: 5, Y: 5},
			})
			if act.OK {
				t.Fatalf("act with failed screen enumeration allowed: %+v", act)
			}
			open := srv.handle(ctx, proto.PersonaControlRequest{Op: "open_lease", Session: "s2", App: "TextEdit", ApprovalRevision: 1})
			if open.OK {
				t.Fatalf("open_lease with failed screen enumeration allowed: %+v", open)
			}
			screen := srv.handle(ctx, proto.PersonaControlRequest{Op: "screen", Session: "s1"})
			if screen.OK {
				t.Fatalf("screen op with failed enumeration allowed: %+v", screen)
			}
			tree := srv.handle(ctx, proto.PersonaControlRequest{Op: "tree", Session: "s1", App: "TextEdit"})
			if tree.OK {
				t.Fatalf("tree op with failed screen enumeration allowed: %+v", tree)
			}
			if len(p.inputEvents()) != before {
				t.Fatalf("failed enumeration emitted input: before=%d after=%d", before, len(p.inputEvents()))
			}
		})
	}
}

func TestServerTreeCacheCleanupAndEviction(t *testing.T) {
	p := newFakePlatform()
	srv := newServer(p)
	ctx := context.Background()

	lease := srv.handle(ctx, proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1})
	if !lease.OK {
		t.Fatalf("open_lease = %+v", lease)
	}
	if res := srv.handle(ctx, proto.PersonaControlRequest{Op: "tree", Session: "s1", App: "TextEdit"}); !res.OK {
		t.Fatalf("tree = %+v", res)
	}
	if len(srv.trees) != 1 || len(srv.treeOrder) != 1 {
		t.Fatalf("tree cache after read: trees=%d order=%d", len(srv.trees), len(srv.treeOrder))
	}
	if res := srv.handle(ctx, proto.PersonaControlRequest{Op: "release", Session: "s1", LeaseEpoch: lease.LeaseEpoch}); !res.OK {
		t.Fatalf("release = %+v", res)
	}
	if len(srv.trees) != 0 || len(srv.treeOrder) != 0 {
		t.Fatalf("release did not clean tree cache: trees=%d order=%d", len(srv.trees), len(srv.treeOrder))
	}

	lease2 := srv.handle(ctx, proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 2})
	if !lease2.OK {
		t.Fatalf("open_lease 2 = %+v", lease2)
	}
	srv.handle(ctx, proto.PersonaControlRequest{Op: "tree", Session: "s1", App: "TextEdit"})
	if res := srv.handle(ctx, proto.PersonaControlRequest{Op: "close", Session: "s1", LeaseEpoch: lease2.LeaseEpoch}); !res.OK {
		t.Fatalf("close = %+v", res)
	}
	if len(srv.trees) != 0 || len(srv.treeOrder) != 0 {
		t.Fatalf("close did not clean tree cache: trees=%d order=%d", len(srv.trees), len(srv.treeOrder))
	}

	lease3 := srv.handle(ctx, proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 3})
	if !lease3.OK {
		t.Fatalf("open_lease 3 = %+v", lease3)
	}
	srv.handle(ctx, proto.PersonaControlRequest{Op: "tree", Session: "s1", App: "TextEdit"})
	c1, c2 := net.Pipe()
	srv.conn = c1
	srv.disconnect(c1)
	_ = c1.Close()
	_ = c2.Close()
	if len(srv.trees) != 0 || len(srv.treeOrder) != 0 {
		t.Fatalf("disconnect did not clean tree cache: trees=%d order=%d", len(srv.trees), len(srv.treeOrder))
	}

	lease4 := srv.handle(ctx, proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 4})
	if !lease4.OK {
		t.Fatalf("open_lease 4 = %+v", lease4)
	}
	srv.handle(ctx, proto.PersonaControlRequest{Op: "tree", Session: "s1", App: "TextEdit"})
	srv.handle(ctx, proto.PersonaControlRequest{Op: "tree", Session: "s2", App: "TextEdit"})
	if len(srv.trees) != 2 {
		t.Fatalf("two session trees = %d", len(srv.trees))
	}
	srv.handle(ctx, proto.PersonaControlRequest{Op: "preempt", Session: "s1"})
	if len(srv.trees) != 1 {
		t.Fatalf("preempt tree cache = %d, want only s2", len(srv.trees))
	}
	for key := range srv.trees {
		if !strings.HasPrefix(key, "s2\x00") {
			t.Fatalf("preempt left other session tree %q", key)
		}
	}
	srv.handle(ctx, proto.PersonaControlRequest{Op: "close", Session: "s2"})
	if len(srv.trees) != 0 || len(srv.treeOrder) != 0 {
		t.Fatalf("close s2 did not clean tree cache: trees=%d order=%d", len(srv.trees), len(srv.treeOrder))
	}

	bounded := newServer(newFakePlatform())
	total := treeMaxTrackedKey + 4
	for i := 0; i < total; i++ {
		res := bounded.handle(ctx, proto.PersonaControlRequest{Op: "tree", Session: fmt.Sprintf("sess-%d", i), App: "TextEdit"})
		if !res.OK {
			t.Fatalf("bounded tree %d = %+v", i, res)
		}
	}
	if len(bounded.trees) != treeMaxTrackedKey || len(bounded.treeOrder) != treeMaxTrackedKey {
		t.Fatalf("bounded tree cache = %d/%d, want %d", len(bounded.trees), len(bounded.treeOrder), treeMaxTrackedKey)
	}
	if _, ok := bounded.trees[treeKey("sess-0", target{App: "TextEdit"})]; ok {
		t.Fatal("oldest tree key was not evicted")
	}
	latest := treeKey(fmt.Sprintf("sess-%d", total-1), target{App: "TextEdit"})
	if _, ok := bounded.trees[latest]; !ok {
		t.Fatal("latest tree key missing after eviction")
	}
}
func TestServerReleasePathsUseIndependentContext(t *testing.T) {
	p := newFakePlatform()
	backend, ok := p.input.(*fakeInputBackend)
	if !ok {
		t.Fatal("missing fake input backend")
	}
	backend.rejectCancelled = true
	srv := newServer(p)
	ctx := context.Background()

	lease := srv.handle(ctx, proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1})
	if !lease.OK {
		t.Fatalf("open_lease = %+v", lease)
	}
	if down := srv.handle(ctx, proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: lease.LeaseEpoch, ApprovalRevision: 1,
		Action: &proto.PersonaControlAction{Op: "key_down", Key: "ctrl", Modifiers: []string{"ctrl"}},
	}); !down.OK {
		t.Fatalf("key_down = %+v", down)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	preempt := srv.handle(cancelled, proto.PersonaControlRequest{Op: "preempt", Session: "s1"})
	if !preempt.OK || !preempt.SafeReleased || strings.Join(preempt.ReleasedModifiers, ",") != "ctrl" {
		t.Fatalf("preempt with cancelled context = %+v", preempt)
	}
	if keys, buttons := p.inputDown(); len(keys) != 0 || len(buttons) != 0 {
		t.Fatalf("cancelled preempt left sticky input: keys=%v buttons=%v", keys, buttons)
	}

	lease2 := srv.handle(ctx, proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 2})
	if !lease2.OK {
		t.Fatalf("open_lease 2 = %+v", lease2)
	}
	if down := srv.handle(ctx, proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: lease2.LeaseEpoch, ApprovalRevision: 2,
		Action: &proto.PersonaControlAction{Op: "button_down", Button: "left"},
	}); !down.OK {
		t.Fatalf("button_down = %+v", down)
	}
	cancelled2, cancel2 := context.WithCancel(ctx)
	cancel2()
	closeRes := srv.handle(cancelled2, proto.PersonaControlRequest{Op: "close", Session: "s1", LeaseEpoch: lease2.LeaseEpoch})
	if !closeRes.OK || !closeRes.SafeReleased || strings.Join(closeRes.ReleasedButtons, ",") != "left" {
		t.Fatalf("close with cancelled context = %+v", closeRes)
	}
	if keys, buttons := p.inputDown(); len(keys) != 0 || len(buttons) != 0 {
		t.Fatalf("cancelled close left sticky input: keys=%v buttons=%v", keys, buttons)
	}
}

type mutatingInputBackend struct {
	*fakeInputBackend
	onMove    func()
	onKeyDown func(key string)
}

func (m *mutatingInputBackend) Move(ctx context.Context, x, y int) error {
	err := m.fakeInputBackend.Move(ctx, x, y)
	if m.onMove != nil {
		m.onMove()
	}
	return err
}

func (m *mutatingInputBackend) Key(ctx context.Context, key string, down bool) error {
	err := m.fakeInputBackend.Key(ctx, key, down)
	if down && m.onKeyDown != nil {
		m.onKeyDown(key)
	}
	return err
}

func openActLease(t *testing.T, srv *server) int64 {
	t.Helper()
	lease := srv.handle(context.Background(), proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1})
	if !lease.OK {
		t.Fatalf("open_lease = %+v", lease)
	}
	return lease.LeaseEpoch
}

func TestServerActExecutesAllActionsInOrder(t *testing.T) {
	t.Run("plural actions", func(t *testing.T) {
		p := newFakePlatform()
		srv := newServer(p)
		epoch := openActLease(t, srv)
		res := srv.handle(context.Background(), proto.PersonaControlRequest{
			Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: epoch, ApprovalRevision: 1,
			Actions: []proto.PersonaControlAction{
				{Op: "click", X: 10, Y: 20},
				{Op: "click", X: 30, Y: 40},
			},
		})
		if !res.OK || res.Accepted != 2 || res.QueueDepth != 2 {
			t.Fatalf("plural act = %+v", res)
		}
		events := strings.Join(p.inputEvents(), " ")
		first := strings.Index(events, "move:10,20")
		second := strings.Index(events, "move:30,40")
		if first < 0 || second < 0 || first >= second {
			t.Fatalf("plural act events out of order: %s", events)
		}
	})

	t.Run("singular then plural", func(t *testing.T) {
		p := newFakePlatform()
		srv := newServer(p)
		epoch := openActLease(t, srv)
		res := srv.handle(context.Background(), proto.PersonaControlRequest{
			Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: epoch, ApprovalRevision: 1,
			Action: &proto.PersonaControlAction{Op: "click", X: 50, Y: 60},
			Actions: []proto.PersonaControlAction{
				{Op: "click", X: 70, Y: 80},
				{Op: "click", X: 90, Y: 100},
			},
		})
		if !res.OK || res.Accepted != 3 || res.QueueDepth != 3 {
			t.Fatalf("combined act = %+v", res)
		}
		events := strings.Join(p.inputEvents(), " ")
		first := strings.Index(events, "move:50,60")
		second := strings.Index(events, "move:70,80")
		third := strings.Index(events, "move:90,100")
		if first < 0 || second < 0 || third < 0 || !(first < second && second < third) {
			t.Fatalf("combined act events out of order: %s", events)
		}
	})

	t.Run("empty action list", func(t *testing.T) {
		p := newFakePlatform()
		srv := newServer(p)
		epoch := openActLease(t, srv)
		res := srv.handle(context.Background(), proto.PersonaControlRequest{
			Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: epoch, ApprovalRevision: 1,
		})
		if res.OK || res.Code != codeInvalidRequest || res.Accepted != 0 {
			t.Fatalf("empty act = %+v", res)
		}
	})
}

func TestServerActStopsOnMidActionFailureOrProtectedScreen(t *testing.T) {
	t.Run("invalid ref stops after accepted prefix", func(t *testing.T) {
		p := newFakePlatform()
		srv := newServer(p)
		epoch := openActLease(t, srv)
		res := srv.handle(context.Background(), proto.PersonaControlRequest{
			Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: epoch, ApprovalRevision: 1,
			Actions: []proto.PersonaControlAction{
				{Op: "click", X: 10, Y: 20},
				{Op: "click", Ref: "e_missing"},
				{Op: "click", X: 30, Y: 40},
			},
		})
		if res.OK || res.Code != codeElementNotFound || res.Accepted != 1 {
			t.Fatalf("invalid ref act = %+v", res)
		}
		events := strings.Join(p.inputEvents(), " ")
		if !strings.Contains(events, "move:10,20") || strings.Contains(events, "move:30,40") {
			t.Fatalf("invalid ref act events = %s", events)
		}
	})

	t.Run("backend error stops after accepted prefix", func(t *testing.T) {
		p := newFakePlatform()
		backend := p.input.(*fakeInputBackend)
		backend.failAt = 4
		srv := newServer(p)
		epoch := openActLease(t, srv)
		res := srv.handle(context.Background(), proto.PersonaControlRequest{
			Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: epoch, ApprovalRevision: 1,
			Actions: []proto.PersonaControlAction{
				{Op: "click", X: 10, Y: 20},
				{Op: "click", X: 30, Y: 40},
			},
		})
		if res.OK || res.Code != codeUnavailable || res.Accepted != 1 {
			t.Fatalf("backend failure act = %+v", res)
		}
		events := strings.Join(p.inputEvents(), " ")
		if !strings.Contains(events, "move:10,20") || strings.Contains(events, "move:30,40") {
			t.Fatalf("backend failure events = %s", events)
		}
	})

	t.Run("protected screen stops next action", func(t *testing.T) {
		p := newFakePlatform()
		base := p.input.(*fakeInputBackend)
		mut := &mutatingInputBackend{
			fakeInputBackend: base,
			onMove: func() {
				p.setScreen(screenSnapshot{Windows: []proto.PersonaControlScreenWindow{{AppName: "consent.exe", Title: "User Account Control", OnScreen: true}}}, nil)
			},
		}
		p.mu.Lock()
		p.input = mut
		p.mu.Unlock()
		srv := newServer(p)
		epoch := openActLease(t, srv)
		res := srv.handle(context.Background(), proto.PersonaControlRequest{
			Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: epoch, ApprovalRevision: 1,
			Actions: []proto.PersonaControlAction{
				{Op: "click", X: 10, Y: 20},
				{Op: "click", X: 30, Y: 40},
			},
		})
		if res.OK || res.Code != codeProtected || res.Accepted != 1 {
			t.Fatalf("protected mid-action act = %+v", res)
		}
		_, _, rawEvents, _ := base.snapshot()
		events := strings.Join(rawEvents, " ")
		if !strings.Contains(events, "move:10,20") || strings.Contains(events, "move:30,40") {
			t.Fatalf("protected mid-action events = %s", events)
		}
	})

	t.Run("protected screen releases held input on abort", func(t *testing.T) {
		p := newFakePlatform()
		base := p.input.(*fakeInputBackend)
		mut := &mutatingInputBackend{
			fakeInputBackend: base,
			onKeyDown: func(key string) {
				if key == "ctrl" {
					p.setScreen(screenSnapshot{Windows: []proto.PersonaControlScreenWindow{{AppName: "consent.exe", Title: "User Account Control", OnScreen: true}}}, nil)
				}
			},
		}
		p.mu.Lock()
		p.input = mut
		p.mu.Unlock()
		srv := newServer(p)
		epoch := openActLease(t, srv)
		res := srv.handle(context.Background(), proto.PersonaControlRequest{
			Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: epoch, ApprovalRevision: 1,
			Actions: []proto.PersonaControlAction{
				{Op: "key_down", Key: "ctrl", Modifiers: []string{"ctrl"}},
				{Op: "click", X: 10, Y: 20},
			},
		})
		if res.OK || res.Code != codeProtected || res.Accepted != 1 || !res.SafeReleased || strings.Join(res.ReleasedModifiers, ",") != "ctrl" {
			t.Fatalf("protected abort act = %+v", res)
		}
		keys, buttons, rawEvents, _ := base.snapshot()
		if len(keys) != 0 || len(buttons) != 0 {
			t.Fatalf("protected abort left held input: keys=%v buttons=%v", keys, buttons)
		}
		if events := strings.Join(rawEvents, " "); strings.Contains(events, "move:10,20") {
			t.Fatalf("protected abort executed later action: %s", events)
		}
	})
}
func TestServerHumanInputPreemptsLease(t *testing.T) {
	p := newFakePlatform()
	srv := newServer(p)
	ctx := context.Background()
	lease := srv.handle(ctx, proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1})
	if !lease.OK {
		t.Fatalf("open_lease = %+v", lease)
	}
	if down := srv.handle(ctx, proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: lease.LeaseEpoch, ApprovalRevision: 1,
		Action: &proto.PersonaControlAction{Op: "key_down", Key: "ctrl", Modifiers: []string{"ctrl"}},
	}); !down.OK {
		t.Fatalf("key_down = %+v", down)
	}
	if keys, _ := p.inputDown(); strings.Join(keys, ",") != "ctrl" {
		t.Fatalf("held keys before human input = %v", keys)
	}
	p.emitHumanInput()
	if keys, buttons := p.inputDown(); len(keys) != 0 || len(buttons) != 0 {
		t.Fatalf("human preemption left held input: keys=%v buttons=%v", keys, buttons)
	}
	status := srv.handle(ctx, proto.PersonaControlRequest{Op: "status"})
	if !status.OK || status.Status == nil || status.Status.Arbiter != "human" || status.Status.HumanEpoch != 1 || status.Status.LeaseEpoch != 0 {
		t.Fatalf("status after human input = %+v", status)
	}
	stale := srv.handle(ctx, proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: lease.LeaseEpoch, ApprovalRevision: 1,
		Action: &proto.PersonaControlAction{Op: "click", X: 5, Y: 5},
	})
	if stale.OK || stale.Code != codeHumanPreempted {
		t.Fatalf("act after human preemption = %+v", stale)
	}
	if len(p.inputEvents()) != 2 { // only the key_down from before preemption
		t.Fatalf("preempted act emitted input: %v", p.inputEvents())
	}
	next := srv.handle(ctx, proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 2})
	if !next.OK || next.LeaseEpoch <= lease.LeaseEpoch {
		t.Fatalf("lease after human preemption = %+v", next)
	}
	if p.watchCalls != 1 {
		t.Fatalf("human watch calls = %d, want 1", p.watchCalls)
	}
}

func TestServerHumanWatchUnavailableFailsClosed(t *testing.T) {
	p := newFakePlatform()
	p.setWatchErr(errUnavailable)
	srv := newServer(p)
	res := srv.handle(context.Background(), proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1})
	if res.OK || res.Code != codeUnavailable {
		t.Fatalf("open_lease without human watch = %+v", res)
	}
	if _, _, _, _, input := p.counts(); input != 0 {
		t.Fatalf("human watch failure acquired input %d times", input)
	}
}

func TestServerTreeReadByOtherSessionDoesNotAdvanceLeaseRevision(t *testing.T) {
	p := newFakePlatform()
	srv := newServer(p)
	ctx := context.Background()
	lease := srv.handle(ctx, proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1})
	if !lease.OK {
		t.Fatalf("open_lease = %+v", lease)
	}
	own := srv.handle(ctx, proto.PersonaControlRequest{Op: "tree", Session: "s1", App: "TextEdit"})
	if !own.OK || own.Tree == nil {
		t.Fatalf("own tree = %+v", own)
	}
	foreign := srv.handle(ctx, proto.PersonaControlRequest{Op: "tree", Session: "s2", App: "TextEdit"})
	if !foreign.OK || foreign.Tree == nil || foreign.Tree.Revision <= own.Tree.Revision {
		t.Fatalf("foreign tree = %+v", foreign)
	}
	otherTarget := srv.handle(ctx, proto.PersonaControlRequest{Op: "tree", Session: "s1", App: "Other"})
	if !otherTarget.OK || otherTarget.Tree == nil || otherTarget.Tree.Revision <= foreign.Tree.Revision {
		t.Fatalf("other target tree = %+v", otherTarget)
	}
	act := srv.handle(ctx, proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: lease.LeaseEpoch, ApprovalRevision: 1,
		TreeRevision: own.Tree.Revision,
		Action:       &proto.PersonaControlAction{Op: "click", Ref: own.Tree.Elements[0].Ref},
	})
	if !act.OK {
		t.Fatalf("owner act after foreign tree reads = %+v", act)
	}
}

func TestServerHumanWatchReplacementNoDeadlockAndStaleCallbackIgnored(t *testing.T) {
	p := newFakePlatform()
	p.setSyncOldOnWatch(true)
	srv := newServer(p)
	ctx := context.Background()

	lease1 := srv.handle(ctx, proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1})
	if !lease1.OK {
		t.Fatalf("first open_lease = %+v", lease1)
	}
	if res := srv.handle(ctx, proto.PersonaControlRequest{Op: "close", Session: "s1", LeaseEpoch: lease1.LeaseEpoch}); !res.OK {
		t.Fatalf("close = %+v", res)
	}

	resultCh := make(chan proto.PersonaControlResult, 1)
	go func() {
		resultCh <- srv.handle(ctx, proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 2})
	}()
	var lease2 proto.PersonaControlResult
	select {
	case lease2 = <-resultCh:
	case <-time.After(2 * time.Second):
		t.Fatal("human watch replacement deadlocked")
	}
	if !lease2.OK || lease2.LeaseEpoch <= lease1.LeaseEpoch {
		t.Fatalf("replacement open_lease = %+v, first epoch = %d", lease2, lease1.LeaseEpoch)
	}
	if p.syncOldFiredCount() == 0 {
		t.Fatal("fake platform did not fire the old dispatcher callback during replacement")
	}

	// A stale callback from the replaced watcher must not preempt the new lease.
	p.emitPreviousHumanInput()
	status := srv.handle(ctx, proto.PersonaControlRequest{Op: "status"})
	if !status.OK || status.Status == nil || status.Status.Arbiter != "leased" ||
		status.Status.HumanEpoch != 0 || status.Status.LeaseEpoch != lease2.LeaseEpoch {
		t.Fatalf("status after stale callback = %+v", status)
	}

	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				p.emitPreviousHumanInput()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			_ = srv.handle(ctx, proto.PersonaControlRequest{Op: "status"})
		}
	}()
	wg.Wait()

	act := srv.handle(ctx, proto.PersonaControlRequest{
		Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: lease2.LeaseEpoch, ApprovalRevision: 2,
		Action: &proto.PersonaControlAction{Op: "click", X: 5, Y: 5},
	})
	if !act.OK {
		t.Fatalf("act after stale callbacks = %+v", act)
	}

	// The current watcher callback must still preempt the active lease.
	p.emitHumanInput()
	afterHuman := srv.handle(ctx, proto.PersonaControlRequest{Op: "status"})
	if !afterHuman.OK || afterHuman.Status == nil || afterHuman.Status.Arbiter != "human" || afterHuman.Status.HumanEpoch != 1 {
		t.Fatalf("status after current watcher callback = %+v", afterHuman)
	}
}
