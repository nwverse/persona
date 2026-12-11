package uiplacementshttp

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestPublicRecommendationProjectsWebSecondaryPages(t *testing.T) {
	store := &platformtest.MemStore{}
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, nil, nil)
	state := response[assistantwire.UIPlacementState](t,
		uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath, "example-hub", "full", nil), http.StatusOK)

	if digest := publicRecommendation().Digest; digest == "" || digest != state.Recommendation.Digest {
		t.Fatalf("rebuilding the recommendation changed the digest from %q to %q", state.Recommendation.Digest, digest)
	}

	for _, tc := range []struct {
		region assistantwire.UIPlacementRegionID
		want   string
		phone  string
	}{
		{"core/agents.directory-actions", `
			core/agents.directory-search=pinned core/agents.directory-filters=pinned core/agents.directory-grouping=pinned
			core/agents.directory-sort=pinned core/agents.directory-style=more core/agents.directory-new-agent=pinned
			core/agents.directory-new-terminal=more core/agents.directory-shell=more
			core/agents.directory-terminal-history=pinned core/agents.directory-new-in-group=pinned
			core/agents.directory-group-actions=more`, `
			core/agents.directory-search=pinned core/agents.directory-filters=pinned core/agents.directory-grouping=pinned
			core/agents.directory-sort=pinned core/agents.directory-style=more core/agents.directory-new-agent=more
			core/agents.directory-new-terminal=more core/agents.directory-shell=more
			core/agents.directory-terminal-history=pinned core/agents.directory-new-in-group=pinned
			core/agents.directory-group-actions=more`},
		{"core/agents.row-menu", `
			core/agents.row-seen=more core/agents.row-attach=more core/agents.row-open-spatial=more
			core/agents.row-open-split=more core/agents.row-pin=more core/agents.row-rename=more core/agents.row-mute=more
			core/agents.row-hand-off=more core/agents.row-link-todo=more core/agents.row-unlink-todo=more
			core/agents.row-move-direction=more core/agents.row-copy-folder=more core/agents.row-copy-resume=more
			core/agents.row-archive=more core/agents.row-close=more core/agents.row-delete=more`, ""},
		{"core/agents.worktree-actions", `
			core/agents.worktree-open=more core/agents.worktree-new-agent=more core/agents.worktree-new-child=more
			core/agents.worktree-rename=more core/agents.worktree-copy-name=more core/agents.worktree-copy-path=more
			core/agents.worktree-parent=more core/agents.worktree-close=more core/agents.worktree-delete=more
			core/agents.worktree-close-space=more`, ""},
		{"core/agents.history-actions", `
			core/agents.history-filter=pinned core/agents.history-resume=pinned core/agents.history-refresh=pinned
			core/agents.history-restore=pinned core/agents.history-compare-runs=more`, ""},
		{"core/agents.workspace-board-toolbar", `
			core/agents.board-select=pinned core/agents.board-move=more core/agents.board-pin=more core/agents.board-rename=more
			core/agents.board-reorder=more`, ""},
		{"core/files.browser-toolbar", `
			core/files.tree=more core/files.hidden-files=more core/files.new-folder=more core/files.new-text=more
			core/files.upload=pinned core/files.open=more core/files.download=more core/files.rename=more core/files.move=more
			core/files.copy-to=more core/files.copy-path=pinned core/files.delete=more`, ""},
		{"core/files.workspace-tabs", `
			core/files.workspace-browser=pinned core/files.workspace-git=pinned core/files.workspace-changes=pinned
			core/files.workspace-review=pinned core/files.git-refresh=pinned core/files.git-history=pinned
			core/files.diff-scope=pinned core/files.diff-view=pinned core/files.review-commit=pinned
			core/files.worktree-menu=more`, ""},
		{"core/files.preview-toolbar", `
			core/files.view-mode=pinned core/files.edit=pinned core/files.review-comments=pinned core/files.publish-review=more
			core/files.preview-reload=more core/files.preview-history=more core/files.preview-port=pinned
			core/files.archive-entry-download=pinned core/files.archive-filter=pinned`, ""},
		{"core/terminal.history-and-pane-actions", `
			core/terminal.new=pinned core/terminal.history=pinned core/terminal.rename-tab=more core/terminal.close-tab=more
			core/terminal.shortcuts=pinned core/terminal.wrap=more core/terminal.files=more core/terminal.settings=more
			core/terminal.reconnect=more core/terminal.pane-actions=more`, ""},
		{"core/inbox.detail-toolbar", `
			core/inbox.link-task=pinned core/inbox.create-todo=pinned core/inbox.open-source=more core/inbox.hand-off=more
			core/inbox.detail-status=pinned core/inbox.reply-quote=pinned`, `
			core/inbox.link-task=more core/inbox.create-todo=more core/inbox.open-source=more core/inbox.hand-off=more
			core/inbox.detail-status=pinned core/inbox.reply-quote=pinned`},
		{"core/inbox.list-toolbar", `
			core/inbox.filters=pinned core/inbox.search=pinned core/inbox.folders=pinned core/inbox.source-scopes=pinned
			core/inbox.history=pinned core/inbox.history-refresh=pinned core/inbox.selection-actions=pinned`, ""},
		{"core/overview.header", "core/overview.follow-all=pinned", ""},
		{"core/tasks.board-toolbar", "core/tasks.board-find=pinned core/tasks.open-detail=pinned", ""},
		{"core/tasks.detail-toolbar", `
			core/tasks.done-check=more core/tasks.quiet=more core/tasks.refresh=more core/tasks.delete=more
			core/tasks.open-deliverables=pinned core/tasks.handoff=pinned core/tasks.watch-info=pinned`, ""},
		{"core/schedules.automation-toolbar", `
			core/schedules.new-routine=pinned core/schedules.run-routine=more core/schedules.skip-next=more
			core/schedules.edit-routine=more core/schedules.delete-routine=more core/schedules.remove-watch=pinned
			core/schedules.refresh-subscriptions=pinned core/schedules.filter-sources=pinned`, ""},
		{"core/devices.actions", `
			core/devices.view-mode=pinned core/devices.load-definition=pinned core/devices.add-computer=pinned
			core/devices.copy-setup=pinned core/devices.share-setup=pinned core/devices.connection-details=pinned
			core/devices.paired-devices=pinned`, ""},
		{"core/projects.spaces-actions", `
			core/projects.space-history=pinned core/projects.space-new-chat=pinned core/projects.space-refresh=pinned
			core/projects.space-pin=more core/projects.space-mute=more core/projects.space-edit-readme=more
			core/projects.space-archive=more core/projects.space-link-todo=pinned core/projects.space-unlink-todo=more`, ""},
		{"core/messages.workspace-toolbar", `
			core/messages.pin=pinned core/messages.refresh=pinned core/messages.new-collaboration=pinned
			core/messages.settings=pinned core/messages.collaboration-mentions=pinned
			core/messages.collaboration-quarantine=pinned`, ""},
		{"core/web-and-document-preview.toolbar", "core/web-and-document-preview.copy-link=more core/web-and-document-preview.open-tab=pinned", ""},
	} {
		t.Run(tc.region.String(), func(t *testing.T) {
			// A shared bucket serves Web regular. Only Web compact can inherit the phone menu defaults.
			want := strings.Fields(tc.want)
			phone := want
			if tc.phone != "" {
				phone = strings.Fields(tc.phone)
			}
			for _, projection := range []struct {
				scope assistantwire.UIPlacementScope
				want  []string
			}{
				{"regular", want}, {"compact", want}, {"web:compact", phone},
			} {
				got := placementsOn(state.Effective, projection.scope, tc.region, "web")
				if !slices.Equal(got, projection.want) {
					t.Errorf("%s placements = %v, want %v", projection.scope, got, projection.want)
				}
			}
			for _, bucket := range state.Effective {
				if bucket.RegionID != tc.region {
					continue
				}
				for _, entry := range bucket.Entries {
					if entry.Binding == nil || !slices.Equal(entry.Binding.Hosts, []string{"web"}) {
						t.Errorf("%s %s binding = %+v, want Web only", bucket.Scope, entry.ID, entry.Binding)
					}
				}
			}
		})
	}
}
