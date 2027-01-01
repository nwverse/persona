package codexdaemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexresume"
)

type rewindTurn struct {
	ID     string            `json:"id"`
	Status string            `json:"status"`
	Items  codexresume.Items `json:"items"`
}

func ReadTurns(ctx context.Context, c codexresume.Caller, id string) ([]codexresume.Turn, error) {
	rows, err := codexresume.ReadTurns[rewindTurn](ctx, c, id, MethodMissing)
	if err != nil {
		return nil, err
	}
	turns := make([]codexresume.Turn, 0, len(rows))
	for _, r := range rows {
		turns = append(turns, codexresume.NewTurn(r.ID, r.Status, r.Items.UserTexts()))
	}
	return turns, nil
}

func MethodMissing(err error) bool {
	var native refusedError
	return errors.As(err, &native) && native.RPCCode() == -32601
}

type RewindRequest struct {
	prompt, targetItemID, expectedHistory string
	occurrence                            int
	promptsAfter                          *int
}

func NewRewindRequest(prompt, target, history string, occurrence int, after *int) RewindRequest {
	return RewindRequest{prompt, target, history, occurrence, after}
}

type RewindHistory interface {
	Materialize(string) (*transcript.File, error)
	Refresh(string, *transcript.File) error
}

func rewindError(code, format string, args ...any) error {
	return &rpc.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func (n *Registry) Rewind(ctx context.Context, id string, o RewindRequest, history RewindHistory) (string, error) {
	if _, err := codexhistory.SQLiteProgram(); err != nil {
		return "", rewindError("rewind_unsupported", "The node needs sqlite3 to synchronize Codex history after rewinding.")
	}
	c, t, err := n.OwnerCtx(ctx, id)
	if err != nil {
		return "", err
	}
	if t.Turn() != "" || t.Status() == proto.StatusWorking || t.Status() == proto.StatusBlocked {
		return "", rewindError("rewind_busy", "Wait for Codex to finish its current turn before rewinding.")
	}
	exited := n != nil && n.Exits().IsExited(id)
	unreserve := c.reserveSend(t.ID())
	defer func() {
		unreserve()
		if exited {
			c.enqueueBackgroundReleases([]string{id})
		}
	}()
	if err := c.joinWithMode(ctx, id, true, !exited, false); err != nil {
		return "", err
	}
	if exited {
		n.Exits().NoteTransientJoin(id)
	}
	var state struct {
		Thread threadData `json:"thread"`
	}
	if err := c.Call(ctx, "thread/read", readTurnParams{ThreadID: t.ID(), IncludeTurns: false}, &state); err != nil {
		return "", err
	}
	if state.Thread.ID != t.ID() {
		return "", rewindError("rewind_mismatch", "The native Codex conversation changed.")
	}
	if state.Thread.Status.Type() == "active" {
		return "", rewindError("rewind_busy", "Wait for Codex to become idle before rewinding.")
	}
	turns, err := ReadTurns(ctx, codexresume.CallerFunc(c.Call), t.ID())
	if err != nil {
		return "", err
	}
	// Fail before the native mutation if this node cannot materialize the canonical conversation,
	// and verify expected_history / target_item_id against the freshly materialized history.
	f, err := history.Materialize(id)
	if err != nil {
		return "", rewindError("rewind_failed", "Could not read the current Codex history: %v", err)
	}
	if _, _, rerr := f.RefreshSpan(); rerr != nil {
		return "", rewindError("rewind_failed", "Could not read the current Codex history: %v", rerr)
	}
	if o.expectedHistory != "" {
		if cur := f.End().History; cur != "" && cur != o.expectedHistory {
			return "", rewindError("rewind_mismatch", "The conversation changed before rewinding. Reload and try again.")
		}
	}
	resolved := o
	if targetID := strings.TrimSpace(o.targetItemID); targetID != "" && (strings.TrimSpace(o.prompt) == "" || o.occurrence < 1) {
		pText, occ, after, _, rerr := codexresume.ResolveItem(f, targetID)
		if rerr != nil {
			return "", rerr
		}
		resolved.prompt, resolved.occurrence, resolved.promptsAfter = pText, occ, &after
	}
	target, prompt, err := codexresume.PlanTarget(turns, codexresume.NewOptions(resolved.prompt, resolved.occurrence, resolved.promptsAfter))
	if err != nil {
		return "", err
	}
	var reverted struct {
		Thread threadData `json:"thread"`
	}
	err = c.Call(ctx, "thread/revert", map[string]string{"threadId": t.ID(), "beforeTurnId": turns[target].ID()}, &reverted)
	if MethodMissing(err) {
		err = c.Call(ctx, "thread/rollback", struct {
			ThreadID string `json:"threadId"`
			NumTurns int    `json:"numTurns"`
		}{t.ID(), len(turns) - target}, &reverted)
	}
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	if current, ok := c.threads[t.ID()]; ok && current.plan != nil {
		current.plan.stop()
		current.plan = nil
		current.revision++
		c.threads[t.ID()] = current
	}
	c.mu.Unlock()
	if p := reverted.Thread.Path; p != "" {
		if reverted.Thread.ID != t.ID() || codexrewrite.RolloutID(p) != t.ID() {
			return "", rewindError("rewind_failed", "Codex rewound the conversation and returned an unexpected history segment.")
		}
		deadline := time.Now().Add(3 * time.Second)
		for {
			if _, whole := codexhistory.ReadSessionMeta(p, transcript.OpenRollout); whole {
				break
			}
			if time.Now().After(deadline) {
				return "", rewindError("rewind_failed", "Codex rewound the conversation. Its new history segment is still synchronizing.")
			}
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(20 * time.Millisecond):
			}
		}
		c.mu.Lock()
		current := c.threads[t.ID()]
		current.path = p
		current.revision++
		c.threads[t.ID()] = current
		c.mu.Unlock()
	}
	// Read back the native result before publishing success. A concurrent native input must never be hidden locally.
	n.history.Invalidate(c.spec.Home)
	remaining, err := ReadTurns(ctx, codexresume.CallerFunc(c.Call), t.ID())
	if err != nil {
		return "", rewindError("rewind_failed", "Codex rewound the conversation. Could not verify its current history: %v", err)
	}
	if len(remaining) != target {
		return "", rewindError("rewind_failed", "Codex history changed during rewind. Reload the conversation.")
	}
	for i := range remaining {
		if remaining[i].ID() != turns[i].ID() {
			return "", rewindError("rewind_failed", "Codex history changed during rewind. Reload the conversation.")
		}
	}
	f, err = history.Materialize(id)
	if err != nil {
		return "", rewindError("rewind_failed", "Codex rewound the conversation. Its display is still synchronizing: %v", err)
	}
	if err := history.Refresh(id, f); err != nil {
		return "", rewindError("rewind_failed", "Codex rewound the conversation. Its display is still synchronizing: %v", err)
	}
	c.mu.Lock()
	current := c.threads[t.ID()]
	current.partial, current.failure, current.failureKind = "", "", ""
	current.buffer = nil
	current.revision++
	c.threads[t.ID()] = current
	c.mu.Unlock()
	n.updates.Delta(id, "", "")
	n.Notify()
	return prompt, nil
}
