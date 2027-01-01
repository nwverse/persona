package codexdaemon

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// codexCompactCommand: text is Codex's /compact and nothing else, with no photos.
func codexCompactCommand(text string, images []proto.Image) bool {
	return CompactCommand(text, len(images))
}

// compactCodex compacts the thread of session id, which its app-server runs and Persona has joined, while no turn runs
// in it. Codex's compaction is a task of its own that takes the place of a running turn instead of waiting for it,
// and the TUI refuses /compact mid-turn too. So a thread the node saw busy is refused, and one it saw idle is read from
// the app-server just before: a turn begun since the node last heard is not cut short. Refused, nothing is sent; it is
// never steered into the turn.
func (n *Registry) compactCodex(ctx context.Context, id string) error {
	c, t, err := n.OwnerCtx(ctx, id)
	if err != nil {
		return ownerRefusal(err, "仅查看")
	}
	busy := t.status == proto.StatusWorking || t.status == proto.StatusBlocked
	if !busy {
		var reply struct {
			Thread threadData `json:"thread"`
		}
		if err := c.wire.Call(ctx, "thread/read", readTurnParams{ThreadID: t.id, IncludeTurns: false}, &reply); err != nil {
			return codexdesktop.Refusal("codex_read_only", "没能读到会话在 app-server 上的状态，没有压缩："+err.Error())
		}
		busy = reply.Thread.Status.Type() == "active"
	}
	if busy {
		return codexdesktop.Refusal("codex_compact_busy", "Codex 正在运行这一轮，等它结束再压缩；这次什么都没发")
	}
	err = c.wire.Call(ctx, "thread/compact/start", map[string]string{"threadId": t.id}, nil)
	var re refusedError
	if errors.As(err, &re) {
		if re.RPCCode() == -32601 || re.RPCCode() == -32602 { // an app-server without it, or that does not take it for this thread
			return codexdesktop.Refusal("codex_refused", re.Error())
		}
		return sessionexec.Uncertain(re)
	}
	if err != nil {
		return sessionexec.Uncertain(err)
	}
	n.logf("codex %s: compacting, as the user asked", shortID(id))
	n.Notify()
	return nil
}
