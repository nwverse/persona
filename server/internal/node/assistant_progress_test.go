package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func writeAssistantProgressFixture(t *testing.T, home, id string, withLoop bool) (string, string) {
	t.Helper()
	cwd := identity.AssistantDir(home)
	project := nonAlnum.ReplaceAllString(cwd, "-")
	tp := filepath.Join(home, ".claude", "projects", project, id+".jsonl")
	subDir := filepath.Join(strings.TrimSuffix(tp, ".jsonl"), "subagents")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	nextWake := now.Add(5 * time.Minute).Format(time.RFC3339)
	lines := []string{
		`{"type":"user","uuid":"u0","cwd":"` + cwd + `","timestamp":"` + now.Add(-3*time.Minute).Format(time.RFC3339) + `","message":{"role":"user","content":"Check the repo"}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"` + now.Add(-2*time.Minute).Format(time.RFC3339) + `","message":{"role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"tool_use","id":"tu_plan","name":"TodoWrite","input":{"todos":[{"content":"Inspect","status":"completed","activeForm":"Inspecting"},{"content":"Fix bug","status":"in_progress","activeForm":"Fixing bug"}]}}]}}`,
		`{"type":"user","uuid":"u1","timestamp":"` + now.Add(-110*time.Second).Format(time.RFC3339) + `","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_plan","content":"ok"}]}}`,
		`{"type":"attachment","uuid":"g1","timestamp":"` + now.Add(-100*time.Second).Format(time.RFC3339) + `","attachment":{"type":"goal_status","met":false,"condition":"tests pass","reason":"running"}}`,
	}
	if withLoop {
		lines = append(lines,
			`{"type":"assistant","uuid":"a_loop","timestamp":"`+now.Add(-90*time.Second).Format(time.RFC3339)+`","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu_loop","name":"ScheduleWakeup","input":{"delaySeconds":300,"reason":"poll status","prompt":"check again"}}]}}`,
			`{"type":"user","uuid":"u_loop","timestamp":"`+now.Add(-89*time.Second).Format(time.RFC3339)+`","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_loop","content":"Next wakeup scheduled for `+nextWake+`"}]}}`,
		)
	}
	// Pad above 2 KB so offline scan lists the transcript without needing kept/forked markers.
	padding := strings.Repeat("x", 2200)
	lines = append(lines,
		`{"type":"assistant","uuid":"a2","timestamp":"`+now.Add(-20*time.Second).Format(time.RFC3339)+`","message":{"role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"Working `+padding+`"},{"type":"tool_use","id":"tu_read","name":"Read","input":{"file_path":"/tmp/demo.go"}}]}}`,
	)
	if err := os.WriteFile(tp, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	subLine := `{"type":"user","timestamp":"` + now.Add(-30*time.Second).Format(time.RFC3339) + `","isSidechain":true}` + "\n" +
		`{"type":"assistant","timestamp":"` + now.Add(-15*time.Second).Format(time.RFC3339) + `","isSidechain":true,"message":{"role":"assistant","content":[{"type":"tool_use","id":"sub_t1","name":"Grep","input":{"pattern":"foo"}}]}}` + "\n"
	subMeta := `{"agentType":"Explore","description":"Search codebase","toolUseId":"toolu_sub1","spawnDepth":1}`
	if err := os.WriteFile(filepath.Join(subDir, "agent-sub1.jsonl"), []byte(subLine), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "agent-sub1.meta.json"), []byte(subMeta), 0o600); err != nil {
		t.Fatal(err)
	}
	return cwd, tp
}

