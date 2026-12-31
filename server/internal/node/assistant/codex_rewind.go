package assistant

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexresume"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/usagezst"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Headless Codex Assistant conversation rewind (#18238).
//
// Codex Assistant sessions run `codex app-server` (one thread per conversation). Rewinding calls
// `thread/revert` (falling back to `thread/rollback` on -32601) with conversation-only semantics, verifies
// the remaining turn list via readback, and refreshes the rollout transcript so truncated turns disappear.
// TRAE CLI (`traex`) and other unsupported launchers stay refused (`capabilities.rewind = false`).

// CodexRewindIO owns profile access, process startup and the indexes that
// back session lists. Native mutation and readback stay together here.
type CodexRewindIO interface {
	Transcript(string) (*transcript.File, error)
	VerifyCodexProfile(context.Context, *Process) error
	ResumeCodexForRewind(context.Context, string, string, record.View, modelswitch.Execution) (*Process, error)
	TrackRevertedRollout(string, string)
	ResetRewindContext(id string, clearWarm bool)
	RefreshRevertedThread(string) string
}

type rewindThread struct {
	Thread struct {
		ID     string
		Path   string
		Status codexdaemon.RemoteThreadStatus
	}
}

type codexRewindTurn struct {
	ID     string            `json:"id"`
	Status string            `json:"status"`
	Items  codexresume.Items `json:"items"`
}

func codexTurns(rows []codexRewindTurn) (turns []codexresume.Turn) {
	for _, r := range rows {
		turns = append(turns, codexresume.NewTurn(r.ID, r.Status, r.Items.UserTexts()))
	}
	return turns
}

func codexMethodMissing(err error) bool {
	var native *nodekit.CodexError
	return errors.As(err, &native) && native.Code == -32601
}

func (o RewindRequest) Codex(ctx context.Context, id string, p *Process, rows *record.Store, io CodexRewindIO) (map[string]any, error) {
	if p != nil && p.Alive() {
		if err := io.VerifyCodexProfile(ctx, p); err != nil {
			return nil, rewindError(rewindFailed, "%v", err)
		}
		if _, idle, rewinds := p.RewindThread(); !rewinds {
			return nil, UnsupportedRewind()
		} else if !idle {
			return nil, rewindError(rewindBusy, "Wait for Codex to become idle before rewinding.")
		}
	}

	resolved := o
	targetItemID := strings.TrimSpace(o.targetItemID)
	if f, err := io.Transcript(id); err == nil {
		if _, _, rerr := f.RefreshSpan(); rerr == nil {
			if o.expectedHistory != "" {
				if cur := f.End().History; cur != "" && cur != o.expectedHistory {
					return nil, rewindError(rewindMismatch, "The conversation changed before rewinding. Reload and try again.")
				}
			}
			if targetItemID != "" {
				prompt, occ, after, itemID, rerr := codexresume.ResolveItem(f, targetItemID)
				if rerr != nil {
					return nil, rerr
				}
				resolved.prompt = prompt
				resolved.occurrence = occ
				resolved.promptsAfter = &after
				targetItemID = itemID
			}
		} else if targetItemID != "" && strings.TrimSpace(o.prompt) == "" {
			return nil, rewindError(rewindFailed, "Could not read the Codex conversation history: %v", rerr)
		}
	} else if targetItemID != "" && strings.TrimSpace(o.prompt) == "" {
		return nil, rewindError(rewindNothing, "There is no message to rewind to.")
	}

	rctx, cancel := context.WithTimeout(ctx, rewindTotalLimit)
	defer cancel()

	// Resume an idle-reaped Codex assistant process on demand so offline/at-rest threads can still be rewound.
	if p == nil || !p.Alive() {
		st, _ := rows.Get(id)
		launcher := cmp.Or(st.Launcher(), "codex")
		execution := modelswitch.Execution{
			Source:                  st.ModelSource(),
			Model:                   st.Model(),
			Effort:                  st.ModelEffort(),
			UseEffort:               st.ModelFingerprint() != "",
			Fingerprint:             st.ModelFingerprint(),
			IsMain:                  st.IsMain(),
			MainCompactWindow:       st.MainCompactWindow(),
			ConfigDir:               st.ConfigDir(),
			SupervisionInstructions: st.SupervisionInstructions(),
			SupervisionRole:         st.SupervisionRole(),
			StyleInstructions:       st.StyleInstructions(),
			SystemPrompt:            st.SystemPrompt(),
			Origin:                  st.Origin(),
			OriginKnown:             st.OriginKnown(),
			FollowsSetting:          st.FollowsSetting(),
			PersistedModel:          st.Model() != "",
		}
		if st.Opening().Frozen() {
			execution.FixedInstructions, execution.SupervisionInstructions, execution.SupervisionRole, execution.StyleInstructions, execution.SystemPrompt = st.Opening().Inputs().Parts()
			execution.OpeningFrozen = true
		} else if fixed, ok := ReadPreparedInstructions(st.Cwd(), true); ok {
			execution.FixedInstructions = fixed
		}
		spawned, err := io.ResumeCodexForRewind(rctx, id, launcher, st, execution)
		if err != nil {
			return nil, rewindError(rewindFailed, "Could not resume the Codex assistant to rewind: %v", err)
		}
		p = spawned
	}

	cx, idle, _ := p.RewindThread()
	if !idle {
		return nil, rewindError(rewindBusy, "Wait for Codex to become idle before rewinding.")
	}
	rawID, _ := cx.Thread()
	if rawID == "" {
		return nil, rewindError(rewindFailed, "%v", "cannot resolve the Codex assistant's raw thread ID")
	}

	var state rewindThread
	if err := cx.Call(rctx, "thread/read", map[string]any{"threadId": rawID, "includeTurns": false}, &state); err != nil {
		return nil, rewindError(rewindFailed, "Could not read Codex thread status: %v", err)
	}
	if state.Thread.ID != "" && state.Thread.ID != rawID {
		return nil, rewindError(rewindMismatch, "The Codex conversation changed.")
	}
	if state.Thread.Status.Type() == "active" {
		return nil, rewindError(rewindBusy, "Wait for Codex to become idle before rewinding.")
	}

	turns, err := codexresume.ReadTurns[codexRewindTurn](rctx, codexresume.CallerFunc(cx.Call), rawID, codexMethodMissing)
	if err != nil {
		return nil, rewindError(rewindFailed, "Could not read Codex turns: %v", err)
	}
	if len(turns) == 0 {
		return nil, rewindError(rewindNothing, "There is no message to rewind to.")
	}
	target, prompt, err := codexresume.PlanAssistantTarget(codexTurns(turns), codexresume.NewOptions(resolved.prompt, resolved.occurrence, resolved.promptsAfter))
	if err != nil {
		return nil, err
	}

	var reverted rewindThread
	err = cx.Call(rctx, "thread/revert", map[string]any{"threadId": rawID, "beforeTurnId": turns[target].ID}, &reverted)
	if codexMethodMissing(err) {
		err = cx.Call(rctx, "thread/rollback", map[string]any{"threadId": rawID, "numTurns": len(turns) - target}, &reverted)
	}
	if err != nil {
		return nil, rewindError(rewindFailed, "Codex refused to rewind: %v", err)
	}

	if reverted.Thread.ID != "" && reverted.Thread.ID != rawID {
		return nil, rewindError(rewindFailed, "Codex rewound the conversation and returned an unexpected history segment.")
	}
	if newPath := reverted.Thread.Path; newPath != "" {
		deadline := time.Now().Add(3 * time.Second)
		for {
			if _, whole := codexhistory.ReadSessionMeta(newPath, usagezst.OpenFile); whole {
				break
			}
			if time.Now().After(deadline) {
				return nil, rewindError(rewindFailed, "Codex rewound the conversation. Its new history segment is still synchronizing.")
			}
			select {
			case <-rctx.Done():
				return nil, rctx.Err()
			case <-time.After(20 * time.Millisecond):
			}
		}

		io.TrackRevertedRollout(id, newPath)
	}
	// Verify readback before publishing success.
	remaining, err := codexresume.ReadTurns[codexRewindTurn](rctx, codexresume.CallerFunc(cx.Call), rawID, codexMethodMissing)
	if err != nil {
		return nil, rewindError(rewindFailed, "Codex rewound the conversation. Could not verify its current history: %v", err)
	}
	if len(remaining) != target {
		return nil, rewindError(rewindFailed, "Codex history changed during rewind. Reload the conversation.")
	}
	for i := range remaining {
		if remaining[i].ID != turns[i].ID {
			return nil, rewindError(rewindFailed, "Codex history changed during rewind. Reload the conversation.")
		}
	}

	p.Rewound()
	io.ResetRewindContext(id, false)
	history := io.RefreshRevertedThread(id)
	res := map[string]any{
		"prompt":        prompt,
		"restore":       RestoreConversation,
		"code_restored": false,
		"input_cleared": true,
		"first_message": target == 0,
	}
	if history != "" {
		res["history"] = history
	}
	if targetItemID != "" {
		res["target_item_id"] = targetItemID
	}
	return res, nil
}
