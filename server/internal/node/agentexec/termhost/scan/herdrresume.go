package scan

import (
	"context"
	"iter"
	"maps"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	herdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/reclaim"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
)

// ResumeHerdrAgent returns HERDR_AGENT for a shell that takes VAR=val cmd; Windows and PowerShell panes emit none.
func ResumeHerdrAgent(kind string) string {
	if !classic.TakesAssign(herdr.PaneShell()) {
		return ""
	}
	return classic.HerdrAgentName(kind)
}

// NoteAgyConversationMode records the companion row the pane's session still needs (herdr.AgyCompanion).
func NoteAgyConversationMode(state *record.Store, paneSessionID, conversation, mode string) {
	st, _ := ResumeState(state, paneSessionID)
	if id, ok := herdr.AgyCompanion(st, conversation, mode, func(id string) bool { _, known := ResumeState(state, id); return known }); ok {
		state.StartAgyCompanion(id, st.Launcher, st.Cwd, st.Model, st.ModelEffort, mode, st.StartedAt)
	}
}

// ResumeState is what session id's record says of its resume; known is false without one.
func ResumeState(state *record.Store, id string) (view herdr.BackfillState, known bool) {
	if state == nil {
		return herdr.BackfillState{}, false
	}
	st, ok := state.Get(id)
	if !ok {
		return herdr.BackfillState{}, false
	}
	return herdr.BackfillState{
		PersonaTab: st.PersonaTab(), Pane: st.Pane(), Launcher: st.Launcher(), Model: st.Model(),
		ModelEffort: st.ModelEffort(), AppMode: st.AppMode(), AppModeExplicit: st.AppModeExplicit(), AppModeValid: modelpool.ValidateModeEffort(st.AppMode(), "") == nil,
		DispatchReadonly: st.DispatchReadonly(), Visitor: st.Visitor(), SkipLiveReplies: st.SkipLiveReplies(), PlanThen: st.PlanThen(), ConfigDir: st.ConfigDir(),
		Cwd: st.Cwd(), TaskInstructionFile: st.TaskInstructionFile(), TaskInstructions: st.TaskInstructions(),
		TaskInstructionChannel: st.TaskInstructionChannel(), MCPPolicy: st.MCPPolicy(), StartedAt: st.StartedAt(),
	}, true
}

// ClaimResumes reads the running agents against their records and claims what a backfill has to do. n.mu keeps the pane
// bindings as they are read until the claim is made.
func (n Browser) ClaimResumes(agents []host.Agent, launches *herdr.LaunchBook, conversation func(string, string) string) *herdr.BackfillPlan {
	conversations := map[string]string{}
	for _, a := range agents {
		if id, ok := herdr.ResumeSession(a, ""); ok && herdr.RestoreOf(a.Agent).ByConversation() {
			conversations[a.PaneID] = conversation(id, a.PaneID)
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	v := n.panes.View()
	tabs := map[string]string{}
	layout, _ := v.LayoutOf(host.Herdr)
	for p := range layout.Panes() {
		tabs[p.PaneID] = p.Tokens[reclaim.TabToken]
	}
	var rows []herdr.ResumeRow
	for _, a := range agents {
		if id, ok := herdr.ResumeSession(a, v.Session(a.PaneID)); ok {
			st, known := ResumeState(n.state, id)
			_, pendingID := n.terminals.Pending(a.PaneID)
			rows = append(rows, herdr.NewResumeRow(a, id, conversations[a.PaneID], st, known).WithTab(tabs[a.PaneID], pendingID))
		}
	}
	return launches.Claim(rows)
}

// Backfill restores tab marks before reporting commands. The caller resolves
// launcher settings for the remaining CLI-specific rows.
func Backfill(ctx context.Context, plan *herdr.BackfillPlan, launches *herdr.LaunchBook, state *record.Store, tabs reclaim.Flow, h *classic.Host, logf func(string, ...any)) iter.Seq2[string, herdr.Launch] {
	return func(yield func(string, herdr.Launch) bool) {
		marked := maps.Collect(plan.Tabs())
		for pane, id := range plan.Tabs() {
			tabs.RestoreTab(ctx, h, pane, id)
		}
		for _, pane := range plan.Moved() {
			if spec, ok := launches.Of(pane); ok {
				logf("herdr resume: %s (%s) is on a new herdr server: its resume command again", pane, spec.ID)
				if st, _ := ResumeState(state, spec.ID); marked[pane] == "" && st.PersonaTab && st.Pane == pane {
					tabs.RestoreTab(ctx, h, pane, spec.ID)
				}
				if !yield(pane, spec) {
					return
				}
			}
		}
		for _, pane := range plan.Changed() {
			if spec, ok := launches.Of(pane); ok {
				if !yield(pane, spec) {
					return
				}
			}
		}
	}
}
