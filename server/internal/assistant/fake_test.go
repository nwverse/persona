package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	channelbook "github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/conversation/direction/directiontest"
	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/readiness"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/reports"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/tokens"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type fakeHub struct {
	prepareOutbound    outboundPreparation
	mu                 sync.Mutex
	revokedDevices     map[string]bool
	credentialCheckErr error
	inboxHook          func(ctx context.Context) // runs first in InboxChanged, no lock held (#4924)
	readHooks          receiptHooks              // around session.items reads and on receipt broadcasts, no lock held
	itemReads          int                       // session.items reads since the hooks were set
	onDevicesList      func()                    // runs once, then clears, before the next devices.list; no lock held
	watcherGets        map[int]string            // index in calls of a session.get a run watcher made -> its goroutine
	onTell             func()                    // runs after each snapshot or event the service gave the hub was recorded; no lock held
	// beforeSend runs once, then clears, when session.send is called, before it is answered (what happens on the
	// agent's computer while the send is out); afterList, by machine, once after that machine's next sessions.list made
	// with a listHooked context was answered. No lock held. sendHangs: session.send is never answered while the link
	// stays up, and ends with the call's context, after beforeSend (a request that went out).
	beforeSend func()
	// beforeAssistantSend blocks a relay before its reply, without holding the fake's lock.
	beforeAssistantSend func()
	// beforeSessionGet runs once before checking an answer's destination, with no fake lock held.
	beforeSessionGet func()
	// beforeSessionGetCall runs before every session.get for the requested machine/session, without the fake lock.
	beforeSessionGetCall func(machine, sessionID string)
	beforeNodeCalls      map[string]func(context.Context, DeviceCall) error
	afterList            map[string]func()
	sendHangs            bool
	hello                Hello
	settings             *Settings
	launcherList         []proto.Launcher            // the nodes' launchers.list (nil: the list fails, so it can't be told)
	zshrc                map[string][]proto.Launcher // a machine\'s own launchers.list (over launcherList)
	// hostLaunchers: a machine's launchers.list for a start in its engine host (the call names a host), answered as an
	// engine that runs only its own launchers would (host_runtime, #8140).
	hostLaunchers      map[string][]proto.Launcher
	slowLaunchers      map[string]bool                    // a machine whose launchers.list answers only when the call gives up
	launcherGate       chan struct{}                      // when set, every launchers.list answer waits for this gate
	launcherListParams []map[string]any                   // launchers.list params in order
	agentModels        map[string][]proto.AgentModel      // the nodes' launchers.models, by launcher
	modelsLocked       map[string]string                  // launchers.models's locked, by launcher
	managed            map[string][]proto.ManagedLauncher // what each node was given (launchers.managed)
	// catalogNodes: the nodes take launchers.catalog (a node from before it answers unknown method); catalog is what each got.
	catalogNodes         bool
	catalog              map[string][]proto.ManagedLauncher
	ownServices          map[string]proto.OwnServiceState // launchers.own_service by machine/agent (none: unknown method)
	presets              []assistantwire.LauncherPreset
	voice                []assistantwire.VoicePlugin
	modelExts            []assistantwire.ModelExtension // plugins.models: the extensions granted models (model_rpc.go)
	needTriage           []string
	ownModels            bool                         // the test sets hello.Models itself: no fake model
	infoTagModel         bool                         // the service tags with information categories (Service.noInfoTag off)
	devices              []Device                     // devices.list answers these when set (else one per machine with sessions)
	devicesFull          bool                         // devices.list says its list is complete (a machine not in it was removed)
	devicesOther         []string                     // devices.list's ids kept out of it (pending, leaving, absorbed)
	sessions             map[string][]proto.Session   // by machine: the machines there are
	sessionsFail         map[string]int               // by machine: sessions.list fails offline this many more times (then recovers)
	itemsFail            int                          // session.items fails this many more times (then recovers)
	itemsFailPlain       int                          // one-turn completion reads without lazy_images fail this many times
	items                []proto.Item                 // session.items answers this
	sentItems            map[string][]proto.Item      // user transcript items written by successful assistant.send calls, by session_id
	omitSentItems        bool                         // suppress sentItems writes to simulate RPC success without a transcript item
	page                 func(turns int) []proto.Item // when set, session.items answers with this instead (a real transcript's PageTurns)
	pageTurns            bool                         // and only the last n turns of it to "turns": n, as the node does (else all of it)
	itemsPage            int                          // > 0: session.items with after_seq pages them by seq, this many a page
	calls                []DeviceCall
	known                map[string]bool  // conversations the nodes have
	made                 int              // conversations started, for the next id
	sends                []map[string]any // assistant.send params, and {"rename": params}
	prepared             []map[string]any // assistant.prepare params
	guestPrepared        []map[string]any // assistant.guest_prepare params
	noGuest              bool             // the node is older than guest conversations: assistant.guest_prepare is unknown
	larkCLI              bool
	slowSnapshots        time.Duration // the connectors' live states come this late (nothing: there are none)
	liveStates           []any         // the connectors' live states (connectors.snapshots), when they come at once
	liveDelay            time.Duration // liveStates come this late instead (the ask's deadline still holds)
	snapshotAsks         int           // connectors.snapshots calls
	hungChannel          string        // the channel whose program never answers a send (hangChannel)
	replies              []string      // the model's answers, in turn (the last one again when they run out)
	answers              []fakeAnswer  // how each of those answers comes, in turn (none: at once and whole)
	modelDown            bool          // the model's gateway answers 502 to the calls replies would answer: asked, never answering
	modelRequests        int           // every model HTTP request, across all purposes
	noModel              bool
	asked                []modelCall
	pushes               []Notification
	failNotify           int               // notify.request fails this many more times as when the hub is away and nothing was kept
	refuseNotify         error             // notify.request is the hub's refusal (answered) while set
	notifyResult         NotifyResult      // the held/reason answer notify.request returns once it succeeds
	events               []string          // the type of each event the apps were sent
	eventMessages        []json.RawMessage // raw payload of each event the apps were sent
	onBroadcast          func()            // runs once an event is recorded, while Broadcast has not returned yet
	liveEvents           []map[string]any  // the meeting_live events as sent
	snaps                []Snapshot
	sessionsContextCheck bool // sessions.list rejects an expired caller context, as a real RPC does
	// Agents a task starts (session.start a1, a2…) and what was sent to them; a machine offline, a node refusing.
	starts       []map[string]any
	agentSent    []map[string]any
	agents       int
	offline      map[string]bool
	failStart    error
	refuseUltra  error            // session.start's answer to a start that asks for ultracode (a node refusing it, #3596)
	refuseGoal   error            // session.start's answer to a start that carries a goal (a node too old for it)
	refuseHost   map[string]error // session.start's answer to a start naming that host (a node whose Antigravity companion went away)
	startFailed  string           // the StartError of the sessions session.start answers (the launcher failed in its new tab)
	worktrees    []map[string]any // worktree.prepare / worktree.create params, {"method": …} added
	failWorktree error            // worktree.create's answer when set
	slowStart    bool             // session.start blocks until the call's context ends, then answers with its error (a node that builds the session before answering late)
	// startReply shapes session.start's answer: what the session runs with, and what the engine ran in place of what
	// was asked (#8140).
	startReply   func(params map[string]any, s *proto.Session) *proto.StartInstead
	judged       int                       // the done judge's calls to the model
	judge        string                    // what they answer ("": an error)
	judgeFails   int                       // the done judge's next calls that fail before f.judge answers
	judgeDelay   time.Duration             // how long the done judge waits before answering (its caller can time out)
	judgeAsked   []string                  // what the done judge was given (its input)
	judgeBy      func(input string) string // when set, what the done judge answers to its input (instead of f.judge)
	outcome      string                    // what the outcome model answers (todo_outcome.go; "": an error)
	outcomeAsked []modelCall
	lessons      string // what the lessons model answers (task_lessons.go; "": an error)
	lessonsAsked []modelCall
	retired      []string         // the session ids of session.retire and of session.stop with retire (the done and idle passes)
	retireArgs   []map[string]any // what each of those calls asked
	stopped      []string         // session.stop's session ids without retire (a cancelled task's agent)
	retireErr    error
	tokens       map[string][]map[string]map[string]string // todo.sync_session_tokens, by machine, in order
	// The hub's other apps as a test answers them (answerApp), and the calls they got.
	apps     map[string]appAnswer
	blocking map[string]bool // app methods whose answer runs outside the lock (answerAppBlocking)
	appCalls []AppCall
	inbox    *fakeInbox // the inbox's sources (testkit_inbox_test.go); nil: the hub has none
	// The Agents business's models (agents_*.go): the triage's answer ("": it fails) and the tab names', what they
	// were asked; the sessions whose pushes are off, by machine.
	triage      string
	triageAsked []modelCall
	// infoTag answers the information tagging (info_tag.go): {"categories":[]} when empty; infoTagFails fails it.
	infoTag                   string
	infoTagFails              bool
	infoTagModelDelay         time.Duration
	OutboundPrivacyModelDelay time.Duration
	infoTagAsked              []modelCall
	// captureSort answers sorting a quick capture (captures/capture_sort.go): it fails when empty.
	captureSort      string
	captureSortAsked []modelCall
	// The Progress row's paraphrase of a report (reports.go): its answer (none: an error), and what was asked.
	reportLine      string
	reportLineAsked []modelCall
	// The delegate's model (delegate.go): its answer ("": it fails), and what it was asked.
	delegate      string
	delegateAsked []modelCall
	tabReply      string
	tabAsked      []string
	// tabModelEntered / tabModelGate hold one naming-model answer open until the test releases it.
	tabModelEntered chan struct{}
	tabModelGate    <-chan struct{}
	// The todo titles' model (todo.title): its answer, an error instead, and what it was asked.
	todoTitleReply string
	todoTitleErr   error
	todoTitleAsked []modelCall
	muted          map[string][]string
	hubCards       []proto.Interaction // interactions.list: what the hub has up
	told           []told              // the manager's fleet.* events (Tell)
	failSend       error               // session.send fails with it
	sentOnce       []map[string]any    // session.send_once params, in order
	failSendOnce   map[string]error    // session.send_once fails with these, by "machine/session"
	failInterrupt  error               // session.interrupt fails with it
	failAssistant  error               // assistant.send fails with it (a launcher that cannot start)
	// refuseConfigDir: assistant.send or assistant.Warm with a config_dir fails as the hub refuses it for a node too old
	// for one
	refuseConfigDir bool
	// elsewhere: the conversations in another profile than meetingProfile, by id: a resume that asks for a config_dir
	// fails, as the node refuses to move a conversation to another profile
	elsewhere map[string]bool
	// The launchers' health (launcher_health.go): launchers.check's answers by "machine/launcher" (none: it works),
	// the checks and repairs asked for, launchers.repair's answer (nil: the node has no such method) and what a repair
	// does to the checks.
	checks  map[string]proto.LauncherCheck
	checked []string
	onCheck func(f *fakeHub) // runs (under the fake's lock) inside each launchers.check
	// onRename runs (under the fake's lock) inside each session rename, where a node's reader loop would be waiting.
	onRename func()
	// checkWait, when set, runs before each launchers.check is answered, outside the fake's lock, with the call's
	// context: a check that takes its time; its error is the call's.
	checkWait func(ctx context.Context) error
	checkedAt []time.Time
	// checkParams are the launchers.check params in order; oldCheck: the node runs the plain check whatever it is asked
	// (no assistant_turn in its answer), as one without launcher_check_assistant_turn
	checkParams []map[string]any
	oldCheck    bool
	repairs     []map[string]any
	repairRes   *proto.LauncherRepair
	onRepair    func(f *fakeHub)
	onSend      func(f *fakeHub, p map[string]any) // runs (under the fake's lock) after each session.send
	onSendOnce  func(f *fakeHub, p map[string]any) // runs under the fake's lock when a once-only send is accepted
	onStart     func(f *fakeHub, p map[string]any) // runs (under the fake's lock) when session.start arrives, before slowStart blocks
	down        map[string]bool                    // machines listed as not connected (devices.list) while f.devices is nil
	onList      func(f *fakeHub, machine string)   // runs (under the fake's lock) before a sessions.list is answered, which then sends the list as it left it
	// onAssistantSend runs (under the fake's lock) when assistant.send arrives, before it is answered
	onAssistantSend func(f *fakeHub, p map[string]any)
	// assistantAnswer adds to assistant.send's answer (under the fake's lock): what a node says of a supervision round
	// (node/assistant_round.go), for example.
	assistantAnswer func(p map[string]any) map[string]any
	// doctor is each machine's node.doctor claude-version detail (none: the report has no such check).
	doctor map[string]string
	// auth is claude.auth_status's answer by "machine/launcher" (nil: the node has no such method).
	auth map[string]proto.ClaudeAuthStatus
	// nodes answer node methods on any machine, by method, before the answers below (answerNode).
	nodes map[string]nodeAnswer
	// loopbacks answer node methods the hub hands back to the manager, before nodes (answerNodeLoopback).
	loopbacks map[string]nodeAnswer
	// assistantSendHangs: assistant.send to a conversation is never answered and ends with the call's context.
	assistantSendHangs bool
}

type modelCall struct{ System, User string }

// todoTokenTestHub routes a device call through the in-memory bus when it is local to the test fleet. It is
// shared by shard-tagged token reconnect tests and untagged drain tests, so it lives in the untagged fixture file.
type todoTokenTestHub struct {
	Hub Hub
	bus BusHub
}

func (h *todoTokenTestHub) deviceCall(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
	if out, local, err := h.bus.localDeviceCall(ctx, call); local {
		return out, err
	}
	return h.Hub.DeviceCall(ctx, call)
}

func newFakeHub() *fakeHub {
	// "Notify tasks from the main chat only in the main chat" is on by default (tasks from the main conversation are quiet, #1731).
	f := &fakeHub{sessions: map[string][]proto.Session{}, sessionsFail: map[string]int{}, known: map[string]bool{},
		offline: map[string]bool{}, hello: Hello{UnverifiedP0Held: true, IncompleteSessions: true},
		tokens: map[string][]map[string]map[string]string{}, managed: map[string][]proto.ManagedLauncher{}}
	// Some fixtures install or replace their inbox after constructing the service.
	f.prepareOutbound = func(ctx context.Context, p assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
		f.mu.Lock()
		in := f.inbox
		f.mu.Unlock()
		if in == nil {
			return assistantwire.InboxOutboundPrepareResult{}, errors.New("no test inbox")
		}
		return in.prepareOutbound(ctx, p)
	}
	return f
}

// withMachine adds the assistant's machine "server" (no sessions yet).
func (f *fakeHub) withMachine() *fakeHub {
	f.sessions["server"] = nil
	f.hello.Assistant.MachineID = "server"
	return f
}

