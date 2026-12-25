package outboundonce

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestClassifyTool(t *testing.T) {
	cases := map[string]ActionClass{
		"task_create":               ClassInternalTaskCreate(),
		"todo_create":               ClassInternalTaskCreate(),
		"task_update":               ClassInternalTaskWrite(),
		"task_gates":                ClassInternalTaskWrite(),
		"task_links":                ClassInternalTaskWrite(),
		"task_decisions":            ClassInternalTaskWrite(),
		"task_external_run":         ClassInternalTaskWrite(),
		"todo_update":               ClassInternalTaskWrite(),
		"todo_complete":             ClassInternalTaskWrite(),
		"todo_reopen":               ClassInternalTaskWrite(),
		"task_complete":             ClassInternalTaskWrite(),
		"task_reopen":               ClassInternalTaskWrite(),
		"todo_workspace":            ClassInternalTaskWrite(),
		"todo_repositories_set":     ClassInternalTaskWrite(),
		"todo_repository_links_set": ClassInternalTaskWrite(),
		"todo_repository_links_add": ClassInternalTaskWrite(),
		"agent_start":               ClassSameOwnerAgent(),
		"a2a_send":                  ClassSameOwnerAgent(),
		"agent_send":                ClassCrossBoundary(),
		"agent_interrupt":           ClassCrossBoundary(),
		"agent_modes":               ClassCrossBoundary(),
		"agent_switch":              ClassCrossBoundary(),
		"agents_switch":             ClassCrossBoundary(),
		"conversation_send":         ClassCrossBoundary(),
		"conversation_rename":       ClassCrossBoundary(),
		"conversation_archive":      ClassCrossBoundary(),
		"conversation_unarchive":    ClassCrossBoundary(),
		"conversation_tags_set":     ClassCrossBoundary(),
		"conversations_switch":      ClassCrossBoundary(),
		"schedule_routine":          ClassCrossBoundary(),
		"cancel_followup":           ClassCrossBoundary(),
		"page":                      ClassCrossBoundary(),
		"web_publish":               ClassCrossBoundary(),
		"message_send":              ClassCrossBoundary(),
	}
	for tool, want := range cases {
		if got := ClassifyTool(tool); got != want {
			t.Errorf("ClassifyTool(%q) = %v, want %v", tool, got, want)
		}
	}
}

func TestTaskIDAndOwnershipHelpers(t *testing.T) {
	if got := TaskIDFromArgs(json.RawMessage(`{"id":" todo_1 "}`)); got != "todo_1" {
		t.Fatalf("TaskIDFromArgs(id) = %q", got)
	}
	if got := TaskIDFromArgs(json.RawMessage(`{"todo_id":"todo_2"}`)); got != "todo_2" {
		t.Fatalf("TaskIDFromArgs(todo_id) = %q", got)
	}
	if got := TaskIDFromArgs(json.RawMessage(`not-json`)); got != "" {
		t.Fatalf("TaskIDFromArgs(bad) = %q", got)
	}

	if !TaskOwnedBy("conv-a", "conv-a", "", "", "", false) {
		t.Fatal("origin should own task without supervisor")
	}
	if TaskOwnedBy("conv-a", "conv-a", "conv-b", "", "", false) {
		t.Fatal("origin must not own task after supervision moved to conv-b")
	}
	if !TaskOwnedBy("conv-b", "conv-a", "conv-b", "", "", false) {
		t.Fatal("assigned supervisor should own task")
	}
	if !TaskOwnedBy("lead-1", "", "", "lead-1", "", false) {
		t.Fatal("direction should own task with no origin/supervisor")
	}
	if TaskOwnedBy("lead-1", "other", "", "lead-1", "", false) {
		t.Fatal("direction alone must not override another origin")
	}
	if !TaskOwnedBy("conv-1", "", "", "", "conv-1", false) {
		t.Fatal("linked conversation should own unowned task")
	}
	if !TaskOwnedBy("space-lead", "member-1", "", "", "", true) {
		t.Fatal("space governor should own task in its space")
	}
	if TaskOwnedBy("conv-a", "", "", "", "", false) || TaskOwnedBy("", "conv-a", "", "", "", false) {
		t.Fatal("unowned task or empty caller must not pass")
	}
}

