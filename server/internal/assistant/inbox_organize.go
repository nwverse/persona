package assistant

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/organize"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

func (s *Service) inboxOrganizer() *organize.Organizer { return s.inbox.organizer }

// organizerHost binds the Inbox to the current task readers and service facilities.
type organizerHost struct{ s *Service }

var _ organize.Host = organizerHost{}

func (h organizerHost) Store() Store                    { return h.s.store() }
func (h organizerHost) Logf(format string, args ...any) { h.s.logf(format, args...) }
func (h organizerHost) Resume(ctx context.Context)      { h.s.handInbox(ctx) }
func (h organizerHost) SyncHandoff(ctx context.Context) { h.s.syncInboxMainHandoff(ctx) }

func (h organizerHost) LinkReader() func(context.Context, []string) ([]db.InboxTodoLink, error) {
	return h.s.inboxTodoLinkReader()
}

func (h organizerHost) TaskSummaries(ctx context.Context, ids, backlinks map[string]bool) (inboxview.TaskBatch, error) {
	return h.s.inboxTodoSummaries(ctx, ids, backlinks)
}

func (h organizerHost) Up(w http.ResponseWriter, r *http.Request) bool { return h.s.inboxUp(w, r) }
func (h organizerHost) Ready(ctx context.Context) error                { return h.s.inboxReady(ctx) }
func (h organizerHost) FreshConfig(ctx context.Context) (assistantwire.InboxConfig, error) {
	return h.s.inboxConfigFresh(ctx)
}
func (h organizerHost) ScopeSource() modapi.InboxScopeSource {
	source, _ := h.s.ext.(modapi.InboxScopeSource)
	return source
}
func (h organizerHost) Collect(ctx context.Context, in assistantwire.InboxCollectRequest) error {
	return h.s.appCall(ctx, AppInbox, assistantwire.InboxCollect, in, nil)
}
func (h organizerHost) Listing(all bool) ledger.Listing { return inboxListing(all) }
func (h organizerHost) Triage() assist.TriageStatus     { return h.s.inboxTriage() }
func (h organizerHost) AllowParent(ctx context.Context, w http.ResponseWriter, id string) bool {
	return h.s.todosReadable(ctx, w) && h.s.extensionTodoAllowed(ctx, w, id, nil, nil)
}
func (h organizerHost) HiddenParent(ctx context.Context, id string) bool {
	_ = h.s.ensureTodosLoaded(ctx)
	return h.s.todosHidden(ctx, []string{id}, nil)[id]
}
func (h organizerHost) ReconcileStarts(ctx context.Context) { reconcileInboxAutoStarts(ctx, h.s) }

func (h organizerHost) Quarantine(ctx context.Context, cfg *assistantwire.InboxVisibilityConfig) {
	h.s.inboxAccess().Quarantine(ctx, cfg)
}
func (h organizerHost) MayRead(ctx context.Context, id string) (bool, error) {
	return h.s.inboxAccess().IDAllowed(ctx, id)
}
func (h organizerHost) Hello(ctx context.Context) assistantwire.Hello { return h.s.hello(ctx) }
func (h organizerHost) Ask(ctx context.Context, purpose, system, input string, out any) error {
	return h.s.inboxModelJSON(ctx, purpose, system, input, 0, out)
}
func (h organizerHost) Disabled(ctx context.Context, purpose string) bool {
	return h.s.models().PurposeDisabled(ctx, purpose)
}
func (h organizerHost) Launch(run func()) { h.s.inbox.arranging.Go(run) }

func (h organizerHost) Archived(ctx context.Context, id string) {
	settleInboxSpawnedTodos(ctx, h.s, id, inboxcontext.TriggerArchived)
}
func (h organizerHost) Providers(cfg *assistantwire.InboxVisibilityConfig) map[string]bool {
	return h.s.inboxAccess().Providers(cfg)
}
func (h organizerHost) PrivateItem(ctx context.Context, id string, cfg *assistantwire.InboxVisibilityConfig) bool {
	return h.s.inboxAccess().ItemIDExcluded(ctx, id, cfg, true)
}
func (h organizerHost) PrivateSession(ctx context.Context, machine, sid string) bool {
	return h.s.inboxAccess().SessionBlocked(ctx, machine, sid, true)
}
