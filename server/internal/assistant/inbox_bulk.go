package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// inboxBulkMax caps Add to to-dos (an item makes a to-do); filing is bounded by its body's size (inboxreconcile, #31188).
const inboxBulkMax = 1000

// Why an item of a bulk request was left as it was.
const bulkSkipMissing = "missing" // no such item (forgotten, or never there)

type inboxBulkTarget struct {
	ID string `json:"id"`
	// Version is the item's `version` as listed; empty skips the check (the item as it is now).
	Version string `json:"version,omitempty"`
}

type inboxBulkSkip struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type inboxBulkResult struct {
	// Changed are the items this request moved (done or back), as listed now: "Undo" sends these back.
	Changed []record.InboxItem `json:"changed"`
	// Unchanged were already in the state asked for (a retried request, another device): nothing written.
	Unchanged []string        `json:"unchanged"`
	Skipped   []inboxBulkSkip `json:"skipped"`
	// Failed are the ids whose requested state could not be written or confirmed while another filing is pending.
	// The client keeps them in the list and can retry. Additive: older clients see no changed entry for those ids.
	Failed []string `json:"failed"`
}

// Bulk actions (POST /api/v1/inbox/bulk).
const (
	bulkDone    = "done"
	bulkDismiss = "dismiss"
	bulkReopen  = "reopen" // Move back / Undo
	bulkTodo    = "todo"
	bulkTask    = "task"
)

// These are the task bridge's request and reply types. Convert them only at
// the bridge, which also embeds the filing fields in its to-do response.
func (s *Service) setInboxBulk(ctx context.Context, action string, targets []inboxBulkTarget, filter *inboxreconcile.BulkFilter,
	asOf, now time.Time) inboxBulkResult {
	return s.setInboxBulkTodos(ctx, action, targets, filter, asOf, now, nil)
}

// setInboxBulkTodos is setInboxBulk; for bulkTodo, todoOf maps each item to the to-do made from it (the chain links it).
func (s *Service) setInboxBulkTodos(ctx context.Context, action string, targets []inboxBulkTarget, filter *inboxreconcile.BulkFilter,
	asOf, now time.Time, todoOf map[string]string, undoArchive ...map[string]string) inboxBulkResult {
	lt := make([]ledger.BulkTarget, len(targets))
	for i, t := range targets {
		lt[i] = ledger.NewBulkTarget(t.ID, t.Version)
	}
	res := s.inboxOrganizer().Apply(ctx, action, lt, filter, asOf, now, todoOf, undoArchive...)
	out := inboxBulkResult{Changed: res.Changed, Unchanged: res.Unchanged, Failed: res.Failed, Skipped: make([]inboxBulkSkip, len(res.Skipped))}
	for i, sk := range res.Skipped {
		out.Skipped[i] = inboxBulkSkip{ID: sk.ID, Reason: sk.Reason}
	}
	return out
}

var errBulkTooMany = i18n.ErrEnglish("inbox-errors.bulk_limit")

func appendMissingSkips(dst *[]inboxBulkSkip, ids []string, order map[string]int) {
	for _, id := range ids {
		*dst = append(*dst, inboxBulkSkip{ID: id, Reason: bulkSkipMissing})
	}
	inboxcontext.OrderSkips(*dst, func(s inboxBulkSkip) string { return s.ID }, order)
}

func toBulkTargets(in []inboxreconcile.BulkTarget) []inboxBulkTarget {
	out := make([]inboxBulkTarget, len(in))
	for i, t := range in {
		out[i] = inboxBulkTarget{ID: t.ID(), Version: t.Version()}
	}
	return out
}

// InboxTaskSources is the Inbox book side of the Task Kernel's manual commands.
func (s *Service) InboxTaskSources(ctx context.Context, ids []assistantwire.ExternalInboxItemID) ([]taskapp.InboxSource, error) {
	if err := s.inboxReady(ctx); err != nil {
		return nil, taskapp.ErrInboxUnavailable
	}
	s.inboxOrganizer().Restore(ctx, inboxTaskIDs(ids))
	items := make([]taskapp.InboxSource, 0, len(ids))
	for _, id := range ids {
		if it, ok := s.inbox.ItemCopy(string(id)); ok && !it.VisibilityExcluded {
			s.inbox.sources.BackfillExternalPath(&it)
			event := source.Update(&it)
			event.Title = clipRunesTo(strings.TrimSpace(it.Title), 200)
			event.Summary = strings.TrimSpace(firstNonEmpty(it.Summary, it.Preview))
			event.Path = slices.Clone(event.Path)
			version := assistantwire.TaskInboxVersion(record.VersionOf(&it))
			items = append(items, taskapp.NewInboxSource(event, version, it.Source, it.EntityContext()))
		}
	}
	return items, nil
}

func inboxTaskIDs(ids []assistantwire.ExternalInboxItemID) []string {
	return inboxreconcile.InboxTaskIDs(ids)
}

