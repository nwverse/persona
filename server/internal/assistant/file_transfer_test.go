package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// newFileTransferTest is a manager carrying "mac" (the caller's), "box", and "lab" (legacy trust="work"), all online.
func newFileTransferTest(t *testing.T) *fleetTest {
	t.Helper()
	ft := newFleetTest(t)
	ft.d.add("box", "Box")
	ft.d.add("lab", "Lab").trust = "work"
	ft.f.devices = []Device{{ID: "mac", Name: "Mac", Online: true}, {ID: "box", Name: "Box", Online: true}, {ID: "lab", Name: "Lab", Online: true}}
	ft.f.hello.Assistant.MachineID = "mac" // the assistant's computer
	return ft
}

func (ft *fleetTest) fileTransfer(machine, session, args string, assistant bool) proto.ToolResult {
	return ft.s.mcpCall(context.Background(), machine, session, fileTransferTool, json.RawMessage(args), assistant)
}

func (ft *fleetTest) transfersAsked() []devices.AgentTransfer {
	ft.d.mu.Lock()
	defer ft.d.mu.Unlock()
	return append([]devices.AgentTransfer(nil), ft.d.transfers...)
}

// Agents and assistant conversations both get file_transfer, unless manager.json turns it off; then a call copies
// nothing and says how to turn it on.
func TestFileTransferIsListedForAgentsAndTheAssistant(t *testing.T) {
	ft := newFileTransferTest(t)
	for _, assistant := range []bool{false, true} {
		if !toolListed(ft.s.mcpTools(context.Background(), assistant), fileTransferTool) {
			t.Fatalf("file_transfer not listed (assistant %v)", assistant)
		}
	}
	off := false
	ft.f.hello.Agents.FileTransfer.Enabled = &off
	for _, assistant := range []bool{false, true} {
		if toolListed(ft.s.mcpTools(context.Background(), assistant), fileTransferTool) {
			t.Fatalf("file_transfer listed while off (assistant %v)", assistant)
		}
	}
	r := ft.fileTransfer("mac", "s1", `{"direction":"send","machine":"box","path":"~/a.pdf"}`, false)
	if !r.IsError || !strings.Contains(resultText(r), "agents.file_transfer.enabled") || len(ft.transfersAsked()) != 0 {
		t.Fatalf("off: %q, %v", resultText(r), ft.transfersAsked())
	}
}

// send copies from the caller's computer to the one named (by id or name), fetch the other way; who called and how is
// handed over for the audit, and the answer says where it landed and its checked SHA-256.
func TestFileTransferSendsAndFetches(t *testing.T) {
	ft := newFileTransferTest(t)
	r := ft.fileTransfer("mac", "agent-1", `{"direction":"send","machine":"Box","path":"~/out/report.pdf","dest":"~/in/"}`, false)
	out := resultText(r)
	if r.IsError || !strings.Contains(out, "Copied report.pdf") || !strings.Contains(out, "Box:/home/me/Downloads/Persona/report.pdf") ||
		!strings.Contains(out, "SHA-256 abab") {
		t.Fatalf("send: %q", out)
	}
	r = ft.fileTransfer("mac", "conv-1", `{"direction":"fetch","machine":"box","path":"/data/set.csv","overwrite":true}`, true)
	if r.IsError {
		t.Fatalf("fetch: %q", resultText(r))
	}
	got := ft.transfersAsked()
	want := []devices.AgentTransfer{
		{From: "mac", To: "box", Path: "~/out/report.pdf", Dest: "~/in/", CallerMachine: "mac", CallerSession: "agent-1", Direction: "send"},
		{From: "box", To: "mac", Path: "/data/set.csv", Overwrite: true, CallerMachine: "mac", CallerSession: "conv-1", Assistant: true, Direction: "fetch"},
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("transfers %+v", got)
	}

	// A folder: its files, what was left out, the zip's checked hash.
	ft.d.transfer = func(t devices.AgentTransfer) (devices.AgentTransferResult, error) {
		return devices.AgentTransferResult{Kind: proto.FilePackDir, Name: "proj", Source: t.Path, ResultPath: "/home/u/proj", Files: 12,
			Bytes: 40 << 10, Size: 9 << 10, Skipped: 2, SkippedNames: []string{".env", "keys/server.pem"}, SHA256: "cd"}, nil
	}
	out = resultText(ft.fileTransfer("mac", "agent-1", `{"direction":"send","machine":"box","path":"~/proj"}`, false))
	for _, want := range []string{"the folder proj (12 files, 40.0 KB)", "Left out 2 entries", ".env, keys/server.pem", "9.0 KB zip with SHA-256 cd"} {
		if !strings.Contains(out, want) {
			t.Errorf("folder answer %q lacks %q", out, want)
		}
	}
}

