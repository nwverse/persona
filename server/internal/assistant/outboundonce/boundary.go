package outboundonce

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/proto"
)

// ActionClass categorizes an outbound-confirmation entry point by whether it writes the owner's own
// internal task/to-do state, hands off to a same-owner agent process, or crosses an external boundary.
type ActionClass struct{ kind uint8 }

func ClassCrossBoundary() ActionClass      { return ActionClass{kind: 0} }
func ClassInternalTaskCreate() ActionClass { return ActionClass{kind: 1} }
func ClassInternalTaskWrite() ActionClass  { return ActionClass{kind: 2} }
func ClassSameOwnerAgent() ActionClass     { return ActionClass{kind: 3} }

// ClassifyTool maps every confirmOutbound tool name into its unified boundary class.
func ClassifyTool(tool string) ActionClass {
	switch tool {
	case "task_create", "todo_create":
		return ClassInternalTaskCreate()
	case "task_update", "task_gates", "task_links", "task_decisions", "task_external_run",
		"todo_update", "todo_complete", "todo_reopen", "task_complete", "task_reopen",
		"todo_workspace", "todo_repositories_set", "todo_repository_links_set", "todo_repository_links_add":
		return ClassInternalTaskWrite()
	case "agent_start", "a2a_send":
		return ClassSameOwnerAgent()
	default:
		return ClassCrossBoundary()
	}
}

// TaskIDFromArgs extracts the target task/to-do identifier ("id" or "todo_id") from tool arguments.
func TaskIDFromArgs(input json.RawMessage) string {
	if len(bytes.TrimSpace(input)) == 0 {
		return ""
	}
	var raw struct {
		ID     string `json:"id"`
		TodoID string `json:"todo_id"`
	}
	if err := json.Unmarshal(input, &raw); err != nil {
		return ""
	}
	return strings.TrimSpace(cmp.Or(raw.ID, raw.TodoID))
}

// TaskOwnedBy reports whether a task/to-do belongs to conversation self's creation or supervision scope.
// Once an explicit supervisor is assigned, only that supervisor owns the task.
func TaskOwnedBy(self, origin, supervisor, directionID, conversationID string, governsSpace bool) bool {
	if self == "" {
		return false
	}
	if supervisor != "" {
		return supervisor == self
	}
	return origin == self ||
		origin == "" && directionID == self ||
		origin == "" && directionID == "" && conversationID == self ||
		governsSpace
}

// TaskWriteStaysInternal reports whether a task/to-do create or update payload stays within self's own
// supervision scope instead of binding an external topic or transferring/assigning to another conversation.
func TaskWriteStaysInternal(tool string, input json.RawMessage, self string) bool {
	if len(bytes.TrimSpace(input)) == 0 {
		return true
	}
	switch tool {
	case "todo_create":
		var in struct {
			TopicMessageID string `json:"topic_message_id"`
			DirectionID    string `json:"direction_id"`
			ConversationID string `json:"conversation_id"`
		}
		if err := json.Unmarshal(input, &in); err != nil {
			return false
		}
		if strings.TrimSpace(in.TopicMessageID) != "" {
			return false
		}
		if dir := strings.TrimSpace(in.DirectionID); dir != "" && dir != self {
			return false
		}
		if conv := strings.TrimSpace(in.ConversationID); conv != "" && conv != self {
			return false
		}
	case "todo_update":
		var in struct {
			TransferSupervision bool            `json:"transfer_supervision"`
			DirectionID         json.RawMessage `json:"direction_id"`
			ConversationID      json.RawMessage `json:"conversation_id"`
		}
		if err := json.Unmarshal(input, &in); err != nil {
			return false
		}
		if in.TransferSupervision {
			return false
		}
		if assignedToOther(in.DirectionID, self) || assignedToOther(in.ConversationID, self) {
			return false
		}
	}
	return true
}

