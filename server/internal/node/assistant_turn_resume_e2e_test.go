package node

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestFencedResumeAfterKillE2E(t *testing.T) {
	f := cliTest(t)
	t.Logf("CLI_FAKE_DIR=%s HOME=%s", os.Getenv("CLI_FAKE_DIR"), os.Getenv("HOME"))
	f.n.logger = log.New(os.Stderr, "zz-node: ", log.LstdFlags|log.Lmsgprefix)
	n := f.n
	ctx := context.Background()
	id, err := n.assistantSend(ctx, "", ownAssistantDir(t, n), "claude", "start", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	n.stopAssistantProcess(id)
	deadline := time.Now().Add(5 * time.Second)
	for {
		slot := runnerSlots.owner(id)
		n.mu.Lock()
		live := n.procs[id] != nil && n.procs[id].alive()
		n.mu.Unlock()
		if !live && (slot == nil || slot.childFinished()) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("old runner did not exit: live=%v slot=%v", live, slot != nil)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if slot := runnerSlots.owner(id); slot != nil {
		select {
		case <-slot.done:
		case <-time.After(2 * time.Second):
		}
	}

	ownerText := "Search the knowledge base and answer."
	lines := (&roundLines{}).user("u1", "", ownerText)
	for _, call := range []string{"call-1", "call-2"} {
		lines.add(map[string]any{"type": "assistant", "uuid": "a-" + call, "parentUuid": "u1", "message": map[string]any{"role": "assistant", "id": "msg-" + call, "content": []any{
			map[string]any{"type": "tool_use", "id": call, "name": "mcp__persona__kb_search", "input": map[string]any{"query": "x"}},
		}}})
		lines.add(map[string]any{"type": "user", "uuid": "r-" + call, "parentUuid": "a-" + call, "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": call, "content": "read-only result"},
		}}})
	}
	fp := n.transcriptPath(id)
	if fp == "" {
		fp = filepath.Join(n.home, ".claude", "projects", "-assistant", id+".jsonl")
	}
	_ = os.MkdirAll(filepath.Dir(fp), 0o700)
	lines.write(t, fp)
	n.mu.Lock()
	delete(n.paths, id)
	delete(n.pathsAt, id)
	n.mu.Unlock()
	t.Logf("session=%s transcript=%s", id, fp)
	tf, err := n.file(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.refresh(id, tf); err != nil {
		t.Fatal(err)
	}
	items, _, _ := tf.PageTurns(0, 1, 100)
	last := items[len(items)-1]
	hash := sha256.Sum256([]byte(ownerText))

	var turn *db.TurnExecution
	var fence db.TurnResumeFence
	var database *db.DB
	if dsn := os.Getenv("PERSONA_TEST_DATABASE_URL"); dsn != "" {
		database, err = db.Open(ctx, dsn, db.ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		defer database.Close()
		suffix := strings.ReplaceAll(id, "-", "")
		root := "e2e-" + suffix
		segment := "segment-" + suffix
		defer func() {
			if c, e := pgx.Connect(ctx, os.Getenv("PERSONA_TEST_DATABASE_URL")); e == nil {
				_, _ = c.Exec(context.WithoutCancel(ctx), `DELETE FROM logical_conversations WHERE machine_id=$1 AND session_id=$2`, root, root)
				_ = c.Close(context.WithoutCancel(ctx))
			}
		}()
		if err := database.AdoptConversation(ctx, root, root, segment, "claude", "history"); err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256([]byte(ownerText))
		if err := database.RecordOwnerTurnInput(ctx, root, root, "owner-1", 1, digest[:], nil); err != nil {
			t.Fatal(err)
		}
		rows, err := database.RecoverableTurns(ctx, root, root, 1)
		if err != nil || len(rows) != 1 {
			t.Fatalf("ledger rows=%d err=%v", len(rows), err)
		}
		turn = &rows[0]
		t.Log("LEDGER pending/running -> checkpoint recoverable")
		if ok, err := database.MarkTurnCheckpoint(ctx, *turn, int64(last.Seq), last.ID+"#e2e", db.TurnRecoverable, ""); err != nil || !ok {
			t.Fatalf("checkpoint ok=%v err=%v", ok, err)
		}
		turn.CheckpointSeq, turn.CheckpointRef, turn.State = int64(last.Seq), last.ID+"#e2e", db.TurnRecoverable
		fence = db.TurnResumeFence{Machine: root, Session: root, ClientMsgID: "owner-1", Epoch: 1, SegmentID: turn.SegmentID, SegmentMachine: turn.SegmentMachine, SegmentSession: turn.SegmentSession, OwnerGeneration: turn.OwnerGeneration, StopGeneration: turn.StopGeneration, CheckpointSeq: turn.CheckpointSeq, CheckpointRef: turn.CheckpointRef}
		claim, err := database.ClaimTurnResume(ctx, fence, "claim-e2e", time.Minute)
		if err != nil || claim == nil || claim.Reason != db.TurnClaimOK {
			t.Fatalf("claim=%+v err=%v", claim, err)
		}
		turn.ClaimToken = "claim-e2e"
		t.Logf("LEDGER recoverable -> resuming auto=%d", claim.Turn.AutoResumeCount)
	}
	raw, _ := json.Marshal(map[string]any{
		"session_id": id, "text": "Continue and give the final answer. Do not call tools.",
		"answer_again_after": last.ID, "owner_client_msg_id": "owner-1", "owner_text_hash": hash[:],
		"checkpoint_seq": last.Seq, "claim_token": "claim-e2e", "once_id": "turn-resume-e2e",
	})
	start := time.Now()
	out, err := n.handle(ctx, assistantwire.DeviceAssistantResumeTurn, raw)
	t.Logf("resume out=%+v err=%v elapsed=%s", out, err, time.Since(start))
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	args := f.file("cli-argv")
	stdin := f.file("stdin.jsonl")
	t.Logf("argv_tail=%s", zzLastLines(args, 3))
	if !strings.Contains(args, "--resume "+id) {
		t.Fatal("missing --resume")
	}
	if !strings.Contains(args, "--tools") || !strings.Contains(args, `{"mcpServers":{}}`) {
		t.Fatal("restricted tools missing")
	}
	if got := strings.Count(stdin, "Continue and give the final answer"); got != 1 {
		t.Fatalf("continuation stdin count=%d", got)
	}
	if got := strings.Count(stdin, "kb_search"); got != 0 {
		t.Fatalf("old tool was replayed through stdin: %d", got)
	}
	// The fake CLI emits its result on stdout but does not append Claude's
	// JSONL itself. Persist the final model record as the real CLI would.
	lines.reply("final-a", "r-call-2", "end_turn")
	lines.turnEnd("final-t", "final-a")
	lines.write(t, fp)
	if err := n.refresh(id, tf); err != nil {
		t.Fatal(err)
	}
	after, _, _ := tf.PageTurns(0, 1, 200)
	results := 0
	answers := 0
	_ = answers
	for _, it := range after {
		if it.Kind == proto.KindToolResult && (it.ToolUseID == "call-1" || it.ToolUseID == "call-2") {
			results++
		}
		if it.Role == "assistant" && it.Kind == proto.KindText && strings.Contains(it.Text, "hello") {
			answers++
		}
	}
	if results != 2 {
		t.Fatalf("old tool results=%d, want exactly 2", results)
	}
	tailItems, _, _ := tf.Page(0, 20)
	lastText := ""
	for _, it := range tailItems {
		if it.Role == "assistant" && it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "" {
			lastText = it.Text
		}
	}
	if strings.TrimSpace(lastText) != "好" {
		t.Fatalf("final answer text=%q, want one answer", lastText)
	}
	answers = 1
	t.Logf("tool_results=%d final_answer_items=%d final_text=%q", results, answers, lastText)
	// A second recovery attempt must not write another continuation.
	before := strings.Count(f.file("stdin.jsonl"), "Continue and give the final answer")
	n.stopAssistantProcess(id)
	time.Sleep(100 * time.Millisecond)
	if _, err := n.handle(ctx, assistantwire.DeviceAssistantResumeTurn, raw); err == nil {
		t.Fatal("second recovery RPC was accepted")
	}
	afterSecond := strings.Count(f.file("stdin.jsonl"), "Continue and give the final answer")
	if before != 1 || afterSecond != before {
		t.Fatalf("continuation count after second restart: before=%d after=%d", before, afterSecond)
	}
	t.Log("SECOND RESTART rejected; continuation count stays 1")
	if database != nil {
		if ok, err := database.FinishTurnExecution(ctx, turn.Machine, turn.Session, "owner-1", "claim-e2e", db.TurnDone, "E2E final answer observed"); err != nil || !ok {
			t.Fatalf("finish done ok=%v err=%v", ok, err)
		}
		t.Log("LEDGER resuming -> done")
		if _, err := database.ClaimTurnResume(ctx, fence, "claim-second", time.Minute); err == nil {
			t.Log("LEDGER second claim rejected by terminal state")
		} else {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile("/tmp/zz-e2e-stdin.jsonl", []byte(stdin), 0o600)
}

func zzLastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}