// What the tool cannot do is refused before anything moves: a missing or relative path, this computer itself, an
// unknown computer (the answer lists the others), and an unconfirmed computer. The devices' refusal is passed on.
func TestFileTransferRefusals(t *testing.T) {
	ft := newFileTransferTest(t)
	ft.d.add("pend", "Pending")
	ft.f.devices = append(ft.f.devices, Device{ID: "pend", Name: "Pending", Online: true})
	ft.s.trustSrc = &trustStore{pending: []string{"pend"}}
	for _, c := range []struct{ args, says string }{
		{`{"direction":"copy","machine":"box","path":"~/a"}`, `direction must be "send", "fetch" or "list"`},
		{`{"direction":"send","path":"~/a"}`, "machine is required"},
		{`{"direction":"send","machine":"box"}`, "path is required"},
		{`{"direction":"send","machine":"box","path":"a.txt"}`, "must be absolute or start with ~/"},
		{`{"direction":"fetch","machine":"box","path":"~/a","dest":"in"}`, "dest \"in\" must be absolute"},
		{`{"direction":"send","machine":"mac","path":"~/a"}`, "that is the computer you run on"},
		{`{"direction":"send","machine":"nope","path":"~/a"}`, "there is no computer \"nope\" (computers: box (online), lab (online))"},
		{`{"direction":"fetch","machine":"pend","path":"~/a"}`, "Pending is not confirmed in Persona yet"},
	} {
		r := ft.fileTransfer("mac", "agent-1", c.args, false)
		if !r.IsError || !strings.Contains(resultText(r), c.says) || !strings.Contains(resultText(r), "nothing was copied") {
			t.Errorf("%s: %q, want %q", c.args, resultText(r), c.says)
		}
	}
	if got := ft.transfersAsked(); len(got) != 0 {
		t.Fatalf("refused calls moved files: %+v", got)
	}
	ft.d.transfer = func(devices.AgentTransfer) (devices.AgentTransferResult, error) {
		return devices.AgentTransferResult{}, &devices.AgentTransferError{Code: "offline", Message: "Box is offline (not connected to Persona now); nothing was sent"}
	}
	r := ft.fileTransfer("mac", "agent-1", `{"direction":"send","machine":"box","path":"~/a"}`, false)
	if !r.IsError || !strings.Contains(resultText(r), "Box is offline") {
		t.Fatalf("offline: %q", resultText(r))
	}
}