// setMachineDown changes reachability and emits the production devices_changed event.
func (f *fakeHub) setMachineDown(s *Service, machine string, down bool) {
	f.mu.Lock()
	if f.down == nil {
		f.down = map[string]bool{}
	}
	f.down[machine] = down
	f.mu.Unlock()
	s.FleetEvent(context.Background(), assistantwire.EventDevicesChanged, nil)
}

func (f *fakeHub) Hello(context.Context) (Hello, error) {
	f.mu.Lock()
	h, in := f.hello, f.inbox
	f.mu.Unlock()
	if in != nil {
		in.mu.Lock()
		hasModels := in.model != nil || len(in.models) > 0
		in.mu.Unlock()
		if hasModels { // Only an explicitly configured fake Inbox replaces the ordinary hello's models.
			h.Models = in.hubModels()
		}
	}
	return h, nil
}

// setHello updates the hub's hello under f.mu so tests can mutate it after a
// Service has started background work without racing against Hello.
func (f *fakeHub) setHello(fn func(*Hello)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(&f.hello)
}

// setLocale sets the hub hello's locale under f.mu.
func (f *fakeHub) setLocale(locale string) {
	f.setHello(func(h *Hello) { h.Locale = locale })
}

// deviceCallsForTest records calls made with the test's context under fakeHub.mu.
// Background refreshes can reach the same node independently of the action under test.
type deviceCallsForTest struct{}

// sessionListOfflineForTest lets a test drop a node read on one request while unrelated background reads proceed.
type sessionListOfflineForTest struct{}

// afterListCall marks the context of the call a test arms afterList for (listHooked).
type afterListCall struct{}

