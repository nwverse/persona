package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	inboxworkbench "github.com/nwverse/persona/server/internal/assistant/inbox/workbench"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// workbenchHost supplies fresh visibility and the task projections to inbox/workbench.
type workbenchHost struct {
	platform.Base
	s *Service
}

func (h workbenchHost) FreshConfig(ctx context.Context) (assistantwire.InboxConfig, error) {
	return h.s.inboxConfigFresh(ctx)
}
func (h workbenchHost) Providers(cfg *assistantwire.InboxVisibilityConfig) map[string]bool {
	return h.s.inboxAccess().Providers(cfg)
}
func (h workbenchHost) Language(ctx context.Context) i18n.Lang { return h.s.botLang(ctx) }
func (h workbenchHost) TodoLinkReader() func(context.Context, []string) ([]db.InboxTodoLink, error) {
	return h.s.inboxTodoLinkReader()
}
func (h workbenchHost) TodoSummaries(ctx context.Context, ids, backlinks map[string]bool) (inboxview.TaskBatch, error) {
	return h.s.inboxTodoSummaries(ctx, ids, backlinks)
}

var _ inboxworkbench.Host = workbenchHost{}

// workbenchInbox returns the open non-noise Inbox in workbench order and, when projectLimit != 0, single-batch projects
// read-time task status lines for the first projectLimit eligible items (<0: all).
func (s *Service) workbenchInbox(ctx context.Context, lang i18n.Lang, projectLimit int) []assistantwire.WorkbenchItem {
	if !s.inbox.Loaded() && s.inboxDB() != nil {
		if err := s.inboxReady(ctx); err != nil {
			s.logf("inbox: workbench load: %v", err)
			return nil
		}
	}
	return inboxworkbench.New(s.inbox.Book, workbenchHost{Base: s, s: s}).Project(ctx, lang, projectLimit, s.inboxList(true))
}

// workbenchItem is the item a card's button names, as listed, while it is open or done within ledger.KeepDone (the list
// carries only the newest of those, inbox_list_done.go, so it is looked up by id rather than in a list).
func (s *Service) workbenchItem(id string) (record.InboxItem, bool) {
	return s.inbox.SnapshotListed(id, time.Now())
}

// draftWorkbenchReply is the Inbox action exposed through the registered Lark host. Generation, the test hook,
// and the reload stay together so the rendered text cannot borrow a replacement suggestion's version.
func (s *Service) draftWorkbenchReply(ctx context.Context, id, instruction string, expectedVersion int, strictVersion bool) (assistantwire.WorkbenchItem, string, error) {
	publishedVersion := 0
	text, err := s.draftReplyVersionMode(ctx, id, instruction, expectedVersion, strictVersion, &publishedVersion)
	if hook := s.inbox.workbenchDraftHook; hook != nil {
		hook()
	}
	live, liveOK := s.workbenchItem(id)
	cardItem, err := inboxworkbench.DraftCard(live, liveOK, text, publishedVersion, err)
	return cardItem, text, err
}