// Computers carrying legacy trust="work" can send and fetch files like any personal computer; Inbox-model turns are still refused.
func TestFileTransferAllowsLegacyWorkAndRefusesInboxTurns(t *testing.T) {
	ft := newFileTransferTest(t)
	r := ft.fileTransfer("lab", "agent-9", `{"direction":"send","machine":"box","path":"~/a"}`, false)
	if r.IsError {
		t.Fatalf("a legacy work computer's send: %q", resultText(r))
	}
	r = ft.fileTransfer("mac", "agent-1", `{"direction":"fetch","machine":"lab","path":"~/b"}`, false)
	if r.IsError {
		t.Fatalf("fetching from a legacy work computer: %q", resultText(r))
	}
	if got := ft.transfersAsked(); len(got) != 2 || got[0].From != "lab" || got[0].To != "box" || got[1].From != "lab" || got[1].To != "mac" {
		t.Fatalf("legacy work transfers: %+v", got)
	}
	r = ft.s.mcpCallWithOrigin(context.Background(), "mac", "inbox-1", fileTransferTool,
		json.RawMessage(`{"direction":"send","machine":"box","path":"~/a"}`), true, OriginInbox)
	if !r.IsError || !strings.Contains(resultText(r), "Inbox conversations cannot call file_transfer") {
		t.Fatalf("an Inbox turn: %q", resultText(r))
	}
	if got := ft.transfersAsked(); len(got) != 2 {
		t.Fatalf("inbox turn moved files: %+v", got)
	}
}

// list names the other confirmed computers that can take part, with their state and home: including legacy work computers, excluding this one and unconfirmed ones.
func TestFileTransferListsTheComputers(t *testing.T) {
	ft := newFileTransferTest(t)
	ft.d.add("old", "Old").away = true
	ft.d.add("pend", "Pending")
	ft.s.trustSrc = &trustStore{pending: []string{"pend"}}
	out := resultText(ft.fileTransfer("mac", "agent-1", `{"direction":"list"}`, false))
	for _, want := range []string{"You are on Mac.", "- box, Box, online, /home/u", "- lab, Lab, online, /home/u", "- old, Old, offline, /home/u"} {
		if !strings.Contains(out, want) {
			t.Errorf("list %q lacks %q", out, want)
		}
	}
	if strings.Contains(out, "pend") || strings.Contains(out, "- mac") {
		t.Errorf("list names this or an unconfirmed computer: %q", out)
	}
}

type logicalFileTransferStore struct {
	*fleetMem
	convs []db.LogicalConversation
}

func (m *logicalFileTransferStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	for i := range m.convs {
		c := m.convs[i]
		if c.MachineID == machine && c.SessionID == session {
			return &c, nil
		}
		for _, seg := range c.Segments {
			if seg.MachineID == machine && seg.SessionID == session {
				return &c, nil
			}
		}
	}
	return nil, nil
}

func (m *logicalFileTransferStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	out := make([]db.LogicalConversation, len(m.convs))
	copy(out, m.convs)
	return out, nil
}

func (m *logicalFileTransferStore) CheckConversationEpoch(_ context.Context, machine, session string, epoch int64) (*db.LogicalConversation, error) {
	c, err := m.LogicalConversation(context.Background(), machine, session)
	if err != nil || c == nil {
		return nil, db.ErrConversationEpoch
	}
	if c.Epoch != epoch {
		return nil, db.ErrConversationEpoch
	}
	return c, nil
}

