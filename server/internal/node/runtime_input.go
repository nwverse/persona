package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// Reports are private to the runtime wire. They never extend the hub's session row
// or let a runtime choose a card ID, tool name, field flags or answer destination.
func runtimeInputReports(raw json.RawMessage) map[runtimewire.InputKey]runtimeowner.InputReport {
	var snapshot struct {
		Sessions []struct {
			ID      string          `json:"session_id"`
			Status  string          `json:"status"`
			Deleted json.RawMessage `json:"deleted"`
			Waits   json.RawMessage `json:"waiting_inputs"`
			Binding json.RawMessage `json:"input_binding"`
		} `json:"sessions"`
	}
	if json.Unmarshal(raw, &snapshot) != nil {
		return nil
	}
	seen := map[string]bool{}
	var reports map[runtimewire.InputKey]runtimeowner.InputReport
	for _, row := range snapshot.Sessions {
		// normalizeRuntimeRows keeps the first row per ID and maps interrupted to unknown.
		if seen[row.ID] {
			continue
		}
		seen[row.ID] = true
		if row.Status == proto.StatusInterrupted || row.Status == proto.StatusOffline || row.Status == "deleted" || row.Status == "archived" || string(row.Deleted) == "true" || len(row.Waits) == 0 {
			continue
		}
		var proof string
		if json.Unmarshal(row.Binding, &proof) != nil || proof == "" {
			continue
		}
		var waits []json.RawMessage
		if json.Unmarshal(row.Waits, &waits) != nil {
			continue
		}
		for _, rawWait := range waits {
			var w runtimeowner.InputReport
			if json.Unmarshal(rawWait, &w) != nil || !w.Valid() {
				continue
			}
			w = w.WithBinding(proof).MarkMaskedIfNeeded()
			if reports == nil {
				reports = make(map[runtimewire.InputKey]runtimeowner.InputReport)
			}
			key := runtimewire.InputKey{Session: row.ID, Task: w.Task()}
			if _, duplicate := reports[key]; duplicate {
				reports[key] = runtimeowner.InputReport{}
				continue
			}
			reports[key] = w
		}
	}
	return reports
}

// Keep the same card on repeated snapshots, including a prompt the owner has
// declined. Replacement, disappearance or reconnection invalidates old answers.

func (n *Node) runtimeInputAnswer(ctx context.Context, session, id string, r proto.Resolution) error {
	if r.Cancel {
		return fmt.Errorf("a command's prompt cannot be closed without an answer")
	}
	// A new owner must never receive the previous runtime's line.
	h, w, err := n.runtimes.ClaimInput(session, id)
	if err != nil {
		return err
	}
	ended := false
	retryOn := 0
	defer func() {
		n.runtimes.SettleInput(w, ended, retryOn)
	}()
	if n.Blocked(session, w.Card().Cwd) {
		return termflow.ChangedInputPrompt()
	}
	if r.Dismiss || r.Allow == nil || !*r.Allow {
		ended = true
		return nil
	}
	line := r.Values[proto.CommandInputField]
	if problem := proto.CommandInputLineProblem(line); problem != "" {
		return sessionexec.Refusal(codeCommandInputLine, i18n.T(i18n.Default, "command-input.line_"+problem), map[string]any{"problem": problem})
	}
	ctx, cancel := context.WithTimeout(ctx, agyInputSendWait)
	defer cancel()
	var result struct {
		Typed bool `json:"typed"`
	}
	err = h.Peer().Call(ctx, "session.input", map[string]string{"session_id": session, "task": w.Task(), "wait_id": w.Wait(), "line": line}, &result)
	if err == nil && result.Typed {
		ended = true
		return nil
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		// Only forward known codes: even the driver's error message may quote the line.
		switch re.Code {
		case screen.PromptChanged:
			ended = true
			return termflow.ChangedInputPrompt()
		case codeCommandInputRefused:
			return sessionexec.Refusal(re.Code, i18n.T(i18n.Default, "command-input.refused_plain"), nil)
		case codeCommandInputUnreachable:
			return sessionexec.Refusal(re.Code, i18n.T(i18n.Default, "command-input.unreachable"), nil)
		case codeCommandInputLine:
			return sessionexec.Refusal(re.Code, i18n.T(i18n.Default, "command-input.line_control"), nil)
		}
	}
	if errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) || errors.Is(err, rpc.ErrSuspended) {
		return sessionexec.Refusal(codeCommandInputUnreachable, i18n.T(i18n.Default, "command-input.unreachable"), nil)
	}
	retryOn = h.Serial()
	return &rpc.Error{Code: codeCommandInputUnconfirmed, Message: i18n.T(i18n.Default, "command-input.unconfirmed"), Data: json.RawMessage(`{"delivered":"unknown"}`)}
}