func assignedToOther(raw json.RawMessage, self string) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var target string
	if err := json.Unmarshal(trimmed, &target); err != nil {
		return true // fail closed on non-string assignment field
	}
	target = strings.TrimSpace(target)
	return target != "" && target != self
}

var taskTextOrderedFields = []string{
	"title", "notes", "waiting_on", "question", "choice", "reason",
	"target", "condition", "url", "project", "priority", "direction_id", "conversation_id",
}

var taskTextMetadataFields = map[string]bool{
	"id": true, "todo_id": true, "action": true, "expected_revision": true,
	"expected_catalog_revision": true, "expected_updated_at": true, "gate_id": true,
	"operation_id": true, "kind": true, "waiting_kind": true, "item_type": true,
	"audience": true, "transfer_supervision": true, "all": true, "force": true,
	"delete_branch": true, "repo_id": true, "machine_id": true, "layout": true,
	"role": true,
}

// TaskWriteText extracts human-readable user-authored content fields from task/to-do tool JSON
// arguments so privacy screening and confirmation cards inspect readable changes instead of raw JSON.
func TaskWriteText(input json.RawMessage) string {
	trimmed := bytes.TrimSpace(input)
	if len(trimmed) == 0 {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return string(trimmed)
	}
	var lines []string
	seen := map[string]bool{}
	appendField := func(k string, v any) {
		seen[k] = true
		if s := extractReadableValue(v); s != "" {
			lines = append(lines, k+": "+s)
		}
	}
	for _, k := range taskTextOrderedFields {
		if v, ok := obj[k]; ok {
			appendField(k, v)
		}
	}
	for _, k := range []string{"link", "run", "links", "urls", "repositories"} {
		if v, ok := obj[k]; ok {
			appendField(k, v)
		}
	}
	var extra []string
	for k := range obj {
		if !seen[k] && !taskTextMetadataFields[k] {
			extra = append(extra, k)
		}
	}
	slices.Sort(extra)
	for _, k := range extra {
		appendField(k, obj[k])
	}
	return strings.Join(lines, "\n")
}

func extractReadableValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case []any:
		var parts []string
		for _, item := range x {
			if s := extractReadableValue(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "; ")
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			if !taskTextMetadataFields[k] {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		var parts []string
		for _, k := range keys {
			if s := extractReadableValue(x[k]); s != "" {
				parts = append(parts, k+"="+s)
			}
		}
		return strings.Join(parts, ", ")
	case bool:
		return ""
	default:
		return strings.TrimSpace(fmt.Sprint(x))
	}
}

// NormalizeOutboundText converts raw JSON task-write payloads (or empty todo_update text) into
// readable extracted field text while leaving non-task outbound text untouched.
func NormalizeOutboundText(tool, text string, input json.RawMessage) string {
	if ClassifyTool(tool) != ClassInternalTaskWrite() {
		return text
	}
	trimmedText := strings.TrimSpace(text)
	trimmedInput := strings.TrimSpace(string(input))
	if trimmedText == "" || trimmedText == trimmedInput {
		if extracted := TaskWriteText(input); extracted != "" {
			return extracted
		}
	}
	return text
}

// BoundaryInput carries the request metadata needed to classify whether an action stays inside
// the caller's privacy boundary.
type BoundaryInput struct {
	machine       string
	self          string
	targetMachine string
	targetSession string
	newDescendant bool
	tool          string
	space         string
	known         bool
	input         json.RawMessage
}

func NewBoundaryInput(machine, self, targetMachine, targetSession string, newDescendant bool, tool, space string, known bool, input json.RawMessage) BoundaryInput {
	return BoundaryInput{machine, self, targetMachine, targetSession, newDescendant, tool, space, known, input}
}

// BoundaryPorts supplies live session, ownership, and custody checks from the assistant Service.
type BoundaryPorts struct {
	internalCallerSafe     func() bool
	internalTodoOwned      func(taskID string) bool
	ownMachine             func(machineID string) bool
	sameOwnerInternalAgent func() bool
	custodyInsideTarget    func() bool
}