// listHooked is ctx for the call under test: afterList runs only after a sessions.list made with it, never after one
// a background goroutine makes meanwhile. A change to a task's agents has the todo-token sync list their machine
// (syncTodoTokens), and on a busy machine that list can still be out when the test arms the hook.
func listHooked(ctx context.Context) context.Context {
	return context.WithValue(ctx, afterListCall{}, true)
}
func (f *fakeHub) DeviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceChannelStart {
		var request assistantwire.ChannelStartRequest
		if err := json.Unmarshal(p.Params, &request); err != nil {
			return nil, err
		}
		if request.ID == "" {
			return json.RawMessage(`{"epoch":"test-node"}`), nil
		}
		raw, err := json.Marshal(request.Params)
		if err != nil {
			return nil, err
		}
		p.Method, p.Params = DeviceAssistantSend, raw
	}
	f.mu.Lock()
	before := f.beforeNodeCalls[p.Method]
	f.mu.Unlock()
	if before != nil {
		if err := before(ctx, p); err != nil {
			return nil, err
		}
	}
	if p.Method == DeviceSessionsList {
		f.mu.Lock()
		check := f.sessionsContextCheck
		f.mu.Unlock()
		if check && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if offline, ok := ctx.Value(sessionListOfflineForTest{}).(func(string) bool); ok && offline(p.Device) {
			return nil, fmt.Errorf("%s: %w", p.Device, apierr.ErrOffline)
		}
	}
	if p.Method == DeviceSessionGet {
		f.mu.Lock()
		hook := f.beforeSessionGet
		f.beforeSessionGet = nil
		onGet := f.beforeSessionGetCall
		f.mu.Unlock()
		if hook != nil {
			hook()
		}
		if onGet != nil {
			var args struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(p.Params, &args)
			onGet(p.Device, args.SessionID)
		}
	}
	if p.Device == DeviceAll && p.Method == DeviceDevicesList {
		f.mu.Lock()
		hook := f.onDevicesList
		f.onDevicesList = nil
		f.mu.Unlock()
		if hook != nil {
			hook() // what happens while a card is being made: its "where" reads the machines
		}
	}
	if p.Method == DeviceSessionSend {
		f.mu.Lock()
		hook, hangs := f.beforeSend, f.sendHangs
		f.beforeSend = nil
		f.mu.Unlock()
		if hook != nil {
			hook()
		}
		if hangs {
			<-ctx.Done()
			return nil, ctx.Err()
		}
	}
	if p.Method == DeviceAssistantSend {
		f.mu.Lock()
		hook, hangs := f.beforeAssistantSend, f.assistantSendHangs
		f.beforeAssistantSend = nil
		f.mu.Unlock()
		if hook != nil {
			hook()
		}
		if hangs {
			<-ctx.Done()
			return nil, ctx.Err()
		}
	}
	if p.Method != DeviceSessionItems {
		out, err := f.deviceCall(ctx, p)
		if p.Method == DeviceSessionsList && ctx.Value(afterListCall{}) != nil {
			f.mu.Lock()
			hook := f.afterList[p.Device]
			delete(f.afterList, p.Device)
			f.mu.Unlock()
			if hook != nil {
				hook()
			}
		}
		return out, err
	}
	f.mu.Lock()
	f.itemReads++
	read, hooks := f.itemReads, f.readHooks
	fail := f.itemsFail > 0
	if fail {
		f.itemsFail--
	}
	if f.itemsFailPlain > 0 {
		var args struct {
			Turns      int  `json:"turns"`
			LazyImages bool `json:"lazy_images"`
		}
		_ = json.Unmarshal(p.Params, &args)
		if args.Turns == 1 && !args.LazyImages {
			f.itemsFailPlain--
			fail = true
		}
	}
	f.mu.Unlock()
	if hooks.beforeCall != nil {
		hooks.beforeCall(p)
	}
	if hooks.before != nil {
		hooks.before(read)
	}
	if fail {
		return nil, errors.New("the node did not answer")
	}
	result, err := f.deviceCall(ctx, p)
	if hooks.after != nil {
		hooks.after(read)
	}
	if hooks.afterCall != nil {
		hooks.afterCall(p)
	}
	return result, err
}
func (f *fakeHub) deviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceLaunchersCheck {
		f.mu.Lock()
		wait := f.checkWait
		f.mu.Unlock()
		if wait != nil {
			if err := wait(ctx); err != nil {
				return nil, err
			}
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, p)
	if p.Method == DeviceSessionGet { // the fake answers on the caller's goroutine: note a run watcher's poll
		if g, ok := runWatcherGoroutine(); ok {
			if f.watcherGets == nil {
				f.watcherGets = map[int]string{}
			}
			f.watcherGets[len(f.calls)-1] = g
		}
	}
	if trace, ok := ctx.Value(deviceCallsForTest{}).(*[]DeviceCall); ok {
		*trace = append(*trace, p)
	}
	if p.Method == DeviceAssistantWarm && f.refuseConfigDir && strings.Contains(string(p.Params), `"config_dir"`) {
		return nil, &rpc.Error{Code: proto.CodeNodeOutdated, Message: "update Persona on this computer"}
	}
	if p.Method == DeviceAssistantWarm {
		var w struct {
			Launcher  string `json:"launcher"`
			ConfigDir string `json:"config_dir"`
		}
		_ = json.Unmarshal(p.Params, &w)
		if w.ConfigDir != "" && launcherAgent(w.Launcher) != "claude" { // node/assistant_spare.go's preflight
			return nil, errors.New(assistantwire.ConfigDirClaudeOnly)
		}
	}
	if p.Method == "session.interrupt" && f.failInterrupt != nil {
		return nil, f.failInterrupt
	}
	if p.Device == DeviceAll && p.Method == DeviceDevicesList {
		devices := f.devices
		if devices == nil {
			devices = []Device{}
			for _, id := range slices.Sorted(maps.Keys(f.sessions)) {
				up := !f.down[id]
				devices = append(devices, Device{ID: id, Name: id, Online: up, Reachable: up})
			}
		}
		return json.Marshal(map[string]any{"devices": devices, "complete": f.devicesFull, "others": f.devicesOther})
	}
	if p.Device == DeviceAll && p.Method == DeviceInteractionsList {
		return json.Marshal(map[string]any{"interactions": f.hubCards})
	}
	list, ok := f.sessions[p.Device]
	if !ok {
		return nil, fmt.Errorf("%w %q", ErrNoDevice, p.Device)
	}
	if answer := f.loopbacks[p.Method]; answer != nil {
		out, err := func() (any, error) {
			f.mu.Unlock() // the real hub holds no lock of its own across a call it hands back to the manager
			defer f.mu.Lock()
			return answer(p.Device, p.Params)
		}()
		if err != nil {
			return nil, err
		}
		return json.Marshal(out)
	}
	if answer := f.nodes[p.Method]; answer != nil {
		out, err := answer(p.Device, p.Params)
		if err != nil {
			return nil, err
		}
		return json.Marshal(out)
	}
	var a map[string]any
	_ = json.Unmarshal(p.Params, &a)
	switch p.Method {
	case devicewire.MethodResumeSessionOnce:
		return nil, &rpc.Error{Code: "unknown_method", Message: "unknown method " + p.Method}
	case proto.MethodWatchCheck:
		return json.Marshal(proto.RoutineCheckResult{ExitCode: 0, OutputHash: strings.Repeat("0", 64)})
	case "fs.stat":
		var stats []map[string]string
		for _, path := range a["paths"].([]any) {
			stats = append(stats, map[string]string{"path": path.(string), "kind": "dir"})
		}
		return json.Marshal(map[string]any{"stats": stats})
	case DeviceSessionSendOnce:
		if sid, _ := a["session_id"].(string); f.failSendOnce[p.Device+"/"+sid] != nil {
			return nil, f.failSendOnce[p.Device+"/"+sid]
		}
		f.sentOnce = append(f.sentOnce, a)
		if id, _ := a["client_msg_id"].(string); strings.HasPrefix(id, "model-retry:") || strings.HasPrefix(id, "work-wake:") || strings.HasPrefix(id, "reanswer:") {
			for _, prior := range f.agentSent {
				if prior["client_msg_id"] == id {
					return json.RawMessage(`{}`), nil
				}
			}
			f.agentSent = append(f.agentSent, a)
			if f.onSend != nil {
				f.onSend(f, a)
			}
		}
		if f.onSendOnce != nil {
			f.onSendOnce(f, a)
		}
		return json.RawMessage(`{}`), nil
	case DeviceSessionsList:
		if f.sessionsFail[p.Device] > 0 { // a node that answers offline for a few tries, then recovers
			f.sessionsFail[p.Device]--
			return nil, fmt.Errorf("%s: %w", p.Device, apierr.ErrOffline)
		}
		if f.onList != nil {
			f.onList(f, p.Device)
			list = f.sessions[p.Device]
		}
		return json.Marshal(map[string]any{"sessions": slices.Clone(list), "muted": f.muted[p.Device]})
	case DeviceSessionGet:
		for _, s := range list {
			if s.SessionID == a["session_id"] {
				return json.Marshal(map[string]any{"session": s, "ok": true})
			}
		}
		return json.Marshal(map[string]any{"ok": false})
	case devicewire.MethodSessionsExists:
		if f.offline[p.Device] || f.down[p.Device] {
			return nil, fmt.Errorf("%s: %w", p.Device, apierr.ErrOffline)
		}
		sid, _ := a["session_id"].(string)
		exists := slices.ContainsFunc(list, func(s proto.Session) bool { return sessionNamesID(s, sid) })
		return json.Marshal(map[string]any{"exists": exists})
	case DeviceSessionItems:
		if after, ok := a["after_seq"].(float64); ok && f.itemsPage > 0 {
			page := []proto.Item{}
			for _, it := range f.items {
				if it.Seq > int(after) {
					page = append(page, it)
				}
			}
			more := len(page) > f.itemsPage
			if more {
				page = page[:f.itemsPage]
			}
			return json.Marshal(map[string]any{"items": page, "more_after": more})
		}
		items := f.items
		if sid, _ := a["session_id"].(string); sid != "" && len(f.sentItems[sid]) > 0 {
			items = append(slices.Clone(items), f.sentItems[sid]...)
		}
		if n, _ := a["turns"].(float64); f.pageTurns && n > 0 {
			items = lastTurns(items, int(n))
		}
		if f.page != nil { // a real transcript pages (transcriptChat)
			n, _ := a["turns"].(float64)
			items = f.page(max(int(n), 1))
			if limit, _ := a["limit"].(float64); limit > 0 && len(items) > int(limit) {
				items = items[len(items)-int(limit):]
			}
		}
		return json.Marshal(map[string]any{"items": items})
	case DeviceSessionRename, assistantwire.DeviceSessionRenameTabIfCurrent:
		f.sends = append(f.sends, map[string]any{"rename": a})
		if f.onRename != nil {
			f.onRename()
		}
		return json.RawMessage(`{"ok":true}`), nil
	case assistantwire.DeviceLaunchersCheck:
		name, _ := a["name"].(string)
		f.checked = append(f.checked, p.Device+"/"+name)
		f.checkParams = append(f.checkParams, a)
		if f.onCheck != nil {
			f.onCheck(f)
		}
		f.checkedAt = append(f.checkedAt, time.Now())
		turn := a["assistant_turn"] == true && !f.oldCheck && launcherAgent(name) == "claude"
		if c, ok := f.checks[p.Device+"/"+name]; ok {
			c.AssistantTurn = c.AssistantTurn || turn
			return json.Marshal(c)
		}
		return json.Marshal(proto.LauncherCheck{OK: true, Agent: launcherAgent(name), Model: "m", Answer: "ok", AssistantTurn: turn})
	case assistantwire.DeviceLaunchersRepair:
		f.repairs = append(f.repairs, a)
		if f.repairRes == nil {
			return nil, errors.New("unknown method launchers.repair")
		}
		if f.onRepair != nil {
			f.onRepair(f)
		}
		return json.Marshal(f.repairRes)
	case DeviceLaunchersProbe: // a launcher named after the agent it starts
		name, _ := a["name"].(string)
		return json.Marshal(map[string]any{"detail": proto.LauncherDetail{Agent: launcherAgent(name)}})
	case assistantwire.DeviceLaunchersModelCheck:
		name, _ := a["name"].(string)
		return json.Marshal(map[string]any{"agent": launcherAgent(name)})
	case DeviceLaunchersList:
		f.launcherListParams = append(f.launcherListParams, a)
		if a["source"] == proto.ExternalLauncherSource {
			list, ok := f.zshrc[p.Device]
			if !ok {
				list = f.launcherList
			}
			external := []proto.Launcher{}
			for _, l := range list {
				if proto.IsExternalLauncher(l.Name) {
					external = append(external, l)
				}
			}
			return json.Marshal(models.LauncherListing{Source: proto.ExternalLauncherSource, Launchers: external})
		}
		if f.launcherGate != nil {
			gate := f.launcherGate
			f.mu.Unlock()
			select {
			case <-gate:
			case <-ctx.Done():
				f.mu.Lock()
				return nil, ctx.Err()
			}
			f.mu.Lock()
		}
		if f.slowLaunchers[p.Device] {
			f.mu.Unlock()
			<-ctx.Done()
			f.mu.Lock()
			return nil, ctx.Err()
		}
		if host, _ := a["host"].(string); host != "" {
			if l, ok := f.hostLaunchers[p.Device]; ok {
				return json.Marshal(map[string]any{"launchers": l, "host": host, "host_runtime": true})
			}
		}
		if l, ok := f.zshrc[p.Device]; ok {
			return json.Marshal(map[string]any{"launchers": l})
		}
		if f.launcherList == nil {
			return nil, errors.New("no launcher list here")
		}
		return json.Marshal(map[string]any{"launchers": f.launcherList})
	case assistantwire.DeviceLaunchersModels:
		name, _ := a["name"].(string)
		models := f.agentModels[name]
		if models == nil {
			models = []proto.AgentModel{}
		}
		return json.Marshal(proto.LauncherModels{Agent: launcherAgent(name), Models: models, Locked: f.modelsLocked[name]})
	case models.DeviceLaunchersCatalog:
		if !f.catalogNodes {
			return nil, fmt.Errorf("unknown method %s", p.Method)
		}
		var m struct {
			Launchers []proto.ManagedLauncher `json:"launchers"`
		}
		_ = json.Unmarshal(p.Params, &m)
		if f.catalog == nil {
			f.catalog = map[string][]proto.ManagedLauncher{}
		}
		f.catalog[p.Device] = m.Launchers
		return json.RawMessage(`{"ok":true}`), nil
	case models.DeviceLaunchersOwnService:
		agent, _ := a["agent"].(string)
		st, ok := f.ownServices[p.Device+"/"+agent]
		if !ok {
			return nil, fmt.Errorf("unknown method %s", p.Method)
		}
		return json.Marshal(st)
	case assistantwire.DeviceLaunchersManaged:
		var m struct {
			Launchers []proto.ManagedLauncher `json:"launchers"`
		}
		_ = json.Unmarshal(p.Params, &m)
		f.managed[p.Device] = m.Launchers
		return json.RawMessage(`{"ok":true}`), nil
	case assistantwire.DeviceClaudeAuthStatus:
		name, _ := a["name"].(string)
		if f.auth == nil {
			return nil, errors.New("unknown method claude.auth_status")
		}
		st, ok := f.auth[p.Device+"/"+name]
		if !ok {
			st = proto.ClaudeAuthStatus{State: proto.ClaudeAuthUnknown, Reason: proto.ClaudeAuthUnreadable}
		}
		return json.Marshal(st)
	case readiness.NodeDoctor:
		checks := []map[string]string{}
		if detail, ok := f.doctor[p.Device]; ok {
			checks = append(checks, map[string]string{"name": "claude-version", "status": "ok", "detail": detail})
		}
		return json.Marshal(map[string]any{"ok": true, "checks": checks})
	case assistantwire.DeviceAssistantDirectory:
		return json.Marshal(map[string]any{"cwd": a["path"]})
	case DeviceAssistantPrepare:
		f.prepared = append(f.prepared, a)
		return json.Marshal(map[string]any{"cwd": "/home/me/.persona/assistant"})
	case DeviceAssistantGuestPrepare:
		if f.noGuest {
			return nil, fmt.Errorf("unknown method %s", p.Method)
		}
		f.guestPrepared = append(f.guestPrepared, a)
		return json.Marshal(map[string]any{"cwd": "/home/me/.persona/guest"})
	case proto.MethodGitStatus: // a clean checkout at the commit pipeline tests report
		if a["identity_only"] == true {
			break
		}
		return json.Marshal(map[string]any{"is_repo": true, "root": a["cwd"], "head": map[string]any{"hash": strings.Repeat("a", 40)}, "files": []any{}})
	case "worktree.status":
		return json.Marshal(proto.WorktreeStatus{})
	case "workspace.resolve":
		return json.Marshal(proto.Workspace{Cwd: a["path"].(string), Available: true})
	case DeviceWorktreePrepare, DeviceWorktreeCreate: // the machine's engine: checkouts under /wt/<repo>
		a["method"] = p.Method
		f.worktrees = append(f.worktrees, a)
		if p.Method == DeviceWorktreePrepare {
			return json.Marshal(proto.WorktreePrepare{Root: "/code/app", RepoName: "app", Branch: "main", Path: "/wt/app"})
		}
		if f.failWorktree != nil {
			return nil, f.failWorktree
		}
		return json.Marshal(proto.WorktreeCreateResult{WorkspaceID: "ws-new", Path: a["path"].(string), Branch: a["branch"].(string)})
	case DeviceSessionStart:
		if f.offline[p.Device] {
			return nil, fmt.Errorf("%s: %w", p.Device, apierr.ErrOffline)
		}
		f.starts = append(f.starts, a)
		if f.refuseUltra != nil && a["ultracode"] == true {
			return nil, f.refuseUltra
		}
		if g, _ := a["goal"].(string); f.refuseGoal != nil && g != "" {
			return nil, f.refuseGoal
		}
		if h, _ := a["host"].(string); f.refuseHost[h] != nil {
			return nil, f.refuseHost[h]
		}
		if f.onStart != nil {
			f.onStart(f, a) // the node changes state (for example its session list) while handling this start
		}
		if f.slowStart {
			<-ctx.Done() // the node builds the session and launches the agent while the caller's wait runs out
			return nil, ctx.Err()
		}
		if f.failStart != nil {
			return nil, f.failStart
		}
		f.agents++
		sess := proto.Session{SessionID: fmt.Sprintf("s%d", f.agents), Cwd: a["cwd"].(string), Agent: "claude", StartError: f.startFailed}
		var instead *proto.StartInstead
		if f.startReply != nil {
			instead = f.startReply(a, &sess)
		}
		return json.Marshal(map[string]any{"session": sess, "instead": instead})
	case "session.interrupt", "session.close": // a node whose agent's turn ended (settled) or closed (ok); tests answer otherwise through f.nodes
		return json.RawMessage(`{"ok":true,"settled":true}`), nil
	case DeviceSessionSend, proto.MethodSessionSendUnseen:
		if f.failSend != nil {
			return nil, f.failSend
		}
		f.agentSent = append(f.agentSent, a)
		if f.onSend != nil {
			f.onSend(f, a)
		}
		return json.RawMessage(`{"ok":true}`), nil
	case deviceSessionRetire:
		if f.retireErr != nil {
			return nil, f.retireErr
		}
		f.retired = append(f.retired, a["session_id"].(string))
		f.retireArgs = append(f.retireArgs, map[string]any{"method": p.Method, "close_terminal": a["close_terminal"], "after_exit": a["after_exit"]})
		return json.RawMessage(`{"closed":true}`), nil
	case deviceSessionRetireGuarded:
		if f.retireErr != nil {
			return nil, f.retireErr
		}
		f.retired = append(f.retired, a["session_id"].(string))
		f.retireArgs = append(f.retireArgs, map[string]any{"method": p.Method, "close_terminal": a["close_terminal"], "after_exit": a["after_exit"]})
		return json.RawMessage(`{"closed":true,"guard_verified":true}`), nil
	case deviceSessionStop, nodeproto.StopIfIdle:
		if f.retireErr != nil {
			return nil, f.retireErr
		}
		if retire, _ := a["retire"].(bool); retire {
			f.retired = append(f.retired, a["session_id"].(string))
			f.retireArgs = append(f.retireArgs, map[string]any{
				"method": p.Method, "retire": true, "stop_cause": a["stop_cause"], "close_terminal": a["close_terminal"],
			})
		} else {
			f.stopped = append(f.stopped, a["session_id"].(string))
		}
		return json.RawMessage(`{"stopped":true}`), nil
	case deviceTodoTokens:
		var t struct {
			Tokens map[string]map[string]string `json:"tokens"`
		}
		_ = json.Unmarshal(p.Params, &t)
		f.tokens[p.Device] = append(f.tokens[p.Device], t.Tokens)
		return json.RawMessage(`{}`), nil
	case DeviceAssistantSend:
		if f.onAssistantSend != nil {
			f.onAssistantSend(f, a)
		}
		if f.failAssistant != nil {
			return nil, f.failAssistant
		}
		if _, set := a["config_dir"]; set && f.refuseConfigDir {
			return nil, &rpc.Error{Code: proto.CodeNodeOutdated, Message: "update Persona on this computer"}
		}
		if l, _ := a["launcher"].(string); a["config_dir"] != nil && launcherAgent(l) != "claude" { // node/assistant.go's preflight
			return nil, errors.New(assistantwire.ConfigDirClaudeOnly)
		}
		if sid, _ := a["session_id"].(string); a["config_dir"] != nil && f.elsewhere[sid] {
			return nil, errors.New("config_dir cannot move an existing conversation; start a new conversation instead")
		}
		f.sends = append(f.sends, a)
		id, _ := a["session_id"].(string)
		if want, _ := a["new_session_id"].(string); id == "" && want != "" { // a new conversation under the id asked for
			if f.known[want] {
				return json.Marshal(map[string]any{"session_id": want, "existed": true})
			}
			id = want
			f.known[id] = true
		}
		if id == "" { // a new conversation
			f.made++
			id = fmt.Sprintf("s%d", f.made)
			f.known[id] = true
		}
		if a["resume_only"] == true && !f.known[id] {
			return nil, fmt.Errorf("conversation %s is gone", id)
		}
		out := map[string]any{"session_id": id}
		if f.assistantAnswer != nil {
			maps.Copy(out, f.assistantAnswer(a))
		}
		source, _ := a["message_source"].(map[string]any)
		if !f.omitSentItems && source["kind"] == proto.SourceSupervision {
			if text, _ := a["text"].(string); text != "" {
				target, _ := out["session_id"].(string)
				if target == "" {
					target = id
				}
				if f.sentItems == nil {
					f.sentItems = map[string][]proto.Item{}
				}
				item := proto.Item{Seq: len(f.sentItems[target]) + 1, Role: "user", Kind: proto.KindText, Text: text, TS: time.Now()}
				if cid, _ := a["client_msg_id"].(string); cid != "" {
					item.ClientMsgID = cid
				}
				f.sentItems[target] = append(f.sentItems[target], item)
			}
		}
		return json.Marshal(out)
	}
	return json.RawMessage(`{}`), nil
}
func (f *fakeHub) AppCall(ctx context.Context, p AppCall) (json.RawMessage, error) {
	if err := f.hungAppCall(ctx, p); err != nil {
		return nil, err
	}
	f.mu.Lock()
	in := f.inbox
	f.mu.Unlock()
	if in != nil { // outside the lock: a round calls back into the assistant
		if out, ok, err := in.answer(ctx, p); ok {
			return out, err
		}
	}
	if p.AppID == AppConnectors && p.Method == ConnectorsSnapshots {
		f.mu.Lock()
		f.snapshotAsks++
		slow, live, delay := f.slowSnapshots, f.liveStates, f.liveDelay
		f.mu.Unlock()
		if slow == 0 && delay > 0 {
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if slow == 0 {
			if live == nil {
				live = []any{}
			}
			return json.Marshal(map[string]any{"snapshots": live})
		}
		select {
		case <-time.After(slow):
			return nil, errors.New("too late")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	if key := p.AppID + " " + p.Method; f.blocking[key] {
		answer := f.apps[key]
		f.appCalls = append(f.appCalls, p)
		f.mu.Unlock()
		out, err := answer(p.Params)
		if err != nil {
			return nil, err
		}
		return json.Marshal(out)
	}
	defer f.mu.Unlock()
	switch p.AppID + " " + p.Method {
	case AppChannels + " " + ChannelsList:
		if f.apps[p.AppID+" "+p.Method] == nil && f.apps[AppFeishu+" "+FeishuStatusGet] != nil {
			return json.Marshal(channelTransportList{Channels: []channel.View{{ID: channel.Feishu, Kind: channel.KindIM, Source: channel.SourceBuiltin, Installed: true}}})
		}
	case AppConnectors + " " + ConnectorsSignedIn:
		return json.Marshal(map[string]any{"connectors": []string{}, "clis": map[string]string{}, "lark_cli": f.larkCLI})
	case AppPlugins + " " + PluginsAssistant:
		if f.apps[p.AppID+" "+p.Method] == nil { // else the test's answer (answerApp), below
			return json.Marshal(map[string]any{"instructions": "", "skills": nil})
		}
	case assistantwire.AppPhone + " " + assistantwire.PhoneTools:
		if f.apps[p.AppID+" "+p.Method] == nil {
			return json.Marshal(map[string]any{"tools": []proto.Tool{}})
		}
	case AppSettings + " " + AppTool:
		if f.apps[p.AppID+" "+p.Method] == nil { // else the test's answer (answerApp), below
			return json.Marshal(proto.TextResult("the hub's: "+string(p.Params), false))
		}
	case AppPlugins + " " + assistantwire.PluginsPresets:
		return json.Marshal(map[string]any{"presets": f.presets})
	case AppPlugins + " " + assistantwire.PluginsVoice:
		return json.Marshal(map[string]any{"plugins": f.voice})
	case AppPlugins + " " + assistantwire.PluginsModels:
		return json.Marshal(map[string]any{"extensions": f.modelExts})
	case AppPlugins + " " + assistantwire.PluginsNeedTriage:
		return json.Marshal(map[string]any{"names": f.needTriage})
	}
	if answer := f.apps[p.AppID+" "+p.Method]; answer != nil {
		f.appCalls = append(f.appCalls, p)
		out, err := answer(p.Params)
		if err != nil {
			return nil, err
		}
		return json.Marshal(out)
	}
	return nil, fmt.Errorf("unexpected %s %s", p.AppID, p.Method)
}
func (f *fakeHub) NotifyRequest(_ context.Context, p NotifyRequest) (NotifyResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch p.Notification.Kind {
	case NotifyPush, assistantwire.NotifyDone, assistantwire.NotifyInput, assistantwire.NotifyReply, assistantwire.NotifyDecide, assistantwire.NotifyHealthWater:
	default:
		return NotifyResult{}, fmt.Errorf("kind %q", p.Notification.Kind)
	}
	if f.refuseNotify != nil {
		return NotifyResult{}, f.refuseNotify
	}
	if f.failNotify > 0 {
		f.failNotify--
		return NotifyResult{}, errors.New("the hub is away")
	}
	f.pushes = append(f.pushes, p.Notification)
	return f.notifyResult, nil
}
func (f *fakeHub) Broadcast(_ context.Context, b Broadcast) {
	var ev struct {
		Type string                 `json:"type"`
		Item assistantwire.FeedItem `json:"item"`
	}
	_ = json.Unmarshal(b.Message, &ev)
	f.mu.Lock()
	f.events = append(f.events, ev.Type)
	f.eventMessages = append(f.eventMessages, slices.Clone(b.Message))
	if ev.Type == "meeting_live" {
		var live map[string]any
		_ = json.Unmarshal(b.Message, &live)
		f.liveEvents = append(f.liveEvents, live)
	}
	receipt, during := f.readHooks.receipt, f.onBroadcast
	f.mu.Unlock()
	if receipt != nil && ev.Type == "assistant_feed" && ev.Item.Kind == feedReceipt {
		receipt(ev.Item)
	}
	if during != nil {
		during()
	}
}

func (f *fakeHub) CredentialRevoked(_ context.Context, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.revokedDevices[id], f.credentialCheckErr
}

func (f *fakeHub) InboxChanged(ctx context.Context, c assistantwire.InboxChanged) {
	f.mu.Lock()
	hook, in := f.inboxHook, f.inbox
	f.mu.Unlock()
	if hook != nil {
		hook(ctx)
	}
	if in != nil {
		in.mu.Lock()
		in.changed = append(in.changed, c)
		in.mu.Unlock()
	}
	f.mu.Lock()
	f.events = append(f.events, "inbox")
	f.mu.Unlock()
}

func (f *fakeHub) Snapshot(_ context.Context, s Snapshot) (SnapshotResult, error) {
	f.mu.Lock()
	if n := len(f.snaps); n > 0 {
		last := f.snaps[n-1]
		if s.Epoch != "" && s.Epoch == last.Epoch && s.Seq > 0 && s.Seq <= last.Seq {
			f.mu.Unlock()
			return SnapshotResult{}, ErrStaleSnapshot
		}
	}
	f.snaps = append(f.snaps, s)
	hook := f.onTell
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return SnapshotResult{OK: true, Seq: s.Seq}, nil
}

func (f *fakeHub) modelCalls() []modelCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]modelCall(nil), f.asked...)
}