func TestAssistantSessionsReportsClaudeSubagentsAndProgress(t *testing.T) {
	home := t.TempDir()
	const claudeID = "11111111-0000-4000-8000-000000000001"
	const codexID = "11111111-0000-4000-8000-000000000002"
	cwd, tp := writeAssistantProgressFixture(t, home, claudeID, true)
	codexCwd, codexTP := writeAssistantProgressFixture(t, home, codexID, true)

	n := &Node{
		home:    home,
		state:   &stateFile{},
		paths:   map[string]string{claudeID: tp, codexID: codexTP},
		bgScans: map[string]*bgScan{},
		metas:   map[string]quickMeta{},
		procs: map[string]*assistantProc{
			claudeID: {
				id:         claudeID,
				agent:      "claude",
				cwd:        cwd,
				busy:       true,
				lastActive: time.Now(),
				exited:     make(chan struct{}),
			},
			codexID: {
				id:          codexID,
				agent:       "codex",
				cx:          &codexConn{},
				cwd:         codexCwd,
				busy:        false,
				lastActive:  time.Now(),
				staleLooked: time.Now(),
				exited:      make(chan struct{}),
			},
		},
	}

	rows := n.assistantSessions()
	bySession := map[string]proto.Session{}
	for _, r := range rows {
		bySession[r.SessionID] = r
	}

	got, ok := bySession[claudeID]
	if !ok {
		t.Fatalf("missing claude session %s", claudeID)
	}
	if len(got.Subagents) != 1 || got.Subagents[0].ID != "sub1" || got.Subagents[0].SessionID != claudeID+"@sub1" || !got.Subagents[0].Running {
		t.Fatalf("claude subagents = %+v", got.Subagents)
	}
	if got.Activity == "" || got.ActivityAt == nil {
		t.Fatalf("claude activity = %q at %v, want non-empty", got.Activity, got.ActivityAt)
	}
	if got.Plan == nil || got.Plan.Done != 1 || got.Plan.Total != 2 || got.Plan.Current != "Fixing bug" {
		t.Fatalf("claude plan = %+v", got.Plan)
	}
	if got.Goal == nil || got.Goal.Objective != "tests pass" {
		t.Fatalf("claude goal = %+v", got.Goal)
	}
	if got.Loop == nil {
		t.Fatalf("claude loop = nil, want active loop")
	}

	// Verify listKey reacts to Subagents, Activity, and Plan changes so publish pushes updates.
	baseKey := listKey([]proto.Session{got})
	noSubs := got
	noSubs.Subagents = nil
	if listKey([]proto.Session{noSubs}) == baseKey {
		t.Fatalf("listKey did not change when Subagents changed")
	}
	noPlan := got
	noPlan.Plan = nil
	if listKey([]proto.Session{noPlan}) == baseKey {
		t.Fatalf("listKey did not change when Plan changed")
	}
	noAct := got
	noAct.Activity, noAct.ActivityAt = "", nil
	if listKey([]proto.Session{noAct}) == baseKey {
		t.Fatalf("listKey did not change when Activity changed")
	}

	// Codex headless assistant rows must stay untouched.
	codexRow, ok := bySession[codexID]
	if !ok {
		t.Fatalf("missing codex session %s", codexID)
	}
	if len(codexRow.Subagents) != 0 || codexRow.Activity != "" || codexRow.Plan != nil || codexRow.Goal != nil || codexRow.Loop != nil {
		t.Fatalf("codex row unexpectedly populated: subs=%v activity=%q plan=%+v goal=%+v loop=%+v",
			codexRow.Subagents, codexRow.Activity, codexRow.Plan, codexRow.Goal, codexRow.Loop)
	}
}

func TestScanOfflineReportsClaudeSubagentsActivityAndPlan(t *testing.T) {
	home := t.TempDir()
	const id = "22222222-0000-4000-8000-000000000001"
	writeAssistantProgressFixture(t, home, id, true)
	forgetOfflineScan()
	defer forgetOfflineScan()

	n := &Node{
		home:    home,
		paths:   map[string]string{},
		bgScans: map[string]*bgScan{},
		metas:   map[string]quickMeta{},
	}
	rows := n.scanOffline()
	var got *proto.Session
	for i := range rows {
		if rows[i].SessionID == id {
			got = &rows[i]
			break
		}
	}
	if got == nil {
		t.Fatalf("offline claude assistant session %s not found in %+v", id, rows)
	}
	if len(got.Subagents) != 1 || got.Subagents[0].ID != "sub1" || got.Subagents[0].SessionID != id+"@sub1" {
		t.Fatalf("offline subagents = %+v", got.Subagents)
	}
	if got.Activity == "" || got.ActivityAt == nil {
		t.Fatalf("offline activity = %q at %v, want non-empty", got.Activity, got.ActivityAt)
	}
	if got.Plan == nil || got.Plan.Done != 1 || got.Plan.Total != 2 || got.Plan.Current != "Fixing bug" {
		t.Fatalf("offline plan = %+v", got.Plan)
	}
	if got.Goal == nil || got.Goal.Objective != "tests pass" {
		t.Fatalf("offline goal = %+v", got.Goal)
	}
	if got.Loop != nil {
		t.Fatalf("offline loop = %+v, want nil for stopped session", got.Loop)
	}
}
