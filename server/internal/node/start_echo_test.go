package node

import (
	"github.com/nwverse/persona/server/internal/node/echomatch"
	"github.com/nwverse/persona/server/internal/proto"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStartEchoCorrelatesItsFirstInput(t *testing.T) {
	useSignedInClaudeProbe(t)
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	startPane(t, f, screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi"))
	promptLands(t, f, home, cwd)
	const prompt = "fix the \"build\"\nsecond line"
	attachments := strings.Repeat("Review the logs\n", 30)
	_, err := request(t, n, "session.start", map[string]any{"session_id": startID, "cwd": cwd, "workspace_id": "w1", "prompt": prompt, "task_attachments": attachments, "client_msg_id": "inline-first"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(pageItems(t, n, startID), func(it proto.Item) bool { return it.ClientMsgID == "inline-first" && it.Role == "user" }) {
		t.Fatal("first transcript input did not receive the start correlator")
	}
	rec, ok := n.echoes.Record(startID, "inline-first")
	if !ok || !rec.StartInput || rec.Text != echomatch.Clip(prompt+"\n\n"+attachments) || rec.AfterSeq != 0 {
		t.Fatalf("record %+v present=%v", rec, ok)
	}
}

// When ultracode leaves the command in the box and holds the first prompt, the start echo
// record handed to the start-echo defer must still carry empty text, not the held message.
func TestUltracodeHoldLeavesStartEchoEmpty(t *testing.T) {
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "project"))
	plain, ansi := screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi")
	typedTxt, typedANSI := screenFixture(t, "claude-2.1.312-typed-162.txt"), screenFixture(t, "claude-2.1.312-typed-162.ansi")
	startPane(t, f, plain, ansi)
	f.handle("agent.prompt", func(p map[string]any) any {
		if str(p["text"]) != "/effort ultracode on" {
			return map[string]any{}
		}
		f.setScreens("w1:p2", typedTxt, typedANSI)
		return herdrFail{Code: "timeout", Message: "no answer from the terminal"}
	})
	if _, err := request(t, n, "session.start", map[string]any{
		"cwd": cwd, "workspace_id": "w1", "prompt": "fix the build", "ultracode": true,
		"client_msg_id": "ultra-echo-held",
	}); err != nil {
		t.Fatalf("the start failed: %v", err)
	}
	n.firstWait.Wait()
	rec, ok := n.echoes.Record(startedID(f), "ultra-echo-held")
	if !ok {
		t.Fatal("start echo record missing after the ultracode hold")
	}
	if rec.Text != "" {
		t.Fatalf("start echo text = %q, want empty after ultracode held the prompt", rec.Text)
	}
}
