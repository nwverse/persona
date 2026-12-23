package herdr

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"testing"

	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/rpc"
)

type coreCheckoutNode struct{ localws.Host }

func (coreCheckoutNode) RealPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}

// Exercise the real CoreHost and line protocol. The fake server has created
// the terminal by the time it drops or corrupts the terminal.run reply.
func TestHerdrCoreWorktreeLostOpenReplyDoesNotRunAgain(t *testing.T) {
	for _, scenario := range []string{"EOF", "decode-envelope", "decode-result"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, source := t.Context(), t.TempDir()
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{
				{"init", "-b", "main"},
				{"-c", "user.name=Example", "-c", "user.email=me@example.com", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "Initial"},
			} {
				if _, err := localws.Git(ctx, source, args...); err != nil {
					t.Fatal(err)
				}
			}
			repo, err := localws.RepoAt(ctx, source)
			if err != nil {
				t.Fatal(err)
			}
			hc := newFakeHC(t)
			hc.mu.Lock()
			hc.doc = appDoc(source)
			hc.runReply = func(c net.Conn, id json.RawMessage) {
				switch scenario {
				case "decode-envelope":
					_, _ = fmt.Fprintln(c, "{")
				case "decode-result":
					_, _ = fmt.Fprintf(c, "{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":false}\n", id)
				}
			}
			hc.mu.Unlock()
			in := localws.WorktreeCreateParams{ForAgent: true, Cwd: source, Path: filepath.Join(home, "checkout"), Branch: "stage", WorkspaceKey: "worker"}
			for attempt := range 3 {
				n := localws.New(&localws.State{}, home, home, nil, false, coreCheckoutNode{})
				got, err := n.CreateFixedWorktree(ctx, hcHost(hc), "", repo, in)
				var pending *rpc.Error
				if got.Path != "" || !errors.As(err, &pending) || pending.Code != "worktree_receipt_pending" {
					t.Fatalf("attempt %d: got %+v, err=%v", attempt, got, err)
				}
			}
			hc.mu.Lock()
			defer hc.mu.Unlock()
			if hc.ran != 1 || len(hc.terms) != 1 || hc.terms[0]["cwd"] != in.Path {
				t.Fatalf("terminal.run executions=%d, terminals=%+v", hc.ran, hc.terms)
			}
		})
	}
}