func (m *logicalFileTransferStore) AdoptConversationAliases(context.Context, string, string, string, string, string, []string) error {
	return nil
}
func (m *logicalFileTransferStore) AcquireConversationLease(context.Context, db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	return nil, nil, nil
}
func (m *logicalFileTransferStore) RenewConversationLease(context.Context, *db.ConversationLease, time.Duration) (time.Time, error) {
	return time.Time{}, nil
}
func (m *logicalFileTransferStore) ReleaseConversationLease(context.Context, *db.ConversationLease) error {
	return nil
}
func (m *logicalFileTransferStore) BeginConversationSwitch(context.Context, string, string, db.ConversationSwitch) error {
	return nil
}
func (m *logicalFileTransferStore) PrepareConversationSegment(context.Context, string, string, string, conversationlog.Segment, db.SegmentRoute, int) error {
	return nil
}
func (m *logicalFileTransferStore) ActivateConversationSegment(context.Context, string, string, string, int64) error {
	return nil
}
func (m *logicalFileTransferStore) ConversationSwitch(context.Context, string, string, string) (*db.ConversationSwitch, error) {
	return nil, nil
}
func (m *logicalFileTransferStore) ObserveConversationSource(context.Context, string, string, string) error {
	return nil
}
func (m *logicalFileTransferStore) ObserveConversationRevision(context.Context, string, string, int64) error {
	return nil
}
func (m *logicalFileTransferStore) ConversationSegmentClosed(context.Context, string) error {
	return nil
}
func (m *logicalFileTransferStore) EnqueueConversationInput(context.Context, string, string, string, int64, json.RawMessage) error {
	return nil
}
func (m *logicalFileTransferStore) ConversationInputReceipt(context.Context, string, string, string, json.RawMessage) (string, error) {
	return "", nil
}
func (m *logicalFileTransferStore) ClaimConversationInput(context.Context, string, string, int64) (*db.ConversationInput, error) {
	return nil, nil
}
func (m *logicalFileTransferStore) ResolveConversationInput(context.Context, string, string, string, string) error {
	return nil
}

var _ logicalConversationStore = (*logicalFileTransferStore)(nil)

func fileTransferNodeCall(t *testing.T, s *Service, machine, session, args string, assistant bool) proto.ToolResult {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"session_id": session,
		"name":       fileTransferTool,
		"assistant":  assistant,
		"args":       json.RawMessage(args),
	})
	if err != nil {
		t.Fatal(err)
	}
	out, handled, err := s.NodeRequest(t.Context(), machine, "mcp.call", raw)
	if err != nil || !handled {
		t.Fatalf("NodeRequest mcp.call: handled=%v err=%v", handled, err)
	}
	res, ok := out.(proto.ToolResult)
	if !ok {
		t.Fatalf("NodeRequest mcp.call: unexpected %T", out)
	}
	return res
}

