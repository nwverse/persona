package codexdaemon

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// SubmitAnswer reserves the chat through the final writer check and submission.
// The caller waits for the receipt only after releasing the chat.
func (n *Registry) SubmitAnswer(ctx context.Context, session string, src Source, msg string, canWait, allowNative bool, recheck func() error) error {
	return n.app.InOrder(ctx, src.Desktop(), func(chat codexdesktop.Order) error {
		// A follower start on a running turn may deliver twice. Only steer a pinned
		// live owner. Otherwise the manager retains the first answer until idle.
		var owner *Remote
		var turn string
		if allowNative {
			if c, t, err := n.Owner(session); err == nil && c.Connected() && t.Parent() == "" {
				owner = c
				turn, _ = c.SendNowTurn(ctx, t)
			}
		}
		if chat.Waiting() || chat.JustStarted() || chat.Working() && turn == "" {
			if !canWait {
				return codexdesktop.Refusal("codex_busy", "Codex is still working. Wait for this turn to finish, then answer again.")
			}
			if chat.Waiting() {
				return codexask.AnswerWaiting("Another delivery is using this Agent.", "delivery_busy")
			}
			return codexask.AnswerWaiting("Waiting for the current Codex turn.", "working")
		}
		// A local answer may have changed the card while this submission waited.
		if err := recheck(); err != nil {
			return err
		}
		c, t, err := n.Owner(session)
		if err != nil && !errors.Is(err, ErrNoOwner) || c != nil && t.Parent() != "" || turn != "" && c != owner {
			return codexask.AnswerWaiting("The writer changed.", "protocol_unavailable")
		}
		type textInput struct {
			Type     string     `json:"type"`
			Text     string     `json:"text"`
			Elements []struct{} `json:"text_elements"`
		}
		params := struct {
			ThreadID       string      `json:"threadId"`
			ClientID       string      `json:"clientUserMessageId"`
			Input          []textInput `json:"input"`
			ExpectedTurnID string      `json:"expectedTurnId,omitempty"`
		}{ThreadID: src.thread, ClientID: sessionexec.SendTrace(ctx), Input: []textInput{{"text", msg, []struct{}{}}}}
		method := "turn/steer"
		switch {
		case turn != "":
			params.ExpectedTurnID = turn
		case c != nil && allowNative:
			if c != owner {
				return codexask.AnswerWaiting("The writer changed.", "protocol_unavailable")
			}
			if t.Status() != proto.StatusIdle && t.Status() != proto.StatusDone {
				return codexask.AnswerWaiting("Waiting for the current Codex turn.", "working")
			}
			// Start on this same, verified idle owner. General chat sending may
			// switch to a follower or enqueue if the owner changes.
			method = "turn/start"
		case !n.desktop.Chat(src) || !codexdesktop.CodexDesktopAvailable(src.home):
			return codexask.AnswerWaiting("No desktop writer is available.", "protocol_unavailable")
		default:
			return chat.Start(ctx, msg)
		}
		if err := owner.Call(ctx, method, params, nil); err != nil {
			var rejected refusedError
			if errors.As(err, &rejected) && (rejected.RPCCode() == -32601 || rejected.RPCCode() == -32602) {
				return codexask.AnswerWaiting("The active Codex turn declined the request.", "protocol_unavailable")
			}
			return sessionexec.Uncertain(err)
		}
		return nil
	})
}