func NewBoundaryPorts(internalCallerSafe func() bool, internalTodoOwned, ownMachine func(string) bool, sameOwnerInternalAgent, custodyInsideTarget func() bool) BoundaryPorts {
	return BoundaryPorts{internalCallerSafe, internalTodoOwned, ownMachine, sameOwnerInternalAgent, custodyInsideTarget}
}

// BoundaryInside reports whether the action described by in stays strictly inside the caller's
// privacy boundary according to the unified action classification and live service ports.
// Accumulated conversation categories in non-isolated spaces never force confirmation for
// verified internal task writes or same-owner internal agent handoffs; isolated/confirm-gated
// spaces, unknown spaces, guests, outward readers, private turns, and cross-manager targets
// remain strictly gated.
func BoundaryInside(in BoundaryInput, ports BoundaryPorts) bool {
	switch ClassifyTool(in.tool) {
	case ClassInternalTaskCreate():
		if in.targetSession == "" && (in.targetMachine == "" || in.targetMachine == in.machine) &&
			TaskWriteStaysInternal(in.tool, in.input, in.self) && ports.internalCallerSafe() {
			return true
		}
	case ClassInternalTaskWrite():
		if in.targetSession == "" && (in.targetMachine == "" || in.targetMachine == in.machine) &&
			TaskWriteStaysInternal(in.tool, in.input, in.self) &&
			ports.internalCallerSafe() && ports.internalTodoOwned(TaskIDFromArgs(in.input)) {
			return true
		}
	case ClassSameOwnerAgent():
		if in.tool == "agent_start" && in.targetMachine != "" && in.targetSession == "" && in.known &&
			ports.internalCallerSafe() && ports.ownMachine != nil && ports.ownMachine(in.targetMachine) {
			return true
		}
		if in.tool == "a2a_send" && in.targetMachine != "" && in.targetSession != "" && !in.newDescendant && ports.sameOwnerInternalAgent() {
			return true
		}
	}
	return ports.custodyInsideTarget()
}

// LiveAssistant reports whether row is a live, visible assistant session belonging to manager.
func LiveAssistant(row proto.Session, manager string) bool {
	return row.Assistant && !row.IsDeleted() && !row.HiddenByDirectory() && (row.Manager == "" || row.Manager == manager)
}

// CallerPorts supplies live session/guest/outward checks for verifying an internal assistant caller.
type CallerPorts struct {
	manager       string
	home          string
	machine       string
	self          string
	outward       bool
	canonical     func(string) string
	outwardReader func(home, sid string) bool
	session       func(home, sid string) (proto.Session, bool)
	guestBlocked  func(home, sid string) bool
}

func NewCallerPorts(manager, home, machine, self string, outward bool, canonical func(string) string, outwardReader func(string, string) bool, session func(string, string) (proto.Session, bool), guestBlocked func(string, string) bool) CallerPorts {
	return CallerPorts{manager, home, machine, self, outward, canonical, outwardReader, session, guestBlocked}
}

// VerifyCaller validates that the caller is a live, non-guest, non-outward, non-private assistant
// session bound to its authoritative home machine under the same manager.
func VerifyCaller(p CallerPorts) (string, proto.Session, bool) {
	home := p.canonical(p.home)
	if p.self == "" || home == "" || p.machine != "" && p.canonical(p.machine) != home || p.outward || p.outwardReader(home, p.self) {
		return "", proto.Session{}, false
	}
	source, known := p.session(home, p.self)
	if !known || !LiveAssistant(source, p.manager) || p.guestBlocked(home, p.self) {
		return "", proto.Session{}, false
	}
	return home, source, true
}

// AgentSendPorts supplies live target and space-policy checks for internalAgentSendSafe.
type AgentSendPorts struct {
	caller         CallerPorts
	supervises     bool
	targetID       string
	agentSessionID string
	deviceKnown    func(string) bool
	policyBlocked  func(space string) bool
	selfBlocked    func() bool
	notedSpaces    func(ids []string) (map[string]string, error)
	todoBlocked    func(home, machine, sid string) bool
}

