package organize

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/bulkretry"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Filing many items (or bringing them back) in one request: Clean up all over what the list shows, Mark all as seen / Clear all on
// a section, and their Undo (docs/assistant/inbox.md"Clean up all"). Done stays in Persona, as for one item: Feishu, the mail
// servers and the connectors are not told.

type bulkResult struct {
	// Changed are the items this request moved (done or back), as listed now: "Undo" sends these back.
	Changed []record.InboxItem `json:"changed"`
	// Unchanged were already in the state asked for (a retried request, another device): nothing written.
	Unchanged []string `json:"unchanged"`
	Skipped   []skip   `json:"skipped"`
	// Failed are the ids whose requested state could not be written or confirmed while another filing is pending.
	// The client keeps them in the list and can retry. Additive: older clients see no changed entry for those ids.
	Failed []string `json:"failed"`
}

// Apply files or reopens rows for the user, the task bridge and handoffs.
// Restore before staging. Only reconcile tasks for rows that the ledger settled.
func (s *Organizer) Apply(ctx context.Context, action string, targets []ledger.BulkTarget,
	filter *inboxreconcile.BulkFilter, asOf, now time.Time, todoOf map[string]string, undoArchive ...map[string]string) bulkResult {
	if action == ledger.BulkReopen {
		ids := make([]string, len(targets))
		for i, t := range targets {
			ids[i] = t.ID()
		}
		s.Restore(ctx, ids)
	}
	params := ledger.NewBulkParams(action, targets, now).WithTodoOf(todoOf)
	if filter != nil {
		visCfg, allowed, extVis := inboxcontext.BulkVisibility(ctx)
		params = params.WithFilter(filter, asOf).WithVisibility(visCfg, allowed, extVis)
	}
	if len(undoArchive) > 0 {
		params = params.WithArchive(undoArchive[0])
	}
	res := s.book.BulkApply(ctx, params)
	out := bulkResult{Changed: []record.InboxItem{}, Unchanged: []string{}, Skipped: []skip{}, Failed: []string{}}
	for _, it := range res.Changed() {
		out.Changed = append(out.Changed, it)
	}
	out.Unchanged = append(out.Unchanged, res.Unchanged()...)
	for _, sk := range res.Skipped() {
		out.Skipped = append(out.Skipped, skip{ID: sk.ID(), Reason: sk.Reason()})
	}
	out.Failed = append(out.Failed, res.Failed()...)
	for _, id := range res.SettledIDs() {
		s.host.Archived(ctx, id)
	}
	return out
}

func (s *Organizer) file(ctx context.Context, action string, raw []inboxreconcile.BulkTarget,
	filter *inboxreconcile.BulkFilter, asOf, now time.Time) bulkResult {
	targets := make([]ledger.BulkTarget, len(raw))
	for i, t := range raw {
		targets[i] = ledger.NewBulkTarget(t.ID(), t.Version())
	}
	return s.Apply(ctx, action, targets, filter, asOf, now, nil)
}

// bulkReply is POST /api/v1/inbox/bulk's answer: the result, the changed ids, and the request that undoes it.
type bulkReply struct {
	Action string `json:"action"`
	bulkResult
	IDs  []string  `json:"ids"`
	Undo *bulkUndo `json:"undo,omitempty"`
}

type bulkUndo struct {
	Action string   `json:"action"`
	IDs    []string `json:"ids"`
}

func appendMissingSkips(dst *[]skip, ids []string, order map[string]int) {
	for _, id := range ids {
		*dst = append(*dst, skip{ID: id, Reason: ledger.BulkSkipMissing})
	}
	inboxcontext.OrderSkips(*dst, func(s skip) string { return s.ID }, order)
}

func (s *Organizer) registerBulk(handle func(string, http.HandlerFunc), limit int) {
	handle("POST /api/v1/inbox/done", inboxreconcile.DoneHandler(s.host.Up, func(
		w http.ResponseWriter, r *http.Request, raw []inboxreconcile.BulkTarget, done bool, now time.Time,
	) {
		inboxcontext.ServeBulk(s.gate, w, r, false, raw,
			inboxreconcile.BulkTarget.ID,
			func(ctx context.Context, kept []inboxreconcile.BulkTarget) (bulkResult, error) {
				action := ledger.BulkReopen
				if done {
					action = ledger.BulkDone
				}
				return s.file(ctx, action, kept, nil, time.Time{}, now), nil
			}, func(out *bulkResult, hidden []string, ord map[string]int) {
				appendMissingSkips(&out.Skipped, hidden, ord)
			})
	}))
	handle("POST /api/v1/inbox/bulk", inboxreconcile.BulkHandler(s.host.Up, func(
		w http.ResponseWriter, r *http.Request, action string, raw []inboxreconcile.BulkTarget,
		rf *inboxreconcile.BulkFilter, asOf, now time.Time,
	) {
		if action == "retry" {
			ctx := r.Context()
			cfg, err := s.host.FreshConfig(ctx)
			if err != nil {
				apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, s.unavailable)
				return
			}
			rules := ledger.NewRetryRules(cfg.ReplyPolicy, cfg.Visibility, s.host.Providers(cfg.Visibility), cfg.Agent.Enabled)
			bulkretry.Serve(w, ctx, s.book, raw, rf, asOf, limit, rules,
				func(id string) bool { return s.host.PrivateItem(ctx, id, cfg.Visibility) },
				s.host.PrivateSession, s.host.Resume)
			return
		}
		inboxcontext.ServeBulk(s.gate, w, r, rf != nil, raw,
			inboxreconcile.BulkTarget.ID,
			func(ctx context.Context, kept []inboxreconcile.BulkTarget) (bulkReply, error) {
				res := s.file(ctx, action, kept, rf, asOf, now)
				ids, undoAction, undoIDs := inboxcontext.BuildBulkReply(action, ledger.BulkReopen, res.Changed, func(it record.InboxItem) string { return it.ID })
				out := bulkReply{Action: action, bulkResult: res, IDs: ids}
				if undoAction != "" {
					out.Undo = &bulkUndo{Action: undoAction, IDs: undoIDs}
				}
				return out, nil
			}, func(out *bulkReply, hidden []string, ord map[string]int) {
				appendMissingSkips(&out.Skipped, hidden, ord)
			})
	}))
}