func TestTaskWriteStaysInternal(t *testing.T) {
	if !TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Check logs"}`), "conv-1") {
		t.Fatal("plain todo_create should stay internal")
	}
	if !TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Own dir","direction_id":"conv-1","conversation_id":"conv-1"}`), "conv-1") {
		t.Fatal("self-scoped todo_create should stay internal")
	}
	if TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Topic","topic_message_id":"om_123"}`), "conv-1") {
		t.Fatal("Lark topic todo_create must not stay internal")
	}
	if TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Other dir","direction_id":"lead-2"}`), "conv-1") {
		t.Fatal("cross-direction todo_create must not stay internal")
	}
	if TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Other conv","conversation_id":"conv-2"}`), "conv-1") {
		t.Fatal("cross-conversation todo_create must not stay internal")
	}
	if TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Auto","audience":"autonomous"}`), "conv-1") {
		t.Fatal("todo_create with explicit audience must not stay internal")
	}
	if TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Piece","part_of":"todo_parent"}`), "conv-1") {
		t.Fatal("todo_create with non-empty part_of must not stay internal")
	}
	if !TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Clear","part_of":null,"audience":""}`), "conv-1") {
		t.Fatal("todo_create with null part_of and empty audience should stay internal")
	}
	if TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Bad","part_of":123}`), "conv-1") {
		t.Fatal("non-string part_of must fail closed")
	}
	if !TaskWriteStaysInternal("todo_update", json.RawMessage(`{"id":"todo_1","notes":"updated","direction_id":null,"part_of":""}`), "conv-1") {
		t.Fatal("normal todo_update with null direction_id and empty part_of should stay internal")
	}
	if TaskWriteStaysInternal("todo_update", json.RawMessage(`{"id":"todo_1","transfer_supervision":true}`), "conv-1") {
		t.Fatal("transfer_supervision must not stay internal")
	}
	if TaskWriteStaysInternal("todo_update", json.RawMessage(`{"id":"todo_1","direction_id":"lead-2"}`), "conv-1") {
		t.Fatal("reassigning direction_id to another supervisor must not stay internal")
	}
	if TaskWriteStaysInternal("todo_update", json.RawMessage(`{"id":"todo_1","audience":"autonomous"}`), "conv-1") {
		t.Fatal("todo_update with explicit audience must not stay internal")
	}
	if TaskWriteStaysInternal("todo_update", json.RawMessage(`{"id":"todo_1","part_of":"todo_parent"}`), "conv-1") {
		t.Fatal("todo_update attaching part_of must not stay internal")
	}
	if TaskWriteStaysInternal("todo_update", json.RawMessage(`{bad`), "conv-1") {
		t.Fatal("malformed todo_update JSON must fail closed")
	}
}

