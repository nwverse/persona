package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestConversationRecallQueryTailAndBudget(t *testing.T) {
	f, e := newFake(t)
	e.mu = &sync.RWMutex{}
	seedReadDocs(t, f, e, []seedReadDoc{{source: "project:atlas", text: "standing"}})
	for _, size := range []int{8192, 8193, 8194, 8195, 8422} {
		tail := strings.Repeat("a", 8185) + "end"
		query := "🌊" + strings.Repeat("x", size-8192) + tail
		want := strings.Repeat("x", min(size-8192, 4)) + tail
		if size == 8192 {
			want = query
		}
		p := entriesV2Params("", []string{"atlas"}, query)
		p.Scope, p.Visibility, p.Project, p.CallerScene = "owner", "private", "atlas", "owner_leader"
		e.cfg.conversations = &conversations{input: conversationInput{Projects: []string{"atlas"}}, run: func(ctx context.Context, in conversationInput) ([]labeledEntry, error) {
			deadline, _ := ctx.Deadline()
			if left := time.Until(deadline); left < 2*time.Second || left > 2400*time.Millisecond {
				t.Errorf("unexpected conversation budget %v", left)
			}
			if in.Query != want {
				t.Errorf("conversation query lost its suffix at %d bytes", size)
			}
			return nil, nil
		}}
		if _, err := e.answerEntries(t.Context(), p); err != nil {
			t.Fatal(err)
		}
		var got string
		if json.Unmarshal(f.recallBodies[len(f.recallBodies)-1]["query"], &got) != nil || got != want {
			t.Fatalf("legacy query lost its suffix at %d bytes", size)
		}
	}
}

func TestConversationReadyBeforeSlowRecall(t *testing.T) {
	f, e := newFake(t)
	e.mu = &sync.RWMutex{}
	seedReadDocs(t, f, e, []seedReadDoc{{source: "project:atlas", text: "standing"}})
	p := entriesV2Params("", []string{"atlas"}, "question")
	p.Scope, p.Visibility, p.Project, p.CallerScene = "owner", "private", "atlas", "owner_leader"
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	lookup := make(chan context.Context, 1)
	e.cfg.conversations = &conversations{input: conversationInput{Projects: []string{"atlas"}}, run: func(ctx context.Context, _ conversationInput) ([]labeledEntry, error) {
		lookup <- ctx
		return []labeledEntry{{MemoryEntry: wire.MemoryEntry{Text: "ready", SourceRef: "conversation:root"}, entryLabels: entryLabels{"main", "atlas", "private"}}}, nil
	}}
	e = learningTransport(t, e, func(req *http.Request) (*http.Response, bool, error) {
		if !strings.HasSuffix(req.URL.Path, "/memories/recall") {
			return nil, false, nil
		}
		select {
		case child := <-lookup:
			<-child.Done()
		case <-ctx.Done():
			t.Fatal("conversation lookup did not start")
		}
		return nil, false, nil
	})
	page, err := e.answerEntries(ctx, p)
	if err != nil || len(page.Entries) != 2 || page.Entries[0].Text != "ready" {
		t.Fatalf("completed conversation missing after slow recall: %v", err)
	}
}

func TestConversationNodeInheritedPipe(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("requires Node")
	}
	script := filepath.Join(t.TempDir(), "hold.mjs")
	const source = `import { spawn } from 'node:child_process'
spawn(process.execPath, ['-e', 'setTimeout(() => {}, 2000)'], {stdio: ['ignore', 'inherit', 'inherit']})
setInterval(() => {}, 1000)
`
	if err := os.WriteFile(script, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	deadline, _ := ctx.Deadline()
	_, err := nodeRunner(script)(ctx, conversationInput{Query: "question"})
	over := time.Since(deadline)
	t.Logf("runner returned %v after cancellation deadline", over)
	if err == nil || ctx.Err() != context.DeadlineExceeded || over < 40*time.Millisecond || over >= 100*time.Millisecond {
		t.Fatalf("inherited pipe cleanup took %v: %v", over, err)
	}
}

func TestRecallQueryJSONReplacement(t *testing.T) {
	var env entriesEnvelope
	if err := json.Unmarshal([]byte("{\"query\":\"a\xffb\"}"), &env); err != nil {
		t.Fatal(err)
	}
	if got := recallQuery(env.Query); got != "a\ufffdb" {
		t.Fatalf("lost JSON replacement character: %q", got)
	}
}