func (f *fakeHub) lastSend(t *testing.T) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sends) == 0 {
		t.Fatal("nothing was sent")
	}
	return f.sends[len(f.sends)-1]
}

func (f *fakeHub) sent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sends)
}

func (f *fakeHub) forget(id string) {
	f.mu.Lock()
	delete(f.known, id)
	f.mu.Unlock()
}

// setSessions replaces the sessions machine has.
// setFailStart makes every session.start fail with err; nil lets them start again.
func (f *fakeHub) setFailStart(err error) {
	f.mu.Lock()
	f.failStart = err
	f.mu.Unlock()
}

func (f *fakeHub) setSessions(machine string, list ...proto.Session) {
	f.mu.Lock()
	f.sessions[machine] = slices.Clone(list)
	f.mu.Unlock()
}

// listSession adds an idle row for each of ids machine's node does not list yet, as a session that exists before a
// test links it: PUT …/agents/{mid}/{sid} refuses one that a computer that is on does not list (#27110).
func (f *fakeHub) listSession(machine string, ids ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range ids {
		if !slices.ContainsFunc(f.sessions[machine], func(s proto.Session) bool { return s.SessionID == id }) {
			f.sessions[machine] = append(f.sessions[machine], proto.Session{MachineID: machine, SessionID: id,
				Status: proto.StatusIdle, State: proto.StateIdle})
		}
	}
}

func init() { hookPromptSyncWait = 2 * time.Second } // a hook whose prompt never reaches a fake transcript waits this long

func (f *fakeHub) setKnown(id string) { f.mu.Lock(); defer f.mu.Unlock(); f.known[id] = true }
func (f *fakeHub) setItems(items ...proto.Item) {
	f.mu.Lock()
	f.items = items
	f.mu.Unlock()
}

func (f *fakeHub) infoTagCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.infoTagAsked)
}

func (f *fakeHub) lastSnapshot() Snapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.snaps) == 0 {
		return Snapshot{}
	}
	return f.snaps[len(f.snaps)-1]
}

func (f *fakeHub) pushed() []Notification {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Notification(nil), f.pushes...)
}

// started is a copy of the session.start parameters so far: a task starts its agent on a goroutine of its own, which
// appends to f.starts under f.mu.
func (f *fakeHub) started() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.starts)
}

// pushedBy is pushed once there is a push, or at deadline: a watcher records a run before it pushes it, so a test
// that saw the run recorded waits for the push instead of reading it at once.
func (f *fakeHub) pushedBy(deadline time.Time) []Notification {
	for {
		if p := f.pushed(); len(p) > 0 || !time.Now().Before(deadline) {
			return p
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// itemsReadAfter reports whether a one-item session.items read (waitTurnEnd's lastItemID) came after the first
// `from` calls.
func (f *fakeHub) itemsReadAfter(from int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls[min(from, len(f.calls)):] {
		var a map[string]any
		_ = json.Unmarshal(c.Params, &a)
		if c.Method == DeviceSessionItems && a["limit"] == float64(1) {
			return true
		}
	}
	return false
}

// watcherReadAfter is the goroutine ("goroutine N") of the first run watcher (WatchScheduledRun, through
// waitTurnEnd's poll) that read sid's session after the first `from` calls, or "" when none did yet. Calls are logged
// under the lock the sessions are, so that read saw every change made before `from` was taken.
func (f *fakeHub) watcherReadAfter(from int, sid string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := min(from, len(f.calls)); i < len(f.calls); i++ {
		var a map[string]any
		_ = json.Unmarshal(f.calls[i].Params, &a)
		if g := f.watcherGets[i]; g != "" && f.calls[i].Method == DeviceSessionGet && a["session_id"] == sid {
			return g
		}
	}
	return ""
}

// runWatcherGoroutine is the calling goroutine ("goroutine N") when it runs a scheduled run's watcher.
func runWatcherGoroutine() (string, bool) {
	buf := make([]byte, 1<<14)
	stack := string(buf[:runtime.Stack(buf, false)])
	id, _, _ := strings.Cut(strings.TrimPrefix(stack, "goroutine "), " ") // the id alone: GOTRACEBACK=system adds a changing m=
	return "goroutine " + id, strings.Contains(stack, ".WatchScheduledRun(")
}

func (f *fakeHub) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeHub) eventTypes() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.events, " ")
}

var overrideDB, overrideRepos = platformtest.OverrideDB, platformtest.OverrideRepos // store fakes' replacements (#24085)

// memStore adds the root package's outside directions to the shared in-memory settings and channel admissions.
type memStore struct {
	platformtest.ChannelStore
	noPlanHistory
	mu      sync.Mutex
	outside map[string]db.OutsideDirection
}

// memStoreOf is a store holding vals, raw.
func memStoreOf(vals map[string][]byte) *memStore {
	st := &memStore{}
	for key, raw := range vals {
		st.SetRaw(key, raw)
	}
	return st
}

func (m *memStore) ConfirmPendingPlacement(ctx context.Context, taskID, machine, sessionID string) (bool, error) {
	if taskID == "" || machine == "" || sessionID == "" {
		return false, nil
	}
	var bestKey string
	var best placement
	for key, raw := range m.RawPrefix("placement.") {
		var p placement
		if json.Unmarshal(raw, &p) != nil {
			continue
		}
		if p.TaskID != taskID || p.SessionID != "" || p.SchedulerAction != "" {
			continue
		}
		if p.Status != "" && p.Status != placementStatusPending {
			continue
		}
		match := p.Target == machine || p.Choice == machine ||
			(p.Target == "" && p.Choice == "" && (p.Requested == "" || p.Requested == "auto" || p.Requested == machine))
		if !match {
			continue
		}
		if bestKey == "" || p.At.After(best.At) || (p.At.Equal(best.At) && p.ID > best.ID) {
			bestKey, best = key, p
		}
	}
	if bestKey == "" {
		return false, nil
	}
	best.markChosen(machine, sessionID)
	raw, err := json.Marshal(&best)
	if err != nil {
		return false, err
	}
	if err := m.PutPlacement(ctx, db.PlacementRow{
		ID: best.ID, TaskID: best.TaskID, Machine: best.Choice, SessionID: best.SessionID, At: best.At, Decision: raw,
	}); err != nil {
		return false, err
	}
	return true, nil
}

// noPlanHistory supplies the plan and feed reads platformtest.MemStore lacks. memStore cannot embed noPlans beside
// MemStore because the duplicate methods cancel; this keeps them one level deep for stores that also embed noPlans.
type noPlanHistory struct{}

func (noPlanHistory) TaskPlansMadeSince(ctx context.Context, since time.Time) ([]db.TaskPlanRow, error) {
	return noPlans{}.TaskPlansMadeSince(ctx, since)
}

func (noPlanHistory) FeedConversations(ctx context.Context, conversations, refs []string) (map[string][]string, error) {
	return noPlans{}.FeedConversations(ctx, conversations, refs)
}

func (m *memStore) OutsideDirections(_ context.Context) (map[string]db.OutsideDirection, error) {
	if read, _ := m.Failures(); read != nil {
		return nil, read
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]db.OutsideDirection, len(m.outside))
	maps.Copy(out, m.outside)
	return out, nil
}

// CreateOutsideDirection writes the direction's row and its settings together, or nothing.
func (m *memStore) CreateOutsideDirection(ctx context.Context, id string, ref db.OutsideDirection, values map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, write := m.Failures(); write != nil {
		return write
	}
	if _, exists := m.outside[id]; exists {
		return errors.New("outside direction already exists")
	}
	if err := m.PutSettings(ctx, values); err != nil {
		return err
	}
	if m.outside == nil {
		m.outside = map[string]db.OutsideDirection{}
	}
	m.outside[id] = ref
	return nil
}

// noPlans is a store without the task_plans and assistant_feed tables.
type noPlans struct{}

func (noPlans) PutPlacement(context.Context, db.PlacementRow) error { return nil }

func (noPlans) PutModelRouting(context.Context, db.ModelRoutingRow) error { return nil }

func (noPlans) CreateTaskPlan(context.Context, db.TaskPlanRow) error {
	return errors.New("no task_plans here")
}
func (noPlans) TaskPlan(context.Context, string) (*db.TaskPlanRow, error) {
	return nil, errors.New("no task_plans here")
}
func (noPlans) TaskPlans(context.Context, string) ([]db.TaskPlanRow, error) { return nil, nil }
func (noPlans) TaskPlansMadeSince(context.Context, time.Time) ([]db.TaskPlanRow, error) {
	return nil, nil
}
func (noPlans) TaskPlansByID(context.Context, []string) ([]db.TaskPlanRow, error) {
	return nil, errors.New("no task_plans here")
}
func (noPlans) UpdateTaskPlan(context.Context, string, string, string, json.RawMessage, time.Time) (bool, error) {
	return false, errors.New("no task_plans here")
}
func (noPlans) AppendFeed(context.Context, db.FeedRow) error {
	return errors.New("no assistant_feed here")
}
func (noPlans) Feed(context.Context, string, time.Time, int) ([]db.FeedRow, error) {
	return nil, errors.New("no assistant_feed here")
}
func (noPlans) FeedItem(context.Context, string) (*db.FeedRow, error) {
	return nil, errors.New("no assistant_feed here")
}
func (noPlans) MarkFeedSent(context.Context, string, string, time.Time, json.RawMessage) ([]db.FeedRow, error) {
	return nil, errors.New("no assistant_feed here")
}
func (noPlans) FeedByRef(context.Context, string, []string, int) ([]db.FeedRow, error) {
	return nil, errors.New("no assistant_feed here")
}

// FeedConversations: none, as no item is ever written here (what an extension is shown of a to-do, todo_scope.go).
func (noPlans) FeedConversations(context.Context, []string, []string) (map[string][]string, error) {
	return map[string][]string{}, nil
}

// logCounter keeps s's log lines and answers how many contain part.
func logCounter(s *Service) func(part string) int {
	var mu sync.Mutex
	var lines []string
	s.logf = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	}
	return func(part string) int {
		mu.Lock()
		defer mu.Unlock()
		return len(slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return !strings.Contains(l, part) }))
	}
}

// newTestService is an assistant on f with an in-memory store.
// testLogf is t.Logf until the test ends, nothing after: the service's goroutines (a run's watcher, a snapshot being
// published) can still log when the test is over, and t.Logf then panics and fails the whole package.
func testLogf(t testing.TB) func(string, ...any) {
	var mu sync.Mutex
	done := false
	t.Cleanup(func() { mu.Lock(); done = true; mu.Unlock() })
	return func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		if !done {
			t.Logf(format, args...)
		}
	}
}

func newTestService(t *testing.T, f *fakeHub) *Service {
	t.Helper()
	return newServiceOn(t, f, &memStore{})
}

// newKBService is newTestService with a knowledge base in a directory of its own (kb.go), on as the hub says (its
// hello's kb section, the defaults unless the test set one).
func newKBService(t *testing.T, f *fakeHub) *Service {
	t.Helper()
	return newKBServiceOn(t, f, &memStore{})
}

// newKBServiceOn is newKBService with st as its database.
func newKBServiceOn(t *testing.T, f *fakeHub, st Store) *Service {
	t.Helper()
	return newKBServiceOnWithLog(t, f, st, testLogf(t))
}

func newKBServiceOnWithLog(t *testing.T, f *fakeHub, st Store, logf func(string, ...any)) *Service {
	t.Helper()
	f.mu.Lock()
	if f.hello.KB == nil {
		f.hello.KB = &KBSettings{}
	}
	f.mu.Unlock()
	s := withSettings(t, f, installTokenSyncWaiter(t, New(Options{Hub: f, Store: func() Store { return st }, Logf: logf, KB: &knowledge.Options{Dir: t.TempDir()}})))
	t.Cleanup(s.knowledge.End)
	return s
}

// kbEng is s's knowledge base, open now.
func kbEng(t *testing.T, s *Service) *kb.Engine {
	t.Helper()
	e, err := s.knowledge.Get(context.Background())
	if err != nil {
		t.Fatalf("the knowledge base did not open: %v", err)
	}
	return e
}

// newStorelessService is an assistant on f with no database: its state lives in memory only.
func newStorelessService(t *testing.T, f *fakeHub) *Service {
	t.Helper()
	return storelessService(t, f)
}

// storelessService is newStorelessService for a benchmark too.
func storelessService(t testing.TB, f *fakeHub) *Service {
	t.Helper()
	return withSettings(t, f, installTokenSyncWaiter(t, New(Options{Hub: f, Logf: testLogf(t)})))
}

// newServiceOn is an assistant on f with st as its database.
func newServiceOn(t testing.TB, f *fakeHub, st Store) *Service {
	t.Helper()
	return newServiceOnOpts(t, f, st, Options{})
}