func TestTaskWriteTextAndNormalize(t *testing.T) {
	raw := json.RawMessage(`{"id":"todo_1","title":"Review release","notes":"Check budget limit","waiting_on":"CI","action":"update","link":{"url":"https://example.com/pr/1","title":"PR 1"}}`)
	got := TaskWriteText(raw)
	for _, want := range []string{"title: Review release", "notes: Check budget limit", "waiting_on: CI", "https://example.com/pr/1"} {
		if !strings.Contains(got, want) {
			t.Fatalf("TaskWriteText = %q, missing %q", got, want)
		}
	}
	if strings.Contains(got, "todo_1") || strings.Contains(got, "action:") {
		t.Fatalf("TaskWriteText should skip metadata fields: %q", got)
	}
	if norm := NormalizeOutboundText("task_update", string(raw), raw); norm != got {
		t.Fatalf("NormalizeOutboundText(task_update) = %q, want %q", norm, got)
	}
	if norm := NormalizeOutboundText("todo_update", "", raw); norm != got {
		t.Fatalf("NormalizeOutboundText(todo_update empty) = %q, want %q", norm, got)
	}
	createRaw := json.RawMessage(`{"title":"Topic item","notes":"Passport TEST-0001","topic_message_id":"om_1"}`)
	if norm := NormalizeOutboundText("todo_create", "", createRaw); !strings.Contains(norm, "title: Topic item") || !strings.Contains(norm, "notes: Passport TEST-0001") || strings.Contains(norm, "om_1") {
		t.Fatalf("NormalizeOutboundText(todo_create empty) = %q", norm)
	}
	if norm := NormalizeOutboundText("task_create", "", createRaw); !strings.Contains(norm, "notes: Passport TEST-0001") {
		t.Fatalf("NormalizeOutboundText(task_create empty) = %q", norm)
	}
	transferOnly := json.RawMessage(`{"id":"todo_1","transfer_supervision":true}`)
	if gotTransfer := TaskWriteText(transferOnly); gotTransfer != "transfer_supervision: true" {
		t.Fatalf("TaskWriteText(transfer_supervision only) = %q, want transfer_supervision: true", gotTransfer)
	}
	if norm := NormalizeOutboundText("agent_send", "raw agent text", raw); norm != "raw agent text" {
		t.Fatalf("NormalizeOutboundText(agent_send) mutated text: %q", norm)
	}
}

func TestBoundaryInsideUnifiedClasses(t *testing.T) {
	basePorts := func() BoundaryPorts {
		return NewBoundaryPorts(
			func() (string, bool) { return "m1", true },
			func(_, id string) bool { return id == "todo_owned" },
			func(m string) bool { return m == "m1" || m == "m2" },
			func() bool { return true },
			func() bool { return false },
		)
	}

	if !BoundaryInside(NewBoundaryInput("m1", "s1", "", "", false, "task_update", "", true, json.RawMessage(`{"id":"todo_owned","notes":"ok"}`)), basePorts()) {
		t.Fatal("owned task_update should be inside boundary")
	}
	if BoundaryInside(NewBoundaryInput("m1", "s1", "", "", false, "task_update", "", true, json.RawMessage(`{"id":"todo_other","notes":"ok"}`)), basePorts()) {
		t.Fatal("non-owned task_update must stay outside boundary")
	}
	if BoundaryInside(NewBoundaryInput("m1", "s1", "m2", "", false, "task_update", "", true, json.RawMessage(`{"id":"todo_owned"}`)), basePorts()) {
		t.Fatal("cross-machine task_update must stay outside boundary")
	}
	if BoundaryInside(NewBoundaryInput("m1", "s1", "", "", false, "web_publish", "", true, nil), basePorts()) {
		t.Fatal("web_publish must stay outside boundary")
	}
	if !BoundaryInside(NewBoundaryInput("m1", "s1", "m1", "", false, "agent_start", "", true, nil), basePorts()) {
		t.Fatal("same-machine agent_start from verified caller should be inside boundary")
	}
	if !BoundaryInside(NewBoundaryInput("m1", "s1", "m2", "", false, "agent_start", "", true, nil), basePorts()) {
		t.Fatal("cross-machine own-computer agent_start from verified caller should be inside boundary")
	}
	if !BoundaryInside(NewBoundaryInput("m1", "s1", "m2", "", false, "agent_start", "qa-plain", true, nil), basePorts()) {
		t.Fatal("non-isolated space agent_start to own computer should be inside boundary")
	}
	if BoundaryInside(NewBoundaryInput("m1", "s1", "member-hub", "", false, "agent_start", "", true, nil), basePorts()) {
		t.Fatal("agent_start to non-own or member-hub machine must stay outside boundary")
	}
	if BoundaryInside(NewBoundaryInput("m1", "s1", "", "", false, "agent_start", "", true, nil), basePorts()) {
		t.Fatal("agent_start without target machine must stay outside boundary")
	}
	unsafeCaller := NewBoundaryPorts(func() (string, bool) { return "", false }, func(string, string) bool { return true }, func(string) bool { return true }, func() bool { return true }, func() bool { return false })
	if BoundaryInside(NewBoundaryInput("m1", "s1", "m1", "", false, "agent_start", "", true, nil), unsafeCaller) {
		t.Fatal("agent_start from unsafe/isolated/guest caller must stay outside boundary")
	}
	if !BoundaryInside(NewBoundaryInput("m1", "s1", "m2", "w1", false, "a2a_send", "", true, nil), basePorts()) {
		t.Fatal("same-owner a2a_send should be inside boundary")
	}
	unverifiedAgent := NewBoundaryPorts(func() (string, bool) { return "m1", true }, func(string, string) bool { return true }, func(string) bool { return true }, func() bool { return false }, func() bool { return false })
	if BoundaryInside(NewBoundaryInput("m1", "s1", "m2", "w1", false, "a2a_send", "", true, nil), unverifiedAgent) {
		t.Fatal("unverified a2a_send must stay outside boundary")
	}
}

