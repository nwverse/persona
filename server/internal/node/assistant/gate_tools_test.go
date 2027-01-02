package assistant

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	larkgate "github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

type stubRuntimeSkillDeps struct {
	prepared            bool
	instructionPrepared bool
	mu                  sync.Mutex
	restoreCalls        int
	syncTargets         []string
	logs                []string
}

func (s *stubRuntimeSkillDeps) DirectoryPrepared(string) bool   { return s.prepared }
func (s *stubRuntimeSkillDeps) InstructionPrepared(string) bool { return s.instructionPrepared }
func (s *stubRuntimeSkillDeps) SyncSkillDir(_ string, target string) {
	s.syncTargets = append(s.syncTargets, target)
}
func (s *stubRuntimeSkillDeps) RestoreInstructions(cwd string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restoreCalls++
	RestoreInstructionFallback(cwd, s.Logf)
}
func (s *stubRuntimeSkillDeps) Logf(format string, args ...any) {
	s.logs = append(s.logs, format)
}

type stubGateExecDeps struct {
	cfg           proto.AssistantLark
	script        string
	cwd           string
	home          string
	title         string
	call          larkgate.LarkCall
	original      string
	editable      bool
	outcome       LarkGateOutcome
	outcomeErr    error
	applyEditErr  error
	appliedCall   larkgate.LarkCall
	appliedEdited string
	appliedCard   proto.LarkLetThrough
	applyCalled   bool
}

func (s *stubGateExecDeps) PrepareCommand(*exec.Cmd)                     {}
func (s *stubGateExecDeps) Lark(context.Context) proto.AssistantLark     { return s.cfg }
func (s *stubGateExecDeps) GateScript(string, *proto.CommandGate) string { return s.script }
func (s *stubGateExecDeps) Home() string                                 { return s.home }
func (s *stubGateExecDeps) StateCwd(string) string                       { return s.cwd }
func (s *stubGateExecDeps) LarkEnv(string, string) ([]string, func())    { return nil, func() {} }
func (s *stubGateExecDeps) RuntimeTitle(string) (string, bool)           { return s.title, s.title != "" }
func (s *stubGateExecDeps) EditableCall(proto.AssistantLark, string, string) (larkgate.LarkCall, string, bool) {
	return s.call, s.original, s.editable
}
func (s *stubGateExecDeps) CheckOutcome(context.Context, string, string, string, proto.Interaction) (LarkGateOutcome, error) {
	return s.outcome, s.outcomeErr
}
func (s *stubGateExecDeps) ApplyEdit(_ context.Context, _ proto.AssistantLark, _ string, card proto.LarkLetThrough, call larkgate.LarkCall, edited string) error {
	s.applyCalled = true
	s.appliedCard = card
	s.appliedCall = call
	s.appliedEdited = edited
	return s.applyEditErr
}

func TestAssistantRuntimeSkillsForSendRestoresFallbackInsideWithSkills(t *testing.T) {
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, AssistantInstructionMode), []byte(AssistantInstructionModeViews), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, AssistantInstructionFallback), []byte("full-claude"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, AssistantNonClaudeFallback), []byte("full-non-claude"), 0o600); err != nil {
		t.Fatal(err)
	}

	deps := &stubRuntimeSkillDeps{prepared: false, instructionPrepared: true}
	AssistantRuntimeSkillsForSend(deps, cwd)

	if deps.restoreCalls != 1 {
		t.Fatalf("RestoreInstructions calls = %d, want 1", deps.restoreCalls)
	}
	if len(deps.syncTargets) != 0 {
		t.Fatalf("unexpected SyncSkillDir calls: %v", deps.syncTargets)
	}
	mode, err := os.ReadFile(filepath.Join(cwd, AssistantInstructionMode))
	if err != nil {
		t.Fatal(err)
	}
	if string(mode) != AssistantInstructionModeFull {
		t.Fatalf("instruction mode = %q, want %q", string(mode), AssistantInstructionModeFull)
	}
}

func TestAssistantGateToolPassesTypedLarkCallToApplyEdit(t *testing.T) {
	cwd := t.TempDir()
	script := filepath.Join(cwd, "gate.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	expectedCall := larkgate.LarkCall{
		Gate:   0,
		Method: "POST",
		Path:   "/messages",
		Body:   `{"text":"before"}`,
	}
	deps := &stubGateExecDeps{
		script:   script,
		cwd:      cwd,
		home:     cwd,
		call:     expectedCall,
		original: "before",
		editable: true,
		outcome:  NewLarkGateOutcome("allow", "", "", "after", "", proto.LarkLetThrough{Kind: proto.LarkThroughCard}, false, false, false),
	}
	gate := &proto.CommandGate{
		Command: "lark",
		Script:  "gate.sh",
		Tool:    &proto.GateTool{Name: "lark_api"},
	}

	res := AssistantGateTool(context.Background(), deps, gate, "sess-1", json.RawMessage(`{"args":["POST","/messages"]}`))
	if res.IsError {
		t.Fatalf("unexpected error tool result: %+v", res)
	}
	if !deps.applyCalled {
		t.Fatal("expected ApplyEdit to be called for edited command")
	}
	if deps.appliedCall.Gate != expectedCall.Gate ||
		deps.appliedCall.Method != expectedCall.Method ||
		deps.appliedCall.Path != expectedCall.Path ||
		deps.appliedCall.Body != expectedCall.Body {
		t.Fatalf("applied call = %+v, want %+v", deps.appliedCall, expectedCall)
	}
	if deps.appliedEdited != "after" {
		t.Fatalf("applied edited = %q, want %q", deps.appliedEdited, "after")
	}
	if !strings.HasPrefix(deps.appliedCard.InteractionID, "ix_") {
		t.Fatalf("interaction id = %q, want ix_ prefix", deps.appliedCard.InteractionID)
	}
}

func TestGateScriptBaseEnvStripsCategoryVars(t *testing.T) {
	t.Setenv(CategoriesEnv, "finance")
	t.Setenv(nodeclient.CategoriesFileEnv, "/tmp/categories")
	t.Setenv("PERSONA_GATE_KEEP_TEST", "yes")

	env := gateScriptBaseEnv()
	var kept bool
	for _, kv := range env {
		if strings.HasPrefix(kv, CategoriesEnv+"=") || strings.HasPrefix(kv, nodeclient.CategoriesFileEnv+"=") {
			t.Fatalf("gateScriptBaseEnv leaked stripped env var: %q", kv)
		}
		if kv == "PERSONA_GATE_KEEP_TEST=yes" {
			kept = true
		}
	}
	if !kept {
		t.Fatal("gateScriptBaseEnv dropped unrelated env var")
	}
}