func NewAgentSendPorts(caller CallerPorts, supervises bool, targetID, agentSessionID string, deviceKnown, policyBlocked func(string) bool, selfBlocked func() bool, notedSpaces func([]string) (map[string]string, error), todoBlocked func(string, string, string) bool) AgentSendPorts {
	return AgentSendPorts{caller, supervises, targetID, agentSessionID, deviceKnown, policyBlocked, selfBlocked, notedSpaces, todoBlocked}
}

// CheckInternalAgentSend enforces all safety preconditions for same-owner internal agent sends/follow-ups.
func CheckInternalAgentSend(p AgentSendPorts) (proto.Session, bool) {
	if !p.supervises || p.targetID == "" || p.agentSessionID == "" {
		return proto.Session{}, false
	}
	home, source, ok := VerifyCaller(p.caller)
	if !ok {
		return proto.Session{}, false
	}
	targetID := p.caller.canonical(p.targetID)
	if targetID == "" || !p.deviceKnown(targetID) {
		return proto.Session{}, false
	}
	liveTarget, targetKnown := p.caller.session(targetID, p.agentSessionID)
	if !targetKnown || liveTarget.Assistant || liveTarget.IsDeleted() || liveTarget.HiddenByDirectory() {
		return proto.Session{}, false
	}
	if liveTarget.Manager != "" && liveTarget.Manager != p.caller.manager {
		return proto.Session{}, false
	}
	if liveTarget.SourceKind == proto.SourceRuntime && !liveTarget.StartedByPersona {
		return proto.Session{}, false
	}
	if p.caller.guestBlocked(targetID, liveTarget.SessionID) {
		return proto.Session{}, false
	}
	sourceSpace, targetSpace := spacework.RunSpace(source), spacework.RunSpace(liveTarget)
	if sourceSpace != targetSpace || spacework.SpaceOf(source) != spacework.SpaceOf(liveTarget) {
		return proto.Session{}, false
	}
	if p.policyBlocked(sourceSpace) || p.selfBlocked() {
		return proto.Session{}, false
	}
	noted, err := p.notedSpaces([]string{p.caller.self, liveTarget.SessionID})
	if err != nil {
		return proto.Session{}, false
	}
	for _, sid := range []string{p.caller.self, liveTarget.SessionID} {
		if p.policyBlocked(noted[sid]) {
			return proto.Session{}, false
		}
	}
	if p.todoBlocked(home, targetID, liveTarget.SessionID) || p.targetID != targetID && p.todoBlocked(home, p.targetID, liveTarget.SessionID) {
		return proto.Session{}, false
	}
	return liveTarget, true
}

// TodoCallerPorts supplies space and noted-space checks for VerifyTodoCaller.
type TodoCallerPorts struct {
	caller            CallerPorts
	space             string
	known             bool
	spaceBlocked      func(home string) bool
	trackBlocked      func(space string) bool
	notedSpaces       func(ids []string) (map[string]string, error)
	notedSpaceBlocked func(space string) bool
}

func NewTodoCallerPorts(caller CallerPorts, space string, known bool, spaceBlocked, trackBlocked func(string) bool, notedSpaces func([]string) (map[string]string, error), notedSpaceBlocked func(string) bool) TodoCallerPorts {
	return TodoCallerPorts{caller, space, known, spaceBlocked, trackBlocked, notedSpaces, notedSpaceBlocked}
}

// VerifyTodoCaller validates that the caller is a live, same-manager, non-guest, non-outward,
// non-private assistant session in a registered non-isolated space.
func VerifyTodoCaller(p TodoCallerPorts) (string, bool) {
	home, source, ok := VerifyCaller(p.caller)
	if !p.known || !ok || spacework.RunSpace(source) != p.space || spacework.SpaceOf(source) != p.space || p.spaceBlocked(home) || p.trackBlocked(p.space) {
		return "", false
	}
	noted, err := p.notedSpaces([]string{p.caller.self})
	if err != nil || noted[p.caller.self] != "" && noted[p.caller.self] != p.space || p.notedSpaceBlocked(noted[p.caller.self]) {
		return "", false
	}
	return home, true
}