func TestTargetSpaceAndPlanTargetsAndNilPorts(t *testing.T) {
	if !TargetSpaceAllowed("", false, "", false, false, false) {
		t.Fatal("main to ordinary dir should be allowed")
	}
	if !TargetSpaceAllowed("qa-plain", false, "", false, false, false) {
		t.Fatal("plain space to ordinary dir should be allowed")
	}
	if !TargetSpaceAllowed("qa-plain", false, "qa-plain", false, false, false) {
		t.Fatal("plain space to own dir should be allowed")
	}
	if TargetSpaceAllowed("restricted", true, "", false, false, false) {
		t.Fatal("restricted (DenyMainRead) caller must not escape to ordinary dir")
	}
	if TargetSpaceAllowed("restricted", true, "restricted", false, false, true) {
		t.Fatal("DenyMainRead target space must remain gated")
	}
	if TargetSpaceAllowed("qa-plain", false, "other-plain", false, false, false) {
		t.Fatal("cross-space dispatch must remain gated")
	}
	if TargetSpaceAllowed("", false, "health", true, true, true) {
		t.Fatal("main to health space must remain gated")
	}

	okPorts := NewPlanTargetPorts(
		func(m string) bool { return m == "box" },
		func(sp string) bool { return sp == "" || sp == "qa-plain" },
		func(_, dir string) bool { return !strings.Contains(dir, "health") },
		func(id string) bool { return id == "todo-health" },
	)
	if !PlanTargetsInternal([]PlanTarget{NewPlanTarget("box", "", false, "/code/app", "", "")}, okPorts) {
		t.Fatal("valid plan target should pass")
	}
	if PlanTargetsInternal([]PlanTarget{NewPlanTarget("member-hub", "", false, "/code/app", "", "")}, okPorts) {
		t.Fatal("member-hub or unknown machine must fail closed")
	}
	if PlanTargetsInternal([]PlanTarget{NewPlanTarget("box", "", false, "/home/.persona/health/work", "", "")}, okPorts) {
		t.Fatal("protected target directory must fail closed")
	}
	if PlanTargetsInternal([]PlanTarget{NewPlanTarget("box", "", false, "/code/app", "", "todo-health")}, okPorts) {
		t.Fatal("isolated reused todo must fail closed")
	}

	// Zero-value ports must fail closed without panicking across all exported helpers.
	for _, tool := range []string{"task_create", "task_update", "agent_start", "a2a_send", "web_publish"} {
		if BoundaryInside(NewBoundaryInput("m1", "s1", "m1", "w1", false, tool, "", true, json.RawMessage(`{"id":"t1"}`)), BoundaryPorts{}) {
			t.Fatalf("BoundaryInside(%s) with zero ports must fail closed", tool)
		}
	}
	if _, _, ok := VerifyCaller(CallerPorts{}); ok {
		t.Fatal("VerifyCaller with zero ports must fail closed")
	}
	if _, ok := CheckInternalAgentSend(AgentSendPorts{supervises: true, targetID: "m1", agentSessionID: "a1"}); ok {
		t.Fatal("CheckInternalAgentSend with zero ports must fail closed")
	}
	if _, ok := VerifyTodoCaller(TodoCallerPorts{known: true}); ok {
		t.Fatal("VerifyTodoCaller with zero ports must fail closed")
	}
	if VerifyTodoOwned(TodoOwnedPorts{snap: NewTodoTargetSnapshot(true, false, "s1", "", "", "", false, nil)}) {
		t.Fatal("VerifyTodoOwned with zero ports must fail closed")
	}
	if CheckPlanTargets(1, nil, okPorts) || PlanTargetsInternal([]PlanTarget{NewPlanTarget("box", "", false, "/code/app", "", "")}, PlanTargetPorts{}) {
		t.Fatal("PlanTargetsInternal with nil callbacks must fail closed")
	}
	if got := ResolveTargetLabel("box", "s1", nil, nil, nil); got != "s1 · box" {
		t.Fatalf("ResolveTargetLabel with nil callbacks = %q", got)
	}
}