// newServiceOnOpts is newServiceOn with caller-supplied Options (such as Hub or Devices) installed before New starts
// any background work.
func newServiceOnOpts(t testing.TB, f *fakeHub, st Store, opts Options) *Service {
	t.Helper()
	if database, ok := st.(*db.DB); ok {
		st = repositorystore.New(database)
	}
	opts.Hub = cmp.Or(opts.Hub, Hub(f))
	if opts.PrepareOutbound == nil {
		opts.PrepareOutbound = f.prepareOutbound
	}
	if opts.Store == nil && st != nil {
		opts.Store = func() Store { return st }
	}
	if opts.Logf == nil {
		opts.Logf = testLogf(t)
	}
	return withSettings(t, f, installTokenSyncWaiter(t, New(opts)))
}

// withSettings saves f.settings as s's own (none: s keeps what it has), and gives the hub's hello the fake model.
func withSettings(t testing.TB, f *fakeHub, s *Service) *Service {
	t.Helper()
	limits := new(atomic.Pointer[relay.Timing])
	bindRelayTimings(t, limits)
	relayLimits.Store(s, limits)
	t.Cleanup(func() { relayLimits.Delete(s) })
	s.relays = testRelayLedger(s, relayHosts(s))
	t.Cleanup(func() { stopRelayCallbacks(s) })
	t.Cleanup(func() { s.stopReceiptRechecks(); s.waitInboxTaskTerminal(); todosFlush.Delete(s) })
	t.Cleanup(func() { endLoops(s) })
	last := new(sync.Map)                                         // under 0, the push still settling: todosPushSoon arms one at a time
	if s.tpush.SetAfterIfNil(func(d time.Duration, send func()) { // a cleanup's todosTold sends it sooner
		run := sync.OnceFunc(send) // once: at d, or from todosTold if sooner
		last.Store(0, run)
		time.AfterFunc(d, run)
	}) {
		todosFlush.Store(s, last)
	}
	s.handoffs = newFailingHandoffStore(nil, nil, nil)
	installTestTrackKinds(s)
	if briefingCompiled() && !s.moduleRuntime.Current().SwitchedOff("briefing") {
		s.backgroundComponents.briefing = s.newBriefing(testBriefing)
	}
	f.fakeModel(t)
	// These tests are about what a plan does once it exists; what task_plan requires of a brief is task_brief_test.go's,
	// which turns this off.
	s.briefsOptional = true
	// And they start the main conversation's plans from their cards: that a supervisor's plan starts at once is
	// plan_owner_step_test.go's, which turns this off.
	s.mainPlansWait = true
	// One start attempt with a quick retry after a dropped link; stuck_watch_test.go enables the hub's own retries.
	s.startAutoRetry = []time.Duration{}
	// The background supervisor that takes tasks by default is off here (supervise_background_test.go enables it).
	s.noBackground = true
	s.devicesList.SetEventDriven(f.hello.CacheInvalidationEvents)
	s.phoneKept.SetEventDriven(f.hello.CacheInvalidationEvents)
	// And with each report told at once, not held for its Agent's stop (reportStopHold): supervise_slim_test.go's.
	s.noReportHold = true
	// Legacy tests pre-populate synthetic shell/runtime launchers on fake hubs without opting each in;
	// execution_discovered_test.go turns this off to exercise production opt-in directly.
	s.models().AllowAllDiscovered(true)
	// And with no information tagging (info_tag.go), as before it: its tests turn it on (f.infoTagModel).
	s.noInfoTag = !f.infoTagModel
	if f.settings != nil {
		setSettings(t, s, func(v *Settings) { *v = *f.settings })
	}
	return s
}

// endLoops ends what a manager keeps until it exits, once s's test is over: far-off timers and watchers that each hold all
// of s, so that the thousands of services the package's tests make stayed in memory with them. The run context ends, so
// no timer is armed again; a channel run's watcher ends at its next tick, as for any run that was dropped.
func endLoops(s *Service) {
	ctx, cancel := context.WithCancel(s.runCtx())
	cancel()
	s.running.Store(&ctx)
	if b := s.channelBook.Load(); b != nil {
		for _, r := range b.Runs("") {
			_ = b.StopRuns(channelpace.NewBinding(r.Channel, "", 0, 0, 0), r.SessionID)
		}
	}
	s.dtree.mu.Lock()
	if s.dtree.wakeTimer != nil {
		s.dtree.wakeTimer.Stop()
	}
	s.dtree.mu.Unlock()
	s.fleet.cards.StopReminders()
	s.agentNaming().StopPassTimer()
}

// setSettings changes s's own settings, and the hub is told (the snapshot's profile).
func setSettings(t testing.TB, s *Service, fn func(*Settings)) {
	t.Helper()
	if _, err := s.updateSettings(context.Background(), func(v *Settings) error { fn(v); return nil }); err != nil {
		t.Fatal(err)
	}
	s.settingsChanged(context.Background())
	s.waitSpaceBackfillScan()
}

func setCollaborationRoles(t testing.TB, s *Service, on bool) {
	t.Helper()
	if _, err := s.updateSettings(context.Background(), func(v *Settings) error { v.Features.Try("collaboration_roles", &on); return nil }); err != nil {
		t.Fatal(err)
	}
}

// todoNow is todo id as the assistant has it now ({} when there is none).
func todoNow(s *Service, id string) todobook.Todo {
	t, _ := s.book().Now(id)
	return t
}

// onlyTodo is the one todo there is ({} when there is none, or more).
func onlyTodo(s *Service) todobook.Todo {
	rows := s.book().TreeRows()
	if len(rows) != 1 {
		return todobook.Todo{}
	}
	return rows[0]
}

// ---- the hub's knowledge base, interaction queue and inbox, as the tools on them call them (tools_apps.go) ----

// appAnswer is a test's answer to an app method's params. It runs under the fake's lock.
type appAnswer func(params json.RawMessage) (any, error)

// nodeAnswer is a test's answer to a node method's params on machine. It runs under the fake's lock, so it must not
// call the Service: nearly every Service path reads the hub's hello, which waits for that lock forever (#24233).
// An answer that calls back is given to answerNodeLoopback.
type nodeAnswer func(machine string, params json.RawMessage) (any, error)

// beforeNodeCall runs hook before the normal fake reply, without holding the fake's lock.
func (f *fakeHub) beforeNodeCall(method string, hook func(context.Context, DeviceCall) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.beforeNodeCalls == nil {
		f.beforeNodeCalls = map[string]func(context.Context, DeviceCall) error{}
	}
	f.beforeNodeCalls[method] = hook
}

// answerNode has the machines' nodes answer method with answer.
func (f *fakeHub) answerNode(method string, answer nodeAnswer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.nodes == nil {
		f.nodes = map[string]nodeAnswer{}
	}
	f.nodes[method] = answer
}

// answerNodeLoopback has the hub hand method back to the manager, as it does for a conversation the manager serves:
// answer runs without the fake's lock, so it may call the Service, whose own hub calls then reach the fake as usual.
// The call is recorded and its machine checked like any other; answerNode's answer for the same method is not asked.
func (f *fakeHub) answerNodeLoopback(method string, answer nodeAnswer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loopbacks == nil {
		f.loopbacks = map[string]nodeAnswer{}
	}
	f.loopbacks[method] = answer
}

// answerApp has the hub answer app's method with answer.
func (f *fakeHub) answerApp(app, method string, answer appAnswer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.apps == nil {
		f.apps = map[string]appAnswer{}
	}
	f.apps[app+" "+method] = answer
}

// answerAppBlocking is answerApp for an answer that waits on the test (a post held until the test lets it land): it
// runs outside the fake's lock, so the service's other calls go on meanwhile. Under the lock, a goroutine of a
// synctest bubble that calls the fake would wait on the mutex, which is not a durable block: the bubble's clock would
// stop, and a timer the test waits for would never fire (#8924). The answer must not touch the fake's fields.
func (f *fakeHub) answerAppBlocking(app, method string, answer appAnswer) {
	f.answerApp(app, method, answer)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.blocking == nil {
		f.blocking = map[string]bool{}
	}
	f.blocking[app+" "+method] = true
}

// appParams are the params of each call to app's method, in order.
func (f *fakeHub) appParams(app, method string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, c := range f.appCalls {
		if c.AppID == app && c.Method == method {
			var m map[string]any
			_ = json.Unmarshal(c.Params, &m)
			out = append(out, m)
		}
	}
	return out
}

// fakeQueue is the hub's interaction queue (interactions.get / interactions.answer): the pending interactions, how
// the others ended, and the answers taken. raced are pending when read but answered by someone else (with that
// status) before the assistant's answer comes.
type fakeQueue struct {
	pending  map[string]proto.Interaction
	ended    map[string]string
	raced    map[string]string
	answered map[string]map[string]string
}

// withQueue gives the hub an interaction queue with ixs pending.
func (f *fakeHub) withQueue(ixs ...proto.Interaction) *fakeQueue {
	q := &fakeQueue{pending: map[string]proto.Interaction{}, ended: map[string]string{}, raced: map[string]string{},
		answered: map[string]map[string]string{}}
	for _, ix := range ixs {
		q.pending[ix.ID] = ix
	}
	type call struct {
		InteractionID string            `json:"interaction_id"`
		Answers       map[string]string `json:"answers"`
	}
	f.answerApp(AppInteractions, assistantwire.InteractionsGet, func(params json.RawMessage) (any, error) {
		var a call
		_ = json.Unmarshal(params, &a)
		if ix, ok := q.pending[a.InteractionID]; ok {
			return map[string]any{"interaction": ix, "ok": true}, nil
		}
		return map[string]any{"ok": false, "status": q.ended[a.InteractionID]}, nil
	})
	f.answerApp(AppInteractions, assistantwire.InteractionsAnswer, func(params json.RawMessage) (any, error) {
		var a call
		_ = json.Unmarshal(params, &a)
		if status, ok := q.raced[a.InteractionID]; ok {
			return map[string]any{"ok": false, "status": status}, nil
		}
		if _, ok := q.pending[a.InteractionID]; !ok {
			return map[string]any{"ok": false, "status": q.ended[a.InteractionID]}, nil
		}
		delete(q.pending, a.InteractionID)
		q.answered[a.InteractionID] = a.Answers
		return map[string]any{"ok": true}, nil
	})
	return q
}

// bookForSeed returns the book with its row map ready for a test's row operation. Services built with a store load
// through the real inventory; storeless literals get the same empty in-memory book the old zero-value behavior had.
func bookForSeed(s *Service) *todobook.Book {
	b := s.book()
	if b.Loaded() {
		return b
	}
	if s.currentStore() != nil {
		_ = s.ensureTodosLoaded(context.Background())
		return s.book()
	}
	_, _ = b.LoadInventory(context.Background(), todobook.NewInventoryDeps())
	return b
}

// todoFixtureRow includes image bytes, which the production row projection intentionally leaves to the image store.
func todoFixtureRow(t todobook.Todo) db.TodoRow {
	row := todobook.RowFromTodo(t)
	for _, image := range t.Images {
		row.Images = append(row.Images, db.TodoImage{
			ID: image.ID, Mime: image.Mime, Width: image.Width, Height: image.Height,
			Name: image.Name, Size: image.Size, Data: t.ImageData[image.ID],
		})
	}
	return row
}

// putTodoAt is putTodo for a row that may leave its id to the map key it is kept under.
func putTodoAt(s *Service, id string, t todobook.Todo) {
	if t.ID == "" {
		t.ID = id
	}
	putTodo(s, t)
}

// putTodo puts t among the assistant's todos as if read from its store (layTodoForTest).
func putTodo(s *Service, t todobook.Todo) {
	bookForSeed(s)
	if t.Agents == nil {
		t.Agents = []todobook.TodoAgent{}
	}
	if t.Spaces == nil {
		t.Spaces = []todobook.TodoSpace{}
	}
	active := todoActiveForTest(s)
	indexTodoForTest(active, &t)
	layTodoForTest(s, t, active)
}

// layTodoForTest makes t a resident row with these session owners. The book's own writes do it (writeTodoForTest); starting
// facts they cannot express, such as an old link's times, are laid down with the whole inventory instead.
func layTodoForTest(s *Service, t todobook.Todo, active map[[2]string]string) {
	rows, was := todoRowsForTest(s), todoActiveForTest(s)
	taken := slices.ContainsFunc(t.Agents, func(a todobook.TodoAgent) bool { // linking it here would release it there
		owner := was[[2]string{a.MachineID, a.SessionID}]
		return owner != "" && owner != t.ID
	})
	if !taken && writeTodoForTest(s, t) && maps.Equal(todoActiveForTest(s), active) {
		return
	}
	rows[t.ID] = &t
	restoreTodoInventoryForTest(s, rows, active, todoSpacesForTest(rows))
}

// bookEditFull applies fn to a detached copy of the resident row and lays the outcome down (layTodoForTest). Like the live
// edit it stands for, it leaves the session owners alone but for the agents fn adds.
func bookEditFull(s *Service, id string, fn func(*todobook.Todo)) {
	t, ok := s.book().Resident(id)
	if !ok {
		return
	}
	active, had := todoActiveForTest(s), len(t.Agents)
	fn(&t)
	if len(t.Agents) > had {
		indexTodoForTest(active, &t)
	}
	layTodoForTest(s, t, active)
}

// writeTodoForTest makes want the resident row through the book's own writes: the committed row, its agent links, the
// ledger and the stage. It reports whether the book now holds exactly that.
func writeTodoForTest(s *Service, want todobook.Todo) bool {
	ctx, b := context.Background(), s.book()
	cur, ok := b.Resident(want.ID)
	if !ok {
		cur = b.AddRow(ctx, todoFixtureRow(want))
	} else if !sameForTest(todobook.RowFromTodo(cur), todobook.RowFromTodo(want)) {
		b.PublishRow(todobook.NewRowUpdateRequest(todobook.WithRowUpdateRequestID(want.ID), todobook.WithRowUpdateRequestRow(todobook.RowFromTodo(want))))
	}
	if ok && cur.Origin != want.Origin {
		b.SetOrigin(want.ID, want.Origin)
	}
	for _, a := range want.Agents[min(len(cur.Agents), len(want.Agents)):] {
		_, _ = b.LinkAgent(ctx, todobook.NewAgentLinkRequest(todobook.WithAgentLinkRequestTodoID(want.ID), todobook.WithAgentLinkRequestMachineID(a.MachineID), todobook.WithAgentLinkRequestSessionID(a.SessionID),
			todobook.WithAgentLinkRequestTitle(a.Title), todobook.WithAgentLinkRequestCwd(a.Cwd), todobook.WithAgentLinkRequestAgent(a.Agent), todobook.WithAgentLinkRequestStartError(a.StartError),
			todobook.WithAgentLinkRequestSource(a.Source), todobook.WithAgentLinkRequestVia(a.Via), todobook.WithAgentLinkRequestAllowDone(true), todobook.WithAgentLinkRequestFixedLinkedAt(a.LinkedAt),
			todobook.WithAgentLinkRequestStoreLink(func(time.Time) ([]string, error) { return nil, nil })))
	}
	if v := want.Supervision; v != nil && !sameForTest(cur.Supervision, v) {
		b.RefreshSupervision(ctx, want.ID, fixtureLedgerRows{v.Row(want.ID)})
		if v.Progress != nil {
			b.SetLedgerProgress(want.ID, *v.Progress)
		}
	}
	if st := todoStageForTest(want); !sameForTest(todoStageForTest(cur), st) {
		b.PublishRuntimeStage(want.ID, st)
	}
	resident := func() todobook.Todo { t, _ := b.Resident(want.ID); return t }
	if row := todobook.RowFromTodo(want); !sameForTest(todobook.RowFromTodo(resident()), row) { // a link moved its update time
		b.PublishRow(todobook.NewRowUpdateRequest(todobook.WithRowUpdateRequestID(want.ID), todobook.WithRowUpdateRequestRow(row)))
	}
	return sameForTest(resident(), want)
}