// FileTaskInbox uses Inbox's regular filing and rollback path, with an exact archive credential for Undo.
func (s *Service) FileTaskInbox(ctx context.Context, task assistantwire.TaskID, items []assistantwire.TaskInboxArchive, undo bool) assistantwire.TaskInboxFiling {
	rawTargets, related, archives := inboxreconcile.PrepareTaskFiling(task, items)
	targets := toBulkTargets(rawTargets)
	action, stamps := bulkTask, []map[string]string(nil)
	if undo {
		action, stamps = bulkReopen, []map[string]string{archives}
		if s.inboxReady(ctx) != nil {
			return inboxreconcile.FailedTaskFiling(items)
		}
	}
	res := s.setInboxBulkTodos(ctx, action, targets, nil, time.Time{}, time.Now(), related, stamps...)
	skipped, changed := make([]string, len(res.Skipped)), make([]string, len(res.Changed))
	for i, e := range res.Skipped {
		skipped[i] = e.ID
	}
	for i, it := range res.Changed {
		changed[i] = it.ID
	}
	out := inboxreconcile.MapTaskFiling(res.Failed, skipped, changed)
	if !undo {
		u := assistantwire.TaskInboxUndo{}
		for _, t := range targets {
			if slices.Contains(res.Failed, t.ID) {
				continue
			}
			if id := s.inbox.TaskArchiveID(t.ID, t.Version, string(task)); id != "" {
				u.Items = append(u.Items, assistantwire.TaskInboxArchive{
					TaskInboxSelection: assistantwire.TaskInboxSelection{ID: assistantwire.ExternalInboxItemID(t.ID), Version: assistantwire.TaskInboxVersion(t.Version)},
					ArchiveID:          assistantwire.TaskInboxArchiveID(id)})
			}
		}
		if len(u.Items) > 0 {
			out.Undo = &u
		}
	}
	return out
}

// SyncInboxTaskLink reconciles in-memory Inbox pointers and triggers a list delta refresh after a task link write.
func (s *Service) SyncInboxTaskLink(ctx context.Context, item assistantwire.ExternalInboxItemID, clearTask, setTask assistantwire.TaskID) {
	if s.inboxReady(ctx) != nil {
		return
	}
	w, notify := s.inboxLinks().Rebind(string(item), string(clearTask), string(setTask), time.Now())
	if w != nil {
		s.inbox.SaveWrites(ctx, []*ledger.Write{w}, "its task link update")
	} else if len(notify) > 0 {
		s.inboxChanged(ctx, notify)
	}
	// A manual binding can match an older unforwarded event whose PR/task link did
	// not exist when its collection round ran. Run the idempotent forward pass now
	// instead of waiting for the next inbox collection (#26188). The forward ledger
	// makes the extra pass safe; a clear only removes a binding and needs no forward.
	if setTask != "" && s.inboxTodoForwardOn(ctx) {
		s.forwardInboxSoon(ctx)
	}
}

func (s *Service) inboxReconcileTools(ctx context.Context, machine, session string) []proto.Tool {
	start, identified, pending := s.startingToolCatalog(ctx, machine, session)
	if machine == "" || session == "" || pending && (!identified || start.Origin() == conversationhistory.OriginInbox) || s.isPageRoutineConversation(ctx, machine, session) || s.isGuest(ctx, machine, session) || s.inboxAccess().IsModelCall(ctx, machine, session, "") {
		return nil
	}
	return localizedMCPTools(toolsNamed([]string{inboxreconcile.ToolName}), s.toolLanguage(ctx))
}

func (s *Service) inboxReadAllowed(ctx context.Context, machine, session string, assistant bool) bool {
	if machine == "" || s.isGuest(ctx, machine, session) || s.isPageRoutineConversation(ctx, machine, session) {
		return false
	}
	if assistant {
		return session != ""
	}
	return !slices.ContainsFunc(s.hello(ctx).Assistant.WorkMachines, func(work string) bool { return s.sameMachine(machine, work) })
}

func (s *Service) inboxReadTools(ctx context.Context, machine, session string, assistant bool) []proto.Tool {
	if !s.inboxReadAllowed(ctx, machine, session, assistant) {
		return nil
	}
	return localizedMCPTools(toolsNamed(inboxreconcile.ReadToolNames), s.toolLanguage(ctx))
}

func (s *Service) toolInboxReconcile(ctx context.Context, args json.RawMessage) (string, error) {
	return inboxreconcile.Run(ctx, inboxReconcileHost{s}, args)
}

type inboxReconcileHost struct{ s *Service }

func (h inboxReconcileHost) Prepare(ctx context.Context) error {
	c, _ := ctx.Value(toolCallerKey{}).(toolCaller)
	if c.conversation == "" || isOutwardReader(ctx) || h.s.isPageRoutineConversation(ctx, c.machine, c.conversation) {
		return errors.New("inbox_reconcile is only available in the owner's own assistant conversations")
	}
	if _, guest, err := h.s.guestOf(ctx, c.machine, c.conversation); err != nil || guest {
		return errors.New("inbox_reconcile is only available in the owner's own assistant conversations")
	}
	return h.s.inboxReady(ctx)
}

func (h inboxReconcileHost) Apply(ctx context.Context, req inboxreconcile.ParsedRequest, detail string, now time.Time) (assistantwire.InboxReconcileResult, error) {
	fullCfg, err := h.s.inboxConfigFresh(ctx)
	if err != nil {
		return assistantwire.InboxReconcileResult{}, err
	}
	b, id, undo := &h.s.inbox, string(req.ItemID()), req.Action() == assistantwire.InboxReconcileUndo
	if undo {
		h.s.inboxOrganizer().Restore(ctx, []string{id})
	}
	stage := b.ReconcileStage(req, fullCfg.Visibility, !undo && h.s.inboxReconcileOverrideOn(ctx), detail, now)
	if w := stage.Write(); w != nil {
		if b.SaveWrites(ctx, []*ledger.Write{w}, "its inbox reconciliation")[id] {
			return assistantwire.InboxReconcileResult{}, ledger.ErrNotPersisted
		}
		if stage.Tell() {
			h.s.tellSoon(ctx, stage.Ref())
		}
	}
	return stage.Result(req)
}