// A logical conversation whose root machine was retired/removed and whose active segment runs on a new physical
// computer uses the physical computer for send, fetch, list, and self-checks, ignores projected virtual roots even
// when they share a display name, and falls back to the active segment when logicalAuthenticated is absent or expired.
func TestFileTransferUsesPhysicalCallerAndDevicesForLogicalConversation(t *testing.T) {
	f := newFakeHub()
	f.hello.Assistant.MachineID = "target-box"
	// Virtual root removed-source precedes physical target-box and shares its display name, as logicalProjectStates produces.
	f.devices = []Device{
		{ID: "removed-source", Name: "Target Box", Online: true},
		{ID: "target-box", Name: "Target Box", Online: true},
		{ID: "peer-box", Name: "Peer Box", Online: true},
	}
	phys := newFleetDevs()
	phys.add("target-box", "Target Box")
	phys.add("peer-box", "Peer Box")
	st := &logicalFileTransferStore{
		fleetMem: newFleetMem(),
		convs: []db.LogicalConversation{{
			MachineID: "removed-source",
			SessionID: "conv-1",
			Epoch:     2,
			Segments: []conversationlog.Segment{
				{ID: "seg-1", Ordinal: 1, MachineID: "removed-source", SessionID: "conv-1", State: "retired"},
				{ID: "seg-2", Ordinal: 2, MachineID: "target-box", SessionID: "conv-1-target", State: "active"},
			},
		}},
	}
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t), Devices: phys})
	s.originSet(t.Context(), "removed-source", "conv-1", OriginUser, "", "")
	s.logicalChanged()

	// End-to-end via NodeRequest from physical node target-box: logicalNodeRequest rewrites the call to (removed-source, conv-1)
	// and attaches a live logicalAuthenticated carrying PhysicalMachine="target-box".
	res := fileTransferNodeCall(t, s, "target-box", "conv-1-target", `{"direction":"send","machine":"peer-box","path":"~/out/report.pdf"}`, true)
	if res.IsError || !strings.Contains(resultText(res), "from Target Box:") || !strings.Contains(resultText(res), "to Peer Box:") {
		t.Fatalf("logical send: %q", resultText(res))
	}
	res = fileTransferNodeCall(t, s, "target-box", "conv-1-target", `{"direction":"fetch","machine":"Peer Box","path":"~/in/data.csv"}`, true)
	if res.IsError || !strings.Contains(resultText(res), "from Peer Box:") || !strings.Contains(resultText(res), "to Target Box:") {
		t.Fatalf("logical fetch: %q", resultText(res))
	}
	listOut := resultText(fileTransferNodeCall(t, s, "target-box", "conv-1-target", `{"direction":"list"}`, true))
	for _, want := range []string{"You are on Target Box.", "- peer-box, Peer Box, online, /home/u"} {
		if !strings.Contains(listOut, want) {
			t.Errorf("logical list %q lacks %q", listOut, want)
		}
	}
	if strings.Contains(listOut, "target-box") || strings.Contains(listOut, "removed-source") {
		t.Errorf("logical list leaked caller or virtual root: %q", listOut)
	}

	// Self-transfer by physical id or shared display name is refused; targeting the removed virtual root is refused
	// before AgentTransfer is called.
	for _, c := range []struct{ args, says string }{
		{`{"direction":"send","machine":"target-box","path":"~/a"}`, "that is the computer you run on"},
		{`{"direction":"send","machine":"Target Box","path":"~/a"}`, "that is the computer you run on"},
		{`{"direction":"send","machine":"removed-source","path":"~/a"}`, `there is no computer "removed-source" (computers: peer-box (online))`},
	} {
		r := fileTransferNodeCall(t, s, "target-box", "conv-1-target", c.args, true)
		if !r.IsError || !strings.Contains(resultText(r), c.says) || !strings.Contains(resultText(r), "nothing was copied") {
			t.Errorf("logical refusal %s: %q, want %q", c.args, resultText(r), c.says)
		}
	}

	// Another computer naming "Target Box" resolves to physical target-box, not the virtual root removed-source listed ahead of it.
	res = s.mcpCall(t.Context(), "peer-box", "agent-7", fileTransferTool, json.RawMessage(`{"direction":"send","machine":"Target Box","path":"~/note.txt"}`), false)
	if res.IsError {
		t.Fatalf("send by shared display name: %q", resultText(res))
	}

	// Without logicalAuthenticated on ctx, assistant calls still resolve the active execution machine from the store.
	res = s.mcpCall(t.Context(), "removed-source", "conv-1", fileTransferTool, json.RawMessage(`{"direction":"send","machine":"peer-box","path":"~/fallback.txt"}`), true)
	if res.IsError {
		t.Fatalf("store fallback send: %q", resultText(res))
	}
	fallbackList := resultText(s.mcpCall(t.Context(), "removed-source", "conv-1", fileTransferTool, json.RawMessage(`{"direction":"list"}`), true))
	if !strings.Contains(fallbackList, "You are on Target Box.") || strings.Contains(fallbackList, "removed-source") {
		t.Fatalf("store fallback list: %q", fallbackList)
	}

	// An expired logicalAuthenticated proof (closed Live channel) is ignored in favor of the store's active segment.
	expired := make(chan struct{})
	close(expired)
	staleCtx := context.WithValue(t.Context(), logicalAuthenticatedKey{}, logicalAuthenticated{
		Machine: "removed-source", Session: "conv-1", PhysicalMachine: "stale-box", PhysicalSession: "old-phys", Epoch: 1, Live: expired,
	})
	res = s.mcpCall(staleCtx, "removed-source", "conv-1", fileTransferTool, json.RawMessage(`{"direction":"fetch","machine":"peer-box","path":"~/fresh.txt"}`), true)
	if res.IsError {
		t.Fatalf("expired proof fallback fetch: %q", resultText(res))
	}

	phys.mu.Lock()
	got := append([]devices.AgentTransfer(nil), phys.transfers...)
	phys.mu.Unlock()
	want := []devices.AgentTransfer{
		{From: "target-box", To: "peer-box", Path: "~/out/report.pdf", CallerMachine: "target-box", CallerSession: "conv-1", Assistant: true, Direction: "send"},
		{From: "peer-box", To: "target-box", Path: "~/in/data.csv", CallerMachine: "target-box", CallerSession: "conv-1", Assistant: true, Direction: "fetch"},
		{From: "peer-box", To: "target-box", Path: "~/note.txt", CallerMachine: "peer-box", CallerSession: "agent-7", Direction: "send"},
		{From: "target-box", To: "peer-box", Path: "~/fallback.txt", CallerMachine: "target-box", CallerSession: "conv-1", Assistant: true, Direction: "send"},
		{From: "peer-box", To: "target-box", Path: "~/fresh.txt", CallerMachine: "target-box", CallerSession: "conv-1", Assistant: true, Direction: "fetch"},
	}
	if len(got) != len(want) {
		t.Fatalf("transfers count = %d, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("transfer[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// A conversation switched onto a second live computer can transfer files to and from its still-online logical root
// computer, while treating the computer it now runs on as local.
func TestFileTransferAllowsTransferToLiveLogicalRootComputer(t *testing.T) {
	f := newFakeHub()
	f.hello.Assistant.MachineID = "target-box"
	f.devices = []Device{
		{ID: "origin-mac", Name: "Origin Mac", Online: true},
		{ID: "target-box", Name: "Target Box", Online: true},
	}
	phys := newFleetDevs()
	phys.add("origin-mac", "Origin Mac")
	phys.add("target-box", "Target Box")
	st := &logicalFileTransferStore{
		fleetMem: newFleetMem(),
		convs: []db.LogicalConversation{{
			MachineID: "origin-mac",
			SessionID: "conv-2",
			Epoch:     2,
			Segments: []conversationlog.Segment{
				{ID: "seg-1", Ordinal: 1, MachineID: "origin-mac", SessionID: "conv-2", State: "retired"},
				{ID: "seg-2", Ordinal: 2, MachineID: "target-box", SessionID: "conv-2-target", State: "active"},
			},
		}},
	}
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t), Devices: phys})
	s.originSet(t.Context(), "origin-mac", "conv-2", OriginUser, "", "")
	s.logicalChanged()

	listOut := resultText(fileTransferNodeCall(t, s, "target-box", "conv-2-target", `{"direction":"list"}`, true))
	if !strings.Contains(listOut, "You are on Target Box.") || !strings.Contains(listOut, "- origin-mac, Origin Mac, online, /home/u") || strings.Contains(listOut, "- target-box") {
		t.Fatalf("switched list: %q", listOut)
	}
	res := fileTransferNodeCall(t, s, "target-box", "conv-2-target", `{"direction":"send","machine":"origin-mac","path":"~/build.tar.gz"}`, true)
	if res.IsError {
		t.Fatalf("send to live logical root: %q", resultText(res))
	}
	refused := fileTransferNodeCall(t, s, "target-box", "conv-2-target", `{"direction":"send","machine":"target-box","path":"~/build.tar.gz"}`, true)
	if !refused.IsError || !strings.Contains(resultText(refused), "that is the computer you run on") {
		t.Fatalf("self refusal on running machine: %q", resultText(refused))
	}
	phys.mu.Lock()
	got := append([]devices.AgentTransfer(nil), phys.transfers...)
	phys.mu.Unlock()
	want := devices.AgentTransfer{
		From: "target-box", To: "origin-mac", Path: "~/build.tar.gz", CallerMachine: "target-box", CallerSession: "conv-2", Assistant: true, Direction: "send",
	}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("transfers = %+v, want [%+v]", got, want)
	}
}