// sameForTest compares two values as the store would keep them: an empty list is no list, and times count to the
// microsecond wherever they were taken.
func sameForTest(a, b any) bool {
	var same func(a, b reflect.Value) bool
	same = func(a, b reflect.Value) bool {
		if a.IsValid() != b.IsValid() || !a.IsValid() {
			return a.IsValid() == b.IsValid()
		}
		switch a.Kind() {
		case reflect.Pointer, reflect.Interface:
			return a.IsNil() == b.IsNil() && (a.IsNil() || same(a.Elem(), b.Elem()))
		case reflect.Struct:
			if x, ok := a.Interface().(time.Time); ok {
				return x.Truncate(time.Microsecond).Equal(b.Interface().(time.Time).Truncate(time.Microsecond))
			}
			for i := range a.NumField() {
				if a.Type().Field(i).IsExported() && !same(a.Field(i), b.Field(i)) {
					return false
				}
			}
			return true
		case reflect.Slice:
			for i := range min(a.Len(), b.Len()) {
				if !same(a.Index(i), b.Index(i)) {
					return false
				}
			}
			return a.Len() == b.Len()
		}
		return reflect.DeepEqual(a.Interface(), b.Interface())
	}
	return same(reflect.ValueOf(a), reflect.ValueOf(b))
}

// todoStageForTest is t's recorded stage.
func todoStageForTest(t todobook.Todo) stages.TodoStage {
	return stages.TodoStage{
		Stage: t.Stage, Kind: t.StageKind, Verified: t.StageVerified,
		PR: t.PRURL, PRs: t.PRs, PRStatus: t.PRStatus, Delivery: t.Delivery, Check: t.Check,
		Phase: t.Phase, WaitState: t.WaitState, RuntimeAt: t.RuntimeAt,
		ObservedWait: t.RuntimeObservedWait, BlockedReport: t.RuntimeBlock, MergeTrain: t.MergeTrain,
	}
}

// bookEditRuntime changes only the stage/runtime projection through the book's stage operation.
func bookEditRuntime(s *Service, id string, fn func(*stages.TodoStage)) {
	if t, ok := s.book().Resident(id); ok {
		st := todoStageForTest(t)
		fn(&st)
		s.book().PublishRuntimeStage(id, st)
	}
}

// restoreTodoInventoryForTest lays down the starting to-dos of a test whose subject is something else (topics, receipts,
// directions, CI...), the way a restart reads them: complete detached rows through the real inventory load. Tests of the
// row writes themselves, of reviews, hand-offs, plan approval and late answers write through writeTodoForTest or the
// service instead. The loaded book is the service's own in every other way: it has the production configuration, so its
// later writes go to the store the service has, and it is published only once the load succeeded.
func restoreTodoInventoryForTest(s *Service, rows map[string]*todobook.Todo, active map[[2]string]string, spaces map[string]string) {
	detached, closed := make(map[string]*todobook.Todo, len(rows)), []db.TodoRow(nil)
	for id, row := range rows {
		if row != nil {
			cp := todobook.CopyTodo(row)
			if cp.Supervision != nil { // a copy keeps only the criteria its DoneWhen names
				cp.Supervision.Criteria = slices.Clone(row.Supervision.Criteria)
			}
			// An inventory load leaves the details of a long closed row in the store, which has none of this row's.
			// Nor does a failed start give up its agents' sessions. The row write after the load says both as they are.
			if cp.DoneAt != nil && (cp.StartError != "" || s.todoDB() != nil && time.Since(*cp.DoneAt) > time.Hour) {
				old, now := todobook.RowFromTodo(cp), time.Now()
				cp.DoneAt, cp.StartError = &now, ""
				closed = append(closed, old)
			}
			detached[id] = &cp
		}
	}
	var loaded atomic.Bool
	active, spaces = maps.Clone(active), maps.Clone(spaces)
	if active == nil {
		active = map[[2]string]string{}
	}
	cfg := s.bookConfig(todobook.WithConfigStore(func() any {
		if st, ok := s.store().(todoStore); ok {
			return st
		}
		if !loaded.Load() {
			return struct{ todoStore }{} // no store: the rows are only what the fixture gives
		}
		return nil
	}))
	b := todobook.New(cfg)
	_, err := b.LoadInventory(context.Background(), todobook.NewInventoryDeps(
		todobook.WithInventoryDepsInventory(func(context.Context, any) (map[string]*todobook.Todo, map[[2]string]string, map[string]string, error) {
			return detached, active, spaces, nil
		}),
		todobook.WithInventoryDepsAttachObservations(func(context.Context, map[string]*todobook.Todo) error { return nil }),
		todobook.WithInventoryDepsStages(func(context.Context) map[string]stages.TodoStage { return map[string]stages.TodoStage{} }),
		todobook.WithInventoryDepsLoadBriefs(func(context.Context) error { return nil }),
	))
	if err != nil {
		panic(err)
	}
	loaded.Store(true)
	for _, row := range closed {
		b.PublishRow(todobook.NewRowUpdateRequest(todobook.WithRowUpdateRequestID(row.ID), todobook.WithRowUpdateRequestRow(row)))
	}
	installBookForTest(s, b)
}

// installBookForTest makes b the service's to-do book, bound to everything New binds the first one to.
func installBookForTest(s *Service, b *todobook.Book) {
	for old := s.workBook.Load(); old != nil && b.Generation() <= old.Generation(); { // no reader takes the new rows for the old ones
		b.RefreshSupervision(context.Background(), "", fixtureLedgerRows{{}})
	}
	s.workBook.Store(b)
	if s.tevents != nil {
		s.tevents.BindBook(b)
	}
	if sent, ok := tokenSyncs.Load(s); ok {
		b.WireTokens(sent.(*tokens.Sync))
	} else {
		s.bindBookTokens(b, nil)
	}
	s.tasks.starts.OnInFlightChange(b.InvalidateWork)
}

// todoSpacesForTest is the space owner index the rows carry.
func todoSpacesForTest(rows map[string]*todobook.Todo) map[string]string {
	spaces := map[string]string{}
	for _, row := range rows {
		if row == nil {
			continue
		}
		for _, sp := range row.Spaces {
			spaces[spaceKey(sp.MachineID, sp.Space)] = row.ID
		}
	}
	return spaces
}

// indexTodoForTest names t the owner of the sessions its open agents run in.
func indexTodoForTest(active map[[2]string]string, t *todobook.Todo) {
	if t.DoneAt != nil {
		return
	}
	for _, a := range t.Agents {
		if a.Active() {
			active[[2]string{a.MachineID, a.SessionID}] = t.ID
		}
	}
}

// seedTodoMap adds the given rows to the resident ones, as the starting point of a test (restoreTodoInventoryForTest).
func seedTodoMap(s *Service, rows map[string]*todobook.Todo) {
	bookForSeed(s)
	all, active := todoRowsForTest(s), todoActiveForTest(s)
	for id, t := range rows {
		if t == nil {
			continue
		}
		if t.ID == "" {
			t.ID = id
		}
		all[id] = t
		indexTodoForTest(active, t)
	}
	restoreTodoInventoryForTest(s, all, active, todoSpacesForTest(all))
}

// resetBookForStore swaps in a fresh, unloaded book so a test that swapped the store can drive the first load failure.
func resetBookForStore(s *Service) { installBookForTest(s, todobook.New(s.bookConfig())) }

// bookSetActiveSession names the to-do the owner of the session; its row stays as it is.
func bookSetActiveSession(s *Service, machine, session, id string) {
	bookSetActiveKeyForTest(s, [2]string{machine, session}, id)
}

func bookSetActiveKeyForTest(s *Service, key [2]string, id string) {
	editInventoryForTest(s, func(_ map[string]*todobook.Todo, active map[[2]string]string) { active[key] = id })
}

func bookDeleteActiveSession(s *Service, machine, session string) {
	bookDeleteActiveKeyForTest(s, [2]string{machine, session})
}

func bookDeleteActiveKeyForTest(s *Service, key [2]string) {
	editInventoryForTest(s, func(_ map[string]*todobook.Todo, active map[[2]string]string) { delete(active, key) })
}

// editInventoryForTest lays down the resident rows and session owners as fn leaves them: a starting point in which the
// two need not agree, which no write of the book reaches.
func editInventoryForTest(s *Service, fn func(rows map[string]*todobook.Todo, active map[[2]string]string)) {
	rows, active := todoRowsForTest(s), todoActiveForTest(s)
	fn(rows, active)
	restoreTodoInventoryForTest(s, rows, active, todoSpacesForTest(rows))
}

// fixtureTodoDeleteStore keeps map replacement out of the real store. The embedded interface supplies the rest of
// db.PersonalTodoStore; Remove only calls DeletePersonalTodo when this test-only adapter is present.
type fixtureTodoDeleteStore struct {
	db.PersonalTodoStore
}

func (fixtureTodoDeleteStore) DeletePersonalTodo(context.Context, string) error { return nil }

// bookDeleteRow removes a resident row through the book's eviction path without deleting stored data.
func bookDeleteRow(s *Service, id string) {
	_, _, _ = s.book().Remove(context.Background(), todobook.NewRemoveRequest(todobook.WithRemoveRequestID(id), todobook.WithRemoveRequestCurrent(func(got string) (todobook.Todo, bool) { return s.book().Resident(got) }), todobook.WithRemoveRequestPersonal(fixtureTodoDeleteStore{})))
}

// bookReleaseFirstAgent marks the first linked agent released; the session owners stay as they are.
func bookReleaseFirstAgent(s *Service, id string) {
	now := time.Now()
	bookEditFull(s, id, func(t *todobook.Todo) { t.Agents[0].ReleasedAt = &now })
}

// setTodoDoneAt writes a completion timestamp and done-by onto a resident row through the book's row operation,
// preserving the ledger and agents.
func setTodoDoneAt(s *Service, id string, at time.Time, doneBy string) {
	t, ok := s.book().Resident(id)
	if !ok {
		return
	}
	row := todobook.RowFromTodo(t)
	row.DoneAt = &at
	row.DoneBy = doneBy
	_, _ = s.book().PublishRow(todobook.NewRowUpdateRequest(todobook.WithRowUpdateRequestID(id), todobook.WithRowUpdateRequestRow(row)))
}

// bookEditRow applies fn to a detached copy of the resident row and commits it as a row write, which also settles who owns
// its agents' sessions; what a row write does not carry is then laid down (layTodoForTest).
func bookEditRow(s *Service, id string, fn func(*todobook.Todo)) {
	t, ok := s.book().Resident(id)
	if !ok {
		return
	}
	fn(&t)
	_, _ = s.book().PublishRow(todobook.NewRowUpdateRequest(todobook.WithRowUpdateRequestID(id), todobook.WithRowUpdateRequestRow(todobook.RowFromTodo(t))))
	got, _ := s.book().Resident(id)
	for i := range min(len(got.Agents), len(t.Agents)) {
		t.Agents[i].ResumeInvalidatedAt = got.Agents[i].ResumeInvalidatedAt
	}
	if !sameForTest(got, t) {
		layTodoForTest(s, t, todoActiveForTest(s))
	}
}

// todoCount is how many todos there are.
func todoCount(s *Service) int {
	return len(s.book().TreeRows())
}

