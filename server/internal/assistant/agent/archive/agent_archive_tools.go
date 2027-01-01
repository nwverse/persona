package archive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/nativearchive"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The assistant archiving coding agents' sessions when the user asks (agent_archive, agent_unarchive): the same
// manager-owned, reversible archive the apps use (Set, agent_archives.go), and with close the apps'
// "Archive and close" (ArchiveAndClose, agent_archive_close.go). Nothing is ever deleted.
//
// Archiving/restoring is reversible and needs no confirmation (like conversation_archive). Closing the agent goes
// through custody.Release(close): callers on the target's custody chain (dispatching conversation, Space lead,
// ancestor, main conversation) close directly with no phone card, and so do most outside it (custodyReleaseClose); a
// busy agent is refused before any card. The reply states what the tool did (native archive) and whether it closed.

func (s *Owner) Tool(ctx context.Context, h ToolHost, machine, self string, args json.RawMessage, archived bool) (string, error) {
	var a struct {
		Machine   string `json:"machine"`
		SessionID string `json:"session_id"`
		Close     bool   `json:"close"`
		Force     bool   `json:"force"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %v", err)
	}
	action := custody.ActionArchive()
	if archived && a.Force {
		action = custody.ActionForceClose()
	} else if archived && a.Close {
		action = custody.ActionClose()
	}
	am, c, err := h.FindAgentFor(ctx, machine, self, a.Machine, a.SessionID, action)
	if err != nil {
		return "", err
	}
	if c.Assistant {
		return "", fmt.Errorf("that is a Persona conversation, not a coding agent: use conversation_archive / conversation_unarchive")
	}
	if a.Force && !archived {
		return "", fmt.Errorf("force is only for archiving a confirmation-blocked Agent")
	}
	who := fmt.Sprintf("%s on %s (session %s)", textfmt.AgentLabel(c), am.Name, c.SessionID)
	switch {
	case !archived:
		if !c.Archived {
			return fmt.Sprintf("%s is not archived: it is in the Agents list already. Nothing changed.", who), nil
		}
		uctx := idleclose.WithArchiveSource(ctx, &proto.ArchiveSource{
			Kind:      proto.ArchiveSourceAssistant,
			Action:    proto.ArchiveActionUnarchive,
			Tool:      "agent_unarchive",
			SessionID: proto.ArchiveSessionID(self),
		})
		if _, err := s.Set(uctx, am.ID, c.SessionID, false); err != nil {
			return "", ToolError(who, err)
		}
		h.Logf("agent_unarchive %s on %s (from %s)", textfmt.Short(c.SessionID), am.ID, textfmt.Short(self))
		return fmt.Sprintf("Restored %s to the Agents list. Nothing was reopened on the computer; a message to it (agent_send) resumes it.%s",
			who, nativearchive.Words(s.native.Awaited(ctx, am.ID, archiveread.SessionIDOf(c)))), nil
	case a.Force:
		_, declined, err := h.Release(ctx, machine, self, am, c, custody.ReleaseForceClose(), args)
		if err != nil {
			return "", err
		}
		if declined != "" {
			return declined, nil
		}
		return fmt.Sprintf("Archived and closed %s. Pending confirmations were rejected or cancelled; nothing was approved. Its transcript was kept; agent_unarchive restores the session.", who), nil
	case a.Close:
		return s.archiveAndCloseTool(ctx, h, machine, self, am, c, who, args)
	case c.Archived:
		if self != "" {
			h.DismissAgentSendReplyTarget(self, todobook.SessionRef{MachineID: am.ID, SessionID: c.SessionID}, time.Now())
		}
		return fmt.Sprintf("%s was archived already. Nothing changed.%s", who, nativearchive.Words(s.native.View(am.ID, archiveread.SessionIDOf(c)))), nil
	}
	actx := idleclose.WithArchiveSource(ctx, &proto.ArchiveSource{
		Kind:      proto.ArchiveSourceAssistant,
		Action:    proto.ArchiveActionArchive,
		Tool:      "agent_archive",
		SessionID: proto.ArchiveSessionID(self),
	})
	if _, err := s.Set(actx, am.ID, c.SessionID, true); err != nil {
		return "", ToolError(who, err)
	}
	if self != "" {
		h.DismissAgentSendReplyTarget(self, todobook.SessionRef{MachineID: am.ID, SessionID: c.SessionID}, time.Now())
	}
	h.Logf("agent_archive %s on %s (from %s)", textfmt.Short(c.SessionID), am.ID, textfmt.Short(self))
	still := ""
	if c.Status != proto.StatusOffline {
		still = " Its agent was not closed: it is still open on the computer (agent_archive with close closes it; outside your custody chain the user may be asked on the phone first)."
	}
	return fmt.Sprintf("Archived %s: it left the Agents list and is under Archived in the app; nothing was deleted, and agent_unarchive "+
		"brings it back. New activity in it brings it back by itself.%s%s", who, still,
		nativearchive.Words(s.native.Awaited(ctx, am.ID, archiveread.SessionIDOf(c)))), nil
}

// archiveAndCloseTool translates agent_archive with close into custody.Release(close): custody ancestors, the space
// lead, and main close directly without a card; callers outside the chain too, unless custodyReleaseClose asks first.
func (s *Owner) archiveAndCloseTool(ctx context.Context, h ToolHost, machine, self string, am assistantwire.Device, c proto.Session, who string, args json.RawMessage) (string, error) {
	res, declined, err := h.Release(ctx, machine, self, am, c, custody.ReleaseClose(), args)
	if err != nil {
		return "", err
	}
	if declined != "" {
		return declined, nil
	}

	l := h.Lang(ctx)
	native := nativearchive.Words(s.native.Awaited(ctx, am.ID, archiveread.SessionIDOf(c)))
	switch res.outcome {
	case CloseClosed:
		return fmt.Sprintf("Archived %s and closed its agent on the computer (close: closed): its tab and process are gone, its transcript "+
			"stays, and a message to it resumes it. agent_unarchive brings it back to the list.%s", who, native), nil
	case CloseNotRunning:
		return fmt.Sprintf("Archived %s. It was not running on the computer, so there was nothing to close (close: not_running).%s", who, native), nil
	}
	why := i18n.T(l, res.reasonKey)
	if res.detail != "" {
		why += " (" + textfmt.Clip(textfmt.OneLine(res.detail), 200) + ")"
	}
	return fmt.Sprintf("Archived %s, but its agent is still open on the computer (close: %s): %s. Tell the user so: they can close it on "+
		"the computer, or restore it with agent_unarchive.%s", who, res.outcome, why, native), nil
}

// ToolError is a refused or failed archive in the assistant's words: nothing changed, and why.
func ToolError(who string, err error) error {
	var refusal *agentArchiveError
	if !errors.As(err, &refusal) {
		return fmt.Errorf("the archive of %s could not be saved, nothing changed: %w", who, err)
	}
	if refusal.code != "agent_busy" {
		return refusal.err
	}
	return fmt.Errorf("refused: %s. Nothing changed. %s", who, i18n.Localize(refusal.err, i18n.En))
}
