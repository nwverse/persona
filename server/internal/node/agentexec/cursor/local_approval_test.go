package cursor

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

func cursorApprovalFixtureScreen(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "screen", "testdata", "cursor-2026.12.04-shell-approval.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A permission card belongs only to a blocked Cursor pane whose visible screen carries that box. Another CLI, an
// unblocked pane and a pane without the box contribute no card and do not keep the old occurrence alive.
func TestApprovalCardsOnlyCursorPanesWithAnOpenBox(t *testing.T) {
	local := &Local{}
	const pane = "w1:p1"
	a := host.Agent{Agent: cursorAgent, PaneID: pane, Title: "Git Status Report", Cwd: "/work/repo"}
	other := host.Agent{Agent: "claude", PaneID: "w1:p2", Title: "Other", Cwd: "/work/repo"}
	idle := host.Agent{Agent: cursorAgent, PaneID: "w1:p3", Title: "Idle", Cwd: "/work/repo"}
	text := cursorApprovalFixtureScreen(t)
	read := func(context.Context, string) (string, error) { return text, nil }
	blocked := func(id string, _ host.Agent) bool { return id != "cursor-idle" }

	cards := local.ApprovalCards(context.Background(), maps.All(map[string]host.Agent{
		"cursor-cli-1": a,
		"claude-1":     other,
		"cursor-idle":  idle,
	}), blocked, read)
	if len(cards) != 1 {
		t.Fatalf("only the blocked Cursor pane yields a card: %+v", cards)
	}
	card := cards[0]
	if card.SessionID != "cursor-cli-1" || !strings.HasPrefix(card.ID, ApprovalPrefix) || card.Agent != cursorAgent {
		t.Fatalf("card ownership = %+v", card)
	}
	again := local.ApprovalCards(context.Background(), maps.All(map[string]host.Agent{"cursor-cli-1": a}), blocked, read)
	if len(again) != 1 || again[0].ID != card.ID || !again[0].CreatedAt.Equal(card.CreatedAt) {
		t.Fatalf("the same open box keeps its occurrence: %+v", again)
	}
	gone := local.ApprovalCards(context.Background(), maps.All(map[string]host.Agent{"cursor-cli-1": a}), blocked,
		func(context.Context, string) (string, error) { return "  → Add a follow-up\n", nil })
	if len(gone) != 0 {
		t.Fatalf("a screen without the box lists no card: %+v", gone)
	}
	if len(local.ask.first) != 0 {
		t.Fatalf("a disappeared card kept its occurrence: %+v", local.ask.first)
	}
}

// An answer pinned to an older occurrence is rejected before any key is pressed. This is the ownership boundary that
// prevents a stale phone action from approving a different command in the same pane.
func TestApprovalAnswerRejectsStaleOccurrenceBeforeKeys(t *testing.T) {
	local := &Local{}
	const id = ApprovalPrefix + "session-rev"
	now := time.Now()
	local.ask.CreatedAt(id, now)
	pressed := 0
	io := approvalTestIO{sendKeys: func(string, ...string) error { pressed++; return nil }}
	a := host.Agent{Agent: cursorAgent, PaneID: "w1:p1"}
	allow := true
	err := local.Answer(context.Background(), "cursor-cli-1", id, now.Add(time.Second), proto.Resolution{Allow: &allow}, func() (host.Agent, bool) { return a, true },
		func(context.Context, string) (string, error) { return cursorApprovalFixtureScreen(t), nil }, nil, io, nil, func(string, string) {}, func(string, string) {})
	if refusalCode(err) != screen.PromptChanged {
		t.Fatalf("stale answer error = %v", err)
	}
	if pressed != 0 {
		t.Fatalf("stale answer pressed %d keys", pressed)
	}
}

type approvalTestIO struct {
	sendKeys func(pane string, keys ...string) error
}

func refusalCode(err error) string {
	var rpcErr *rpc.Error
	if errors.As(err, &rpcErr) {
		return rpcErr.Code
	}
	return ""
}

func (io approvalTestIO) SendKeys(_ context.Context, pane string, keys ...string) error {
	return io.sendKeys(pane, keys...)
}
func (approvalTestIO) HostPrompt(context.Context, string, string) error { return nil }