// TodoTargetSnapshot captures the authoritative ownership and linked-session metadata of a Todo.
type TodoTargetSnapshot struct {
	found          bool
	policyBlocked  bool
	origin         string
	supervisor     string
	directionID    string
	conversationID string
	governsSpace   bool
	agents         [][2]string
}

func NewTodoTargetSnapshot(found, policyBlocked bool, origin, supervisor, directionID, conversationID string, governsSpace bool, agents [][2]string) TodoTargetSnapshot {
	return TodoTargetSnapshot{found, policyBlocked, origin, supervisor, directionID, conversationID, governsSpace, agents}
}

// TodoOwnedPorts supplies live linked-session and manager checks for VerifyTodoOwned.
type TodoOwnedPorts struct {
	manager        string
	home           string
	self           string
	toMain         bool
	snap           TodoTargetSnapshot
	canonical      func(string) string
	session        func(machine, sid string) (proto.Session, bool)
	sessionBlocked func(home, sid string, toMain bool) bool
	notedSpaces    func(ids []string) (map[string]string, error)
	trackBlocked   func(space string, toMain bool) bool
}

func NewTodoOwnedPorts(manager, home, self string, toMain bool, snap TodoTargetSnapshot, canonical func(string) string, session func(string, string) (proto.Session, bool), sessionBlocked func(string, string, bool) bool, notedSpaces func([]string) (map[string]string, error), trackBlocked func(string, bool) bool) TodoOwnedPorts {
	return TodoOwnedPorts{manager, home, self, toMain, snap, canonical, session, sessionBlocked, notedSpaces, trackBlocked}
}

// VerifyTodoOwned checks that an existing to-do is non-isolated, under the same manager, and
// created or supervised by self.
func VerifyTodoOwned(p TodoOwnedPorts) bool {
	t := p.snap
	if !t.found || t.policyBlocked {
		return false
	}
	extra := slices.DeleteFunc([]string{t.directionID, t.conversationID}, func(id string) bool { return id == "" || id == p.self })
	for _, id := range extra {
		if p.sessionBlocked(p.home, id, p.toMain) {
			return false
		}
	}
	if len(extra) > 0 {
		noted, err := p.notedSpaces(extra)
		if err != nil || slices.ContainsFunc(extra, func(id string) bool { return p.trackBlocked(noted[id], p.toMain) }) {
			return false
		}
	}
	if t.origin != "" && t.origin != p.self {
		if row, ok := p.session(p.home, t.origin); ok && !LiveAssistant(row, p.manager) {
			return false
		}
	}
	for _, ag := range t.agents {
		if row, ok := p.session(cmp.Or(p.canonical(ag[0]), ag[0]), ag[1]); ok &&
			(row.Manager != "" && row.Manager != p.manager || p.trackBlocked(spacework.RunSpace(row), p.toMain)) {
			return false
		}
	}
	return TaskOwnedBy(p.self, t.origin, t.supervisor, t.directionID, t.conversationID, t.governsSpace)
}

// ResolveTargetLabel resolves a human-readable destination label from live session and device lookups.
func ResolveTargetLabel(targetMachine, targetSession string, canonical func(string) string, session func(string, string) (proto.Session, bool), deviceName func(string) string) string {
	var title, mName string
	mid := cmp.Or(canonical(targetMachine), targetMachine)
	if mid != "" && targetSession != "" {
		if c, ok := session(mid, targetSession); ok {
			title = c.Title
		}
	}
	if mid != "" {
		mName = deviceName(mid)
	}
	return FormatTargetLabel(title, targetSession, mName, targetMachine)
}
