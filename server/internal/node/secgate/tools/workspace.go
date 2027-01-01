package tools

import (
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/prompts"
)

// SetWorkspace retains only the current shared rules. A full preparation
// replaces the previous set even when the last extension was removed.
func (p *Preparations) SetWorkspace(cwd, baseline, excerpts string) {
	key := PrepareDir(cwd)
	p.mu.Lock()
	defer p.mu.Unlock()
	if v, ok := p.dirs[key]; ok {
		v.workspace = ""
		if baseline != "" {
			v.workspace = prompts.RenderWorkspaceUpdate(baseline, excerpts)
		}
		p.dirs[key] = v
	}
}

// WorkspaceSnapshot sends the current set as one section to conversations
// whose opening cannot change until compaction. DeliveryBlock suppresses
// identical sections and commits only after successful delivery. No role
// instructions, pinned descriptions or user-editable SPACE.md enter it.
func (p *Preparations) WorkspaceSnapshot(st record.View, requested bool, snapshot string) string {
	if !requested || snapshot == "" || st.Visitor() || st.Guest() != nil || st.GuestKind() != "" ||
		st.GuestRoomID() != "" || st.SessionProfile() != "" || !st.Opening().Frozen() {
		return snapshot
	}
	if v, ok := p.lookup(st.Cwd()); ok && v.workspace != "" {
		return snapshot + "\n" + v.workspace
	}
	return snapshot
}