// Tell keeps what the manager told the hub of the nodes (fleet.*).
func (f *fakeHub) Tell(event string, params any) error {
	b, err := json.Marshal(params)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.told = append(f.told, told{event, b})
	hook := f.onTell
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

type told struct {
	event  string
	params json.RawMessage
}

// launcherAgent is the agent a launcher starts in these tests: the one its name starts with, else claude.
func launcherAgent(name string) string {
	for _, other := range []string{"codex", "gemini", "traex"} {
		if strings.HasPrefix(name, other) {
			return other
		}
	}
	return "claude"
}

func (f *fakeHub) fakeModel(t testing.TB) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ownModels || f.hello.Models.AI.BaseURL != "" {
		return
	}
	jsonOnly := strings.TrimSpace(prompts.RenderJSONOnly(""))
	tabName := prompts.RenderTabName()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.modelRequests++
		f.mu.Unlock()
		if r.Method == http.MethodGet && r.URL.Path == "/" { // a node's port probe (node/ports.go), not this test's client
			http.NotFound(w, r)
			return
		}
		var in struct {
			System   string `json:"system"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		user := ""
		if len(in.Messages) > 0 {
			user = in.Messages[0].Content
		}
		f.mu.Lock()
		reply, fail, down, delay, stop := "", false, false, time.Duration(0), "end_turn"
		var judgeBy func(string) string
		var judgeFails bool
		var tabModelGate <-chan struct{}
		var tabModelEntered chan struct{}
		switch {
		case in.System == tabName:
			f.tabAsked = append(f.tabAsked, in.System+"\n---\n"+user)
			reply = f.tabReply
			tabModelGate, tabModelEntered = f.tabModelGate, f.tabModelEntered
		case strings.HasPrefix(in.System, "You tag a piece of text"): // information tagging (info_tag.go)
			f.infoTagAsked = append(f.infoTagAsked, modelCall{in.System, user})
			reply, fail = cmp.Or(f.infoTag, `{"categories":[]}`), f.infoTagFails
			delay = f.infoTagModelDelay
			if strings.Contains(in.System, "proposed for delivery outside Persona") {
				delay = f.OutboundPrivacyModelDelay
			}
		case strings.HasPrefix(in.System, "You sort a note the owner jotted down"): // quick capture (captures/capture_sort.go)
			f.captureSortAsked = append(f.captureSortAsked, modelCall{in.System, user})
			reply, fail = f.captureSort, f.captureSort == ""
		case strings.Contains(in.System, "起一个待办标题"): // a task's todo (todo_titles.go): none unless the test gives one
			f.todoTitleAsked = append(f.todoTitleAsked, modelCall{in.System, user})
			reply, fail = f.todoTitleReply, f.todoTitleErr != nil
		case strings.Contains(in.System, "盯着用户电脑上的编程 Agent") || strings.HasPrefix(in.System, "You watch coding Agents") || strings.HasPrefix(in.System, "ユーザー（呼び方："): // the Agents triage (agents_triage.go)
			f.triageAsked = append(f.triageAsked, modelCall{strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(in.System), jsonOnly)), user})
			reply, fail = f.triage, f.triage == ""
		case strings.Contains(in.System, "向 Persona 的一次汇报转述成一句话") || strings.HasPrefix(in.System, "Paraphrase one report") || strings.HasPrefix(in.System, "開発AgentからPersonaへの一回の報告"): // the Progress row's line (reports.go)
			f.reportLineAsked = append(f.reportLineAsked, modelCall{in.System, user})
			reply, fail = f.reportLine, f.reportLine == ""
		case strings.Contains(in.System, "先替用户判断 Agent 的提问") || strings.HasPrefix(in.System, "You first assess questions") || strings.HasPrefix(in.System, "ユーザーのAgentからの質問を、まず"): // the delegate (delegate.go)
			f.delegateAsked = append(f.delegateAsked, modelCall{strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(in.System), jsonOnly)), user})
			reply, fail = f.delegate, f.delegate == ""
		case strings.Contains(in.System, "给一件做完的任务记结论"): // the outcome of a finished task (todo_outcome.go)
			f.outcomeAsked = append(f.outcomeAsked, modelCall{in.System, user})
			reply, fail = f.outcome, f.outcome == ""
		case strings.Contains(in.System, `{"lessons":[`): // the lessons of an accepted task (task_lessons.go), in any language
			f.lessonsAsked = append(f.lessonsAsked, modelCall{in.System, user})
			reply, fail = f.lessons, f.lessons == ""
		case strings.HasSuffix(strings.TrimSpace(in.System), jsonOnly) && !strings.HasPrefix(in.System, "Write the What's New highlights"):
			f.judged++
			f.judgeAsked = append(f.judgeAsked, user)
			reply, fail, delay, judgeBy = f.judge, f.judge == "", f.judgeDelay, f.judgeBy
			if f.judgeFails > 0 {
				f.judgeFails--
				judgeFails = true
			}
		case f.noModel:
			fail = true
		default:
			f.asked = append(f.asked, modelCall{in.System, user})
			if len(f.replies) > 0 {
				reply = f.replies[min(len(f.asked), len(f.replies))-1]
			}
			if n := len(f.asked); n <= len(f.answers) {
				delay = f.answers[n-1].delay
				stop = cmp.Or(f.answers[n-1].stop, stop)
			}
			down = f.modelDown
		}
		f.mu.Unlock()
		if judgeBy != nil {
			reply = judgeBy(user)
			fail = reply == ""
		}
		if judgeFails {
			fail = true
		}
		if tabModelEntered != nil {
			close(tabModelEntered)
		}
		if tabModelGate != nil {
			select {
			case <-tabModelGate:
			case <-r.Context().Done():
				return
			}
		}
		if fail {
			http.Error(w, `{"error":{"message":"no model"}}`, http.StatusBadRequest)
			return
		}
		if down {
			http.Error(w, `{"error":{"message":"upstream unavailable"}}`, http.StatusBadGateway)
			return
		}
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": reply}}, "stop_reason": stop})
	}))
	t.Cleanup(srv.Close)
	key := filepath.Join(t.TempDir(), "key")
	// ai shares a quota hold by address and credential. A recycled test port belongs to a new fixture.
	if err := os.WriteFile(key, []byte(randomHex(16)), 0o600); err != nil {
		t.Fatal(err)
	}
	f.hello.Models.AI = ai.Config{BaseURL: srv.URL, APIKeyFile: key, Model: "fake"}
}

// lastTurns is the last n turns of items, as the node pages a transcript (transcript.File.PageTurns): a turn opens
// with a prompt the node counts (nodePagePrompt), so the page also holds the turns before it that opened with an
// injected prompt (a scheduled run's, a wake, a supervision prompt). Counting those as turns made the page of a reused
// scheduled chat hold only the current run, which is how #8874 got past the tests.
func lastTurns(items []proto.Item, n int) []proto.Item {
	start := len(items)
	for seen := 0; start > 0 && seen < n; {
		start--
		if nodePagePrompt(items[start]) {
			seen++
		}
	}
	return items[start:]
}

// nodePagePrompt is transcript.pagePrompt (not exported): a user question, not a turn Persona woke. TestLastTurnsPagesLikeTheNode
// holds the two together on a real transcript.
func nodePagePrompt(it proto.Item) bool {
	if it.Role != "user" || it.Kind != proto.KindText || it.Queued || it.Wake || it.Injected != nil {
		return false
	}
	return it.ClientMsgID != "" || it.From != "" || prompts.ParseInjected(it.Text) == nil
}

// fakeAnswer delays a fake model answer and optionally stops it as max_tokens.
type fakeAnswer struct {
	delay time.Duration
	stop  string
}

// modelRecordOf is what s's model configuration has purpose set to.
func modelRecordOf(t *testing.T, s *Service, purpose string) models.ModelRecord {
	t.Helper()
	r, err := s.models().ModelRecord(context.Background(), purpose)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// setModel sets purpose to b in s's model configuration.
func setModel(t *testing.T, s *Service, purpose string, b ModelBinding) {
	t.Helper()
	r := modelRecordOf(t, s, purpose)
	if err := s.models().SaveModel(context.Background(), purpose, models.ModelRecord{Revision: r.Revision, Binding: b}); err != nil {
		t.Fatal(err)
	}
}

var todosFlush sync.Map // *Service -> *sync.Map: its {"type":"todos"} push still settling (withSettings)

// todosTold waits until no {"type":"todos"} waits for the rest of its write (todosPushSoon), in real time in a test; in
// a cleanup it sends the one still settling at once. The events the apps were sent include every to-do change so far.
func todosTold(t testing.TB, s *Service) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(2 * time.Millisecond) { // sleep-ok: waits for the settle timer
		if last, ok := todosFlush.Load(s); ok && t.Context().Err() != nil { // a cleanup's: t.Context() ends before them
			last.(*sync.Map).Range(func(k, run any) bool { last.(*sync.Map).Delete(k); go run.(func())(); return true }) // not here: the 5 s below bounds a stuck send
		}
		n := s.tpush.Sending()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("a todos event still waits after 5 s")
		}
	}
}

// directionsOn has s's directions run on a test's clock and timers. What they held in memory only is gone.
func directionsOn(s *Service, now func() time.Time, after func(time.Duration, func()) *time.Timer) {
	s.directions().Stop()
	s.directionsOwner.Store(directionowner.New(s, now, after))
}

// editDirections has s hold its direction records as edit leaves them; setDirections, records and no other.
func editDirections(t testing.TB, s *Service, edit func(map[string]*directionowner.Direction)) {
	t.Helper()
	at := s.storeAccessor()
	defer s.setStore(at)
	directiontest.Edit(t, s.directions(), s.store(), func(st Store) { s.setStore(func() Store { return st }) }, edit)
}

func setDirections(t testing.TB, s *Service, records map[string]*directionowner.Direction) {
	t.Helper()
	editDirections(t, s, func(m map[string]*directionowner.Direction) {
		clear(m)
		maps.Copy(m, records)
	})
}

// tellStuck has the leaders' reports hold tasks as told to be stuck at at.
func tellStuck(t testing.TB, s *Service, at time.Time, tasks ...string) {
	t.Helper()
	for _, id := range tasks {
		if told, err := s.directions().TellReports(t.Context(), at, []directionowner.LeaderReport{directionowner.StuckReport(id)}); err != nil || len(told) != 1 {
			t.Fatalf("tell %s stuck: %v %v", id, told, err)
		}
	}
}

func loadedQueue(t *testing.T, s *Service, id string) *TaskQueue {
	t.Helper()
	loaded, err := s.loadPlan(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return loaded.Tasks[0].Queue
}

func busyStale(d *resourceDevs) {
	busyOverloaded(d)
	d.samples["busy"].T = time.Now().Add(-admissionSampleFresh - time.Minute).Unix()
}

func visibilityTestConfig() *assistantwire.InboxVisibilityConfig {
	return &assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}, Chats: []string{"synthetic-private"}}
}

// drivenChannels hosts channels whose runs the test follows itself: a run is live as soon as it waits, and nothing
// watches it, so what the run does is only what the test calls.
type drivenChannels struct{ channelHost }

func (drivenChannels) Watch(*channelbook.Turn)                            {}
func (drivenChannels) Follow(t *channelbook.Turn, _ []channelbook.Folded) { t.Watch() }

// driveChannels has s's channels driven by the test on clock now, over what s's store keeps of them.
func driveChannels(s *Service, now func() time.Time) *channelbook.Book {
	b := channelbook.New(drivenChannels{channelHost{s}}, now)
	s.channelBook.Store(b)
	return b
}

// keepRuns has s's channels wait for runs alone, as a manager that takes them over from the store finds them: live,
// with nothing seen of their turns yet.
func keepRuns(s *Service, now func() time.Time, runs ...*channel.Run) *channelbook.Book {
	st := map[string]any{}
	_, _ = s.store().Setting(context.Background(), channelbook.StateKey, &st)
	st["runs"] = runs
	if err := s.store().PutSetting(context.Background(), channelbook.StateKey, st); err != nil {
		panic(err)
	}
	b := driveChannels(s, now)
	for _, t := range b.Lost() {
		t.Watch()
	}
	return b
}

// storedChannels is what the store keeps of the channels' state, storedChannelPrefs of each one's settings.
type (
	storedChannels struct {
		Runs          []*channel.Run      `json:"runs"`
		Seen          map[string][]string `json:"seen"`
		ChannelAnchor channel.Anchors     `json:"channel_anchor"`
	}
	storedChannelPrefs struct {
		Target       *channel.Target              `json:"target"`
		ThreadTopics *assistantwire.ChannelTopics `json:"thread_topics"`
	}
)

// keepAsks has s's channels wait for asks alone, as its store keeps them.
func keepAsks(t testing.TB, s *Service, asks ...*channel.Ask) {
	t.Helper()
	if err := s.store().PutSetting(t.Context(), channelbook.StateKey, map[string]any{"asks": asks}); err != nil {
		t.Fatal(err)
	}
	s.channelBook.Store(nil) // read from the store on first use
}

// liveTurn is run r as it is followed now.
func liveTurn(s *Service, r *channel.Run) *channelbook.Turn {
	t, ok := s.channels().Turn(r.ID)
	if !ok {
		panic("run " + r.ID + " is not followed")
	}
	return t
}

// finishRun ends r's turn with res as its watcher does; r is then the run as that left it.
func finishRun(s *Service, r *channel.Run, res *channel.Result) (unrelated bool) {
	t := liveTurn(s, r)
	unrelated = s.finishChannelRun(t, res)
	*r = t.Run()
	return unrelated
}

// asked reports whether the conversation was asked again for run r's answer; r is then the run as it is now.
func asked(s *Service, r *channel.Run) bool {
	*r = liveTurn(s, r).Run()
	return r.Asked()
}

// runWaits reports whether the channels still wait for run id.
func runWaits(s *Service, id string) bool {
	_, waits := s.channels().Run(id)
	return waits
}

// setStage has st in memory as task id's stage, unsaved.
func setStage(s *Service, id string, st stages.TodoStage) {
	s.stages().All(context.Background())
	for !s.stages().Return(map[string]stages.TodoStage{id: st}, func() bool { return true }) {
		runtime.Gosched()
	}
}

// changeStage makes change to open task id's stage, saves it, and shows it on the to-do and to its Agents.
func changeStage(t testing.TB, s *Service, id string, change func(*stages.TodoStage)) {
	t.Helper()
	st := s.taskStage(t.Context(), id)
	change(&st)
	setStage(s, id, st)
	if _, err := s.changeTaskRuntime(t.Context(), id, func(_ *todobook.Todo, f stages.Follower) (bool, error) {
		return s.stages().StartSent(t.Context(), id, st.CreationRun, f) // saves and shows the stage as it is
	}); err != nil {
		t.Fatal(err)
	}
}

// originsIdle reports whether no origins backfill of s runs in the background.
func originsIdle(s *Service) bool {
	const loop = "origins.(*Book).backfillLoop("
	return !slices.ContainsFunc(goroutineStacks(), func(stack string) bool {
		return strings.Contains(stack, "origins.(*Book).Changed") &&
			(!strings.Contains(stack, loop) || strings.Contains(stack, fmt.Sprintf("%s%p", loop, s.origins())))
	})
}

// storeOrigin stores conversation id's origin with fields as given, which no start would note, and has s read it.
func storeOrigin(t testing.TB, s *Service, id string, fields map[string]any) {
	t.Helper()
	waitFor(t, "the conversation origins backfill", func() bool { return originsIdle(s) })
	kept := map[string]any{}
	if _, err := s.store().Setting(t.Context(), origins.Key, &kept); err != nil {
		t.Fatal(err)
	}
	kept[id] = fields
	if err := s.store().PutSetting(t.Context(), origins.Key, kept); err != nil {
		t.Fatal(err)
	}
	s.originsBook.Store(nil)
	s.origins().Of(t.Context(), id)
}

// backfillOrigin has s's backfill find conversation id, titled title, on machine.
func backfillOrigin(t testing.TB, s *Service, machine, id, title string) {
	t.Helper()
	if _, _, err := s.origins().Backfill(t.Context(), machine, []proto.Session{{SessionID: id, Assistant: true, Title: title}}, false); err != nil {
		t.Fatal(err)
	}
}

// reportTap stands between a Service's report queue and what sends its reports, and notes each batch: the queue tells
// nobody what waits in it. A probe is a report of no task that finds out; it goes no further than the tap.
type reportTap struct {
	reports.Sender
	hold   bool // nothing is sent: every report goes on waiting
	mu     sync.Mutex
	probes int
	seen   map[string][]reports.Report // by probe: the batch it was in
	left   int                         // how many reports the last send gave back
}

const reportProbe = "report-probe-"

var reportTaps sync.Map // *Service -> *reportTap

// tapReports gives s a new report queue with these delays (0: the product's), before anything waits in it.
func tapReports(t testing.TB, s *Service, delay, retry time.Duration, hold bool) {
	p := &reportTap{Sender: taskHost{s}, hold: hold, seen: map[string][]reports.Report{}}
	if old := s.tasks.reportQueue.Swap(reports.NewQueue(p, delay, retry)); old != nil {
		old.Stop()
	}
	reportTaps.Store(s, p)
	t.Cleanup(func() { reportTaps.Delete(s) })
}

func (p *reportTap) SendReports(batch []reports.Report) (left []reports.Report, tried bool) {
	var probes []string
	batch = slices.DeleteFunc(batch, func(r reports.Report) bool {
		probe := strings.HasPrefix(r.Todo(), reportProbe)
		if probe {
			probes = append(probes, r.Todo())
		}
		return probe
	})
	switch {
	case p.hold:
		left = batch
	case len(batch) > 0:
		left, tried = p.Sender.SendReports(slices.Clone(batch))
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.left = len(left)
	for _, id := range probes {
		p.seen[id] = batch
	}
	return left, tried
}

// nextReports waits until the reports of s waiting now were sent (held: put back), and returns them.
func nextReports(t testing.TB, s *Service) (batch []reports.Report) {
	t.Helper()
	v, ok := reportTaps.Load(s)
	if !ok {
		t.Fatal("no tapReports for this Service")
	}
	p := v.(*reportTap)
	p.mu.Lock()
	p.probes++
	id := fmt.Sprint(reportProbe, p.probes)
	p.mu.Unlock()
	s.reports().Add(reports.New(id, reports.Done, "", nil))
	waitFor(t, "the report queue", func() (sent bool) {
		p.mu.Lock()
		defer p.mu.Unlock()
		batch, sent = p.seen[id]
		return sent
	})
	return batch
}

// waitingReport is the report of task id waiting now.
func waitingReport(t testing.TB, s *Service, id string) (r reports.Report, waits bool) {
	t.Helper()
	batch := nextReports(t, s)
	if i := slices.IndexFunc(batch, func(r reports.Report) bool { return r.Todo() == id }); i >= 0 {
		return batch[i], true
	}
	return r, false
}

// waitReportQueue waits until no report of s waits or is being sent, including batches that produce no card.
func waitReportQueue(t testing.TB, s *Service) {
	t.Helper()
	for len(nextReports(t, s)) > 0 {
	}
}

// reportsLeft is how many reports the last send of s gave back to the queue.
func reportsLeft(s *Service) int {
	v, _ := reportTaps.Load(s)
	p := v.(*reportTap)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.left
}

// announcedSince reports whether the channels were told of card ix as raised at its time or later: only then do they
// refuse an earlier raising of it. Asking changes nothing for ix itself.
func announcedSince(s *Service, ix proto.Interaction) bool {
	ix.CreatedAt = ix.CreatedAt.Add(-time.Millisecond)
	return !s.channels().Announced(ix)
}

// setChannelTestClock has s's channels, as the store keeps them, go by now.
func (s *Service) setChannelTestClock(now func() time.Time) {
	s.channelBook.Store(channelbook.New(channelHost{s}, now))
}

// restartedOnTimed is restartedOn with times as the supervision timings, set before main is listed: a restored
// digest can go out from there on.
func restartedOnTimed(t *testing.T, st Store, times superviseTimings) (*Service, *fakeHub) {
	t.Helper()
	s, f := newTaskServiceOn(t, st)
	superviseTimed(t, s, times)
	f.mu.Lock()
	f.hello.Assistant.MachineID = "server"
	f.known["conv1"] = true
	f.mu.Unlock()
	// Settings changes can deliver a restored digest at once, so list main before they can look it up (#13418).
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	return s, f
}

// todoRowsForTest is a detached copy of the resident rows.
func todoRowsForTest(s *Service) map[string]*todobook.Todo {
	var rows map[string]*todobook.Todo
	s.book().WithActiveRunsRead(func(_ map[[2]string]string, live map[string]*todobook.Todo) { rows = live })
	return rows
}

// todoActiveForTest is a detached copy of the session owners.
func todoActiveForTest(s *Service) map[[2]string]string {
	var active map[[2]string]string
	s.book().WithActiveRunsRead(func(live map[[2]string]string, _ map[string]*todobook.Todo) { active = live })
	return active
}

// replaceTodoRowsForTest makes rows the only resident to-dos, as a restart with just those stored would. The store the
// service has is neither read nor written, nor taken away from it meanwhile.
func replaceTodoRowsForTest(s *Service, rows map[string]*todobook.Todo) {
	all, active := map[string]*todobook.Todo{}, map[[2]string]string{}
	for id, t := range rows {
		if t == nil {
			continue
		}
		if t.ID == "" {
			t.ID = id
		}
		all[t.ID] = t
		indexTodoForTest(active, t)
	}
	restoreTodoInventoryForTest(s, all, active, todoSpacesForTest(all))
}

// replaceActiveForTest makes owners the only session owners; the rows stay as they are.
func replaceActiveForTest(s *Service, owners map[[2]string]string) {
	editInventoryForTest(s, func(_ map[string]*todobook.Todo, active map[[2]string]string) {
		clear(active)
		maps.Copy(active, owners)
	})
}

// resetColdBookForTest drops what the book holds: Loaded reports false until something reads the store again.
func resetColdBookForTest(s *Service) *todobook.Book {
	resetBookForStore(s)
	return s.book()
}

// clearTodoRowsForTest removes every resident row without loading the store.
func clearTodoRowsForTest(s *Service) {
	for id := range todoRowsForTest(s) {
		bookDeleteRow(s, id)
	}
}

// restartBookKeepingRowsForTest resets report/timer state like a restart while keeping storeless rows.
func restartBookKeepingRowsForTest(s *Service) { replaceTodoRowsForTest(s, todoRowsForTest(s)) }

// publishTodoRowForTest applies a test mutation to the resident to-do through the book's committed-row operation, keeping
// its agents, supervision and indexes.
func publishTodoRowForTest(s *Service, id string, mutate func(*db.TodoRow)) todobook.Todo {
	cur, ok := s.book().Resident(id)
	if !ok {
		return todobook.Todo{}
	}
	row := todobook.RowFromTodo(cur)
	mutate(&row)
	effects, _ := s.book().PublishRow(todobook.NewRowUpdateRequest(todobook.WithRowUpdateRequestID(id), todobook.WithRowUpdateRequestRow(row)))
	return effects.Out()
}

// setDoneAtForTest applies a completion timestamp through the row operation.
func setDoneAtForTest(s *Service, id string, at time.Time) {
	publishTodoRowForTest(s, id, func(row *db.TodoRow) { row.DoneAt = &at })
}

// setReopenedAtForTest applies a reopen timestamp through the row operation.
func setReopenedAtForTest(s *Service, id string, at time.Time) {
	publishTodoRowForTest(s, id, func(row *db.TodoRow) { row.ReopenedAt = &at })
}

// setUpdatedAtForTest applies an update timestamp through the row operation.
func setUpdatedAtForTest(s *Service, id string, at time.Time) {
	publishTodoRowForTest(s, id, func(row *db.TodoRow) { row.UpdatedAt = at })
}

// setStageVerifiedForTest toggles the recorded stage verification through the book's stage operation, preserving the
// existing stage record.
func setStageVerifiedForTest(s *Service, id string, verified bool) {
	cur, ok := s.book().Resident(id)
	if !ok {
		return
	}
	s.book().SetStage(id, stages.TodoStage{Stage: cur.Stage, Kind: cur.StageKind, Verified: verified})
}

// updateSupervision commits one ledger change as the book's ledger commits do, for a starting state no single operation
// of the book reaches: the real store takes it under the version read here, and the book reads it back.
func (s *Service) updateSupervision(ctx context.Context, id string, change func(*todobook.Supervision) bool) (todobook.Supervision, bool, error) {
	return s.updateSupervisionAt(ctx, id, time.Now().UTC(), change)
}

func (s *Service) updateSupervisionAt(ctx context.Context, id string, now time.Time, change func(*todobook.Supervision) bool) (todobook.Supervision, bool, error) {
	t, ok := s.book().Now(id)
	if !ok {
		return todobook.Supervision{}, false, db.ErrTodoNotFound
	}
	v := t.Supervision.Clone()
	if v == nil {
		v = (&todobook.Supervision{}).Clone()
	}
	prior, before, park := v.UpdatedAt, v.State, v.Parking()
	var parkedAt time.Time
	if park != nil {
		parkedAt = park.At
	}
	if !change(v) {
		return *v, false, nil
	}
	v.Criteria, v.UpdatedAt = db.AlignTodoCriteria(v.DoneWhen, v.Criteria), now.UTC()
	if n := len(v.Reviews); n > 0 && v.State == todobook.ReviewPending {
		if p := &v.Reviews[n-1]; p.AgentWait != nil && p.AgentWait.Outcome == "" && !todobook.AgentWaitConditionMet(t, p) {
			v.State, v.PendingSince = todobook.ReviewParked, nil
		}
	}
	if p := v.Parking(); park != nil && (p == nil || !p.At.Equal(parkedAt)) {
		for i := len(v.Reviews) - 1; i >= 0; i-- {
			if r := &v.Reviews[i]; r.Verdict == todobook.ReviewParked && r.At.Equal(parkedAt) {
				r.ParkEndedAt = v.UpdatedAt
				if i+1 < len(v.Reviews) {
					r.ParkEndedAt = v.Reviews[i+1].At
				}
				break
			}
		}
	}
	v.PendingSince = taskapp.PendingSince(before, v.State, v.PendingSince, v.UpdatedAt)
	v.CardlessToldAt = taskapp.CardlessToldSince(before, v.State, v.CardlessToldAt)
	row := v.Row(id)
	if st := s.supervisionDB(); st != nil && s.todoDB() != nil {
		row.StateGuard.PriorAt = &prior
		if err := records.SaveReviews(ctx, st, row, &v.Reviews); err != nil {
			if errors.Is(err, db.ErrTodoSupervisionChanged) {
				s.book().RefreshSupervision(ctx, id, st)
			}
			return todobook.Supervision{}, false, err
		}
		if saved, _ := s.todoDB().GetTodo(ctx, id); saved != nil && saved.StateRevision > t.StateRevision {
			publishTodoRowForTest(s, id, func(r *db.TodoRow) { r.StateRevision = saved.StateRevision })
		}
	} else {
		publishTodoRowForTest(s, id, func(r *db.TodoRow) { r.StateRevision++ })
	}
	s.book().RefreshSupervision(ctx, id, fixtureLedgerRows{row})
	s.todosChanged(ctx)
	return *v, true, nil
}

// seedSupervisionCopy returns a detached copy of a resident fixture ledger.
func seedSupervisionCopy(t testing.TB, s *Service, id string) todobook.Supervision {
	t.Helper()
	cur, ok := s.book().Resident(id)
	if !ok {
		t.Fatalf("todo %s missing", id)
	}
	if cur.Supervision == nil {
		return todobook.Supervision{}
	}
	return *cur.Supervision
}

// seedSupervisionValue writes a fixture ledger as an explicit detached value through the book's concrete restore
// operation. Tests build the desired ledger from a resident copy instead of passing a mutation callback.
type fixtureLedgerRows []db.TodoSupervisionRow

func (rows fixtureLedgerRows) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	return rows, nil
}

// mustResident returns a detached resident row or fails the test, preserving the old missing-row checks.
func mustResident(t testing.TB, s *Service, id string) todobook.Todo {
	t.Helper()
	row, ok := s.book().Resident(id)
	if !ok {
		t.Fatalf("todo %s missing", id)
	}
	return row
}

// mustNow returns one warmed resident row or fails the test.
func mustNow(t testing.TB, s *Service, id string) todobook.Todo {
	t.Helper()
	row, ok := s.book().Now(id)
	if !ok {
		t.Fatalf("todo %s missing", id)
	}
	return row
}

// seedSupervisionValue restores a fixture ledger through the same store-read path used after a supervision conflict.
// Persistent tests write the row to their real store; storeless tests supply the row through a read-only fixture store.
func seedSupervisionValue(ctx context.Context, s *Service, id string, v todobook.Supervision) (todobook.Supervision, bool, error) {
	if cur, ok := s.book().Resident(id); ok && cur.Supervision != nil {
		prior := cur.Supervision.UpdatedAt
		v.UpdatedAt = cmp.Or(v.UpdatedAt, time.Now().UTC())
		row := v.Row(id)
		row.StateGuard.PriorAt = &prior
		return seedSupervisionRow(ctx, s, id, v, row)
	}
	row := v.Row(id)
	return seedSupervisionRow(ctx, s, id, v, row)
}

func seedSupervisionRow(ctx context.Context, s *Service, id string, v todobook.Supervision, row db.TodoSupervisionRow) (todobook.Supervision, bool, error) {
	if st := s.supervisionDB(); st != nil && s.todoDB() != nil {
		if err := st.PutTodoSupervision(ctx, row); err != nil {
			return todobook.Supervision{}, false, err
		}
		if !s.book().RefreshSupervision(ctx, id, st) {
			return todobook.Supervision{}, false, db.ErrTodoNotFound
		}
	} else if !s.book().RefreshSupervision(ctx, id, fixtureLedgerRows{row}) {
		return todobook.Supervision{}, false, db.ErrTodoNotFound
	}
	cur, ok := s.book().Resident(id)
	if !ok || cur.Supervision == nil {
		return v, true, nil
	}
	return *cur.Supervision, true, nil
}

// commitGate parks a review at a real store reply boundary. The first call announces entry; every call then waits
// until unlock. Tests perform the concurrent owner activity while the review is inside the store call, so no sleep
// or private book lock is involved.
type commitGate struct {
	entered    chan struct{}
	release    chan struct{}
	enterOnce  sync.Once
	unlockOnce sync.Once
}

func newCommitGate(t testing.TB) *commitGate {
	t.Helper()
	g := &commitGate{entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(g.unlock)
	return g
}

func (g *commitGate) enter() {
	g.enterOnce.Do(func() { close(g.entered) })
	<-g.release
}

func (g *commitGate) waitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-g.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("review did not reach its store write boundary")
	}
}

func (g *commitGate) unlock() {
	g.unlockOnce.Do(func() { close(g.release) })
}

// writeTodoAgentMembership writes one membership in its boundary, without what follows a link.
func (s *Service) writeTodoAgentMembership(ctx context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, mode todoAgentLinkMode, runs ...*db.TodoRun) error {
	_, err := s.book().LinkAgent(ctx, s.agentLinkRequest(ctx, todoID, mid, sid, title, cwd, agent, startError, source, via, mode), runs...)
	return err
}

// bookLockFree says whether take, a read under one of the book's locks, comes back: nobody holds that lock.
func bookLockFree(take func()) bool {
	done := make(chan struct{})
	go func() { take(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(time.Second):
		return false
	}
}

// bookWriterFree says whether nobody holds the to-do writer.
func bookWriterFree(s *Service) bool {
	return bookLockFree(func() { s.book().ResidentForAnswer("") })
}

// bookLedgerFree says whether nobody holds the ledger's writer.
func bookLedgerFree(s *Service) bool {
	return bookLockFree(func() {
		_, _ = s.book().RecordAssignment(context.Background(), "", "", "", time.Now(), nil, false)
	})
}
