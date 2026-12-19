// Live resume-mode tracking and the agy companion-mode mirror. These are the
// execution-domain halves of the node's followClaudeResumeMode and
// noteAgyConversationMode. The Node keeps the session-state store and supplies
// the conditional mode write and companion-row construction through FollowDeps.
// Faithful move; the launch-map scan, arbitration and background report are
// unchanged.

package herdr

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/secgate"
)

// FollowDeps extends ResumeDeps with the persisted-mode and state seams the
// mode-follow path needs.
type FollowDeps interface {
	ResumeDeps

	IsDispatchReadonly(id string) bool
	// UpdateClaudeStoredMode applies the conditional AppMode/AppModeExplicit
	// write to the persisted session state. The node owns the full record, so
	// the core never round-trips it through a DTO.
	UpdateClaudeStoredMode(id, storedMode string)
	// StateView reads one persisted session state.
	StateView(id string) (BackfillState, bool)
	// PutAgyCompanion writes the agy-<conversation> companion row.
	PutAgyCompanion(convID string, st BackfillState, mode string)
}

// FollowClaudeResumeMode keeps the resume command of a Claude Persona started
// in an explicit mode on the mode it runs in now. pick distinguishes the
// owner's pick (always honored) from a hook-reported mode (only when the
// launch already carried a mode).
func FollowClaudeResumeMode(d FollowDeps, id, mode string, pick bool) {
	if mode == "" || !ValidID(id) || d.ValidModes(mode, "") != nil {
		return
	}
	readonly := d.IsDispatchReadonly(id)
	mode = secgate.ClaudeStartMode(mode, readonly)
	storedMode := secgate.StoredClaudeMode(mode, readonly)
	d.LockNode()
	pane := ""
	var spec Launch
	for p, cur := range d.Launches() {
		if cur.ID == id && (cur.Agent == "" || cur.Agent == "claude") {
			pane, spec = p, cur
			break
		}
	}
	if pane == "" || spec.Mode == mode || (spec.Mode == "" && !pick) {
		d.UnlockNode()
		return
	}
	spec.Mode = mode
	d.Launches()[pane] = spec
	d.UnlockNode()
	d.UpdateClaudeStoredMode(id, storedMode)
	h, ok := d.HerdrPaneReporter(pane)
	if !ok {
		return
	}
	d.WaitAdd(1)
	go func() {
		defer d.WaitDone()
		ReportResume(d, context.Background(), h, pane, spec)
	}()
}

// NoteAgyConversationMode mirrors a Persona-started agy pane's permission mode
// to its verified companion row (agy-<conversation>) so continuing through the
// companion keeps the same mode.
func NoteAgyConversationMode(d FollowDeps, paneSessionID, conversation, mode string) {
	if conversation == "" || mode == "" {
		return
	}
	st, ok := d.StateView(paneSessionID)
	if !ok || st.Launcher == "" || st.AppMode == "" {
		return
	}
	convID := AgyAgent + "-" + conversation
	if _, exists := d.StateView(convID); exists {
		return
	}
	d.PutAgyCompanion(convID, st, mode)
}