func TestVerifyCallerAndTodoOwnedBoundaries(t *testing.T) {
	sess := map[string]proto.Session{
		"m1/self":         {SessionID: "self", MachineID: "m1", Assistant: true, Status: proto.StatusIdle},
		"m1/foreign-orig": {SessionID: "foreign-orig", MachineID: "m1", Assistant: true, Manager: "other-mgr"},
		"m2/foreign-ag":   {SessionID: "foreign-ag", MachineID: "m2", Manager: "other-mgr"},
		"m2/noted-ag":     {SessionID: "noted-ag", MachineID: "m2", Status: proto.StatusIdle},
		"hub/hub-ag":      {SessionID: "hub-ag", MachineID: "hub", Status: proto.StatusIdle},
	}
	lookup := func(m, s string) (proto.Session, bool) { r, ok := sess[m+"/"+s]; return r, ok }
	idFn := func(s string) string { return s }
	ownMachine := func(m string) bool { return m == "m1" || m == "m2" }
	noOutward := func(string, string) bool { return false }
	noGuest := func(string, string) bool { return false }

	if _, _, ok := VerifyCaller(NewCallerPorts("mgr-1", "m1", "m1", "self", false, idFn, noOutward, lookup, noGuest)); !ok {
		t.Fatal("valid caller rejected")
	}
	if _, _, ok := VerifyCaller(NewCallerPorts("mgr-1", "m1", "rogue", "self", false, idFn, noOutward, lookup, noGuest)); ok {
		t.Fatal("spoofed machine must be rejected")
	}
	if _, _, ok := VerifyCaller(NewCallerPorts("mgr-1", "m1", "m1", "self", false, idFn, noOutward, lookup, func(string, string) bool { return true })); ok {
		t.Fatal("guest caller must be rejected")
	}

	noSessBlock := func(string, string, bool) bool { return false }
	notedFn := func([]string) (map[string]string, error) { return map[string]string{"noted-ag": "health"}, nil }
	trackBlock := func(sp string, _ bool) bool { return sp == "health" }

	if !VerifyTodoOwned(NewTodoOwnedPorts("mgr-1", "m1", "self", true, NewTodoTargetSnapshot(true, false, "self", "", "", "", false, nil), idFn, ownMachine, lookup, noSessBlock, notedFn, trackBlock)) {
		t.Fatal("owned todo should pass")
	}
	if VerifyTodoOwned(NewTodoOwnedPorts("mgr-1", "m1", "self", true, NewTodoTargetSnapshot(true, false, "self", "", "", "", false, [][2]string{{"m2", "foreign-ag"}}), idFn, ownMachine, lookup, noSessBlock, notedFn, trackBlock)) {
		t.Fatal("todo with foreign-manager agent must fail closed")
	}
	if VerifyTodoOwned(NewTodoOwnedPorts("mgr-1", "m1", "self", true, NewTodoTargetSnapshot(true, false, "self", "", "", "", false, [][2]string{{"m2", "noted-ag"}}), idFn, ownMachine, lookup, noSessBlock, notedFn, trackBlock)) {
		t.Fatal("todo with agent noted in isolated space must fail closed")
	}
	if VerifyTodoOwned(NewTodoOwnedPorts("mgr-1", "m1", "self", true, NewTodoTargetSnapshot(true, false, "self", "", "", "", false, [][2]string{{"hub", "hub-ag"}}), idFn, ownMachine, lookup, noSessBlock, notedFn, trackBlock)) {
		t.Fatal("todo with agent on member hub must fail closed")
	}
	if VerifyTodoOwned(NewTodoOwnedPorts("mgr-1", "m1", "self", true, NewTodoTargetSnapshot(true, false, "self", "", "", "", false, [][2]string{{"unknown-box", "ag-1"}}), idFn, ownMachine, lookup, noSessBlock, notedFn, trackBlock)) {
		t.Fatal("todo with agent on unresolved machine must fail closed")
	}
	if VerifyTodoOwned(NewTodoOwnedPorts("mgr-1", "m1", "self", true, NewTodoTargetSnapshot(true, false, "foreign-orig", "", "", "", true, nil), idFn, ownMachine, lookup, noSessBlock, notedFn, trackBlock)) {
		t.Fatal("todo with foreign-manager origin must fail closed")
	}
}

func TestConfirmHandoffFormatsCardAndRechecksLiveSpace(t *testing.T) {
	var once Once
	var askedIx proto.Interaction
	spaceNow := ""
	var logged string
	req := NewHandoffRequest("m1", "s1", "box", "worker-1", false, nil, "agent_send", "Passport number TEST-0001", "app · box\n\nPassport number TEST-0001", nil, false, "secret_form")
	ports := NewHandoffPorts(
		func() (string, bool) { return "", true },
		func(string) bool { return false },
		func(string) ([]string, bool) { return nil, true },
		func() string { return "m1" },
		func(string, string) (proto.Session, bool) {
			return proto.Session{SessionID: "s1", Space: spaceNow}, true
		},
		func(string, string) string { return "app · box" },
		func(string, string, bool) PrivacyOutcome { return NewPrivacyOutcome(false, []string{"legal_id"}, true) },
		func() i18n.Lang { return i18n.En },
		func() string { return "ix_test1" },
		func(ix proto.Interaction) (proto.Resolution, error) {
			askedIx = ix
			spaceNow = "health" // moved spaces while waiting
			allow := true
			return proto.Resolution{Allow: &allow}, nil
		},
		func(proto.Interaction, proto.Resolution) bool { return true },
		func(f string, _ ...any) { logged = f },
	)
	ok, outcome, err := once.ConfirmHandoff(context.Background(), req, ports)
	if err != nil || ok || outcome != proto.OutcomeUnanswered {
		t.Fatalf("moved-space handoff = (%v, %q, %v), want (false, unanswered, nil)", ok, outcome, err)
	}
	if !strings.Contains(askedIx.Reason, "(categories:legal_id)") || strings.Contains(askedIx.Reason, "TEST-0001") || logged == "" {
		t.Fatalf("unexpected reason/log metadata: reason=%q logged=%q", askedIx.Reason, logged)
	}
	for _, want := range []string{"Destination: Agent: app · box", "Content: Passport number TEST-0001", "Why privacy check triggered: Matched privacy categories: legal/ID"} {
		if !strings.Contains(askedIx.Summary, want) {
			t.Fatalf("card summary missing %q:\n%s", want, askedIx.Summary)
		}
	}
}
