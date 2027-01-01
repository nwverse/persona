package organize

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Merging rows by hand (#6480, docs/assistant/inbox.md "Merge rows"). The grouping model sometimes splits one matter into
// several rows; the user picks them in Select and merges them. The newest row survives and stands for all of them:
//
//   - the others become its members: hidden from every list (`merged_into`), not open as far as triage, the AI twin and
//     the counts go (InboxItem.open is false for them), but still collected into by their own source, so the survivor
//     reads them: a new message in a member's thread reopens the survivor with it (followMerged, after each round);
//   - the survivor lists its members (`merged_from`: id, source, title; a reply picks one of them), takes the highest tier,
//     the members' counts, and their chain entries by time, headed by "Merged from N rows";
//   - Undo gives the members their rows back (a message that came meanwhile stays in the row it came into).
//
// The survivor keeps its own processing conversation; a member's conversation stays with the member, its entries in the
// chain. A link or push naming a member opens the survivor (GET /api/v1/inbox/{id}).

const mergeMax = 20 // rows one merge takes

type skip struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type mergeReply struct {
	// Item is the merged row as listed now; Members are the ids that went into it (gone from the list).
	Item    record.InboxItem `json:"item"`
	Members []string         `json:"members"`
	Skipped []skip           `json:"skipped"`
	// Undo is the request body of POST /api/v1/inbox/merge/undo.
	Undo struct {
		ID string `json:"id"`
	} `json:"undo"`
}

// Merge joins the targets: the ones gone, a member already, done, or changed since the list are skipped; fewer
// than two left merges nothing (ErrMergeNone).
func (s *Organizer) Merge(ctx context.Context, targets []ledger.MergeTarget, now time.Time) (mergeReply, error) {
	out := mergeReply{Members: []string{}, Skipped: []skip{}}
	visCfg, allowed, extVis := inboxcontext.BulkVisibility(ctx)
	if !extVis {
		fullCfg, configErr := s.host.FreshConfig(ctx)
		if configErr != nil {
			return out, configErr
		}
		visCfg = fullCfg.Visibility
	}
	res, err := s.book.MergeBatch(ctx, targets, visCfg, allowed, extVis, now)
	for _, sk := range res.Skipped() {
		out.Skipped = append(out.Skipped, skip{ID: sk.ID(), Reason: sk.Reason()})
	}
	if err != nil {
		switch {
		case errors.Is(err, ledger.ErrMergeNone):
			return out, ErrMergeNone
		case errors.Is(err, ledger.ErrMergeFailed):
			return out, errMergeFailed
		default:
			return out, err
		}
	}
	out.Item = res.Item()
	out.Members = res.Members()
	out.Undo.ID = res.UndoID()
	ctx = context.WithoutCancel(ctx)
	s.host.Launch(func() { assist.RewriteMergedTitle(ctx, s.book, s.host, res.UndoID()) })
	return out, nil
}

var (
	ErrMergeNone   = i18n.ErrEnglish("inbox-errors.merge_none")
	errMergeFailed = i18n.ErrEnglish("inbox-errors.merge_failed")
)

func (s *Organizer) unmerge(ctx context.Context, id string, now time.Time) ([]record.InboxItem, error) {
	changed, err := s.book.UnmergeBatch(ctx, id, now)
	if err != nil {
		return nil, err
	}
	return changed, nil
}

func (s *Organizer) registerMerges(handle func(string, http.HandlerFunc), errBulkTooMany error) {
	handle("POST /api/v1/inbox/merge", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxMerge(s.gate, w, r,
			func(w http.ResponseWriter, r *http.Request) ([]inboxview.MergeItemTarget, bool) {
				return inboxview.DecodeMergeRequest(w, r, mergeMax, errBulkTooMany)
			},
			func(ctx context.Context, raw []inboxview.MergeItemTarget) (mergeReply, error) {
				items := make([]ledger.MergeTarget, len(raw))
				for i, t := range raw {
					items[i] = ledger.NewMergeTarget(t.ID(), t.Version())
				}
				return s.Merge(ctx, items, time.Now())
			},
			func(err error) bool { return err == ErrMergeNone })
	})
	handle("POST /api/v1/inbox/merge/undo", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxUnmerge(s.gate, w, r,
			func(w http.ResponseWriter, r *http.Request) (string, bool) {
				return inboxview.DecodeUnmergeRequest(w, r, ledger.ErrNoItem)
			},
			func(_ context.Context, id string, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) bool {
				return s.book.ItemMembersAllowed(id, visCfg, allowed)
			},
			func(ctx context.Context, id string) ([]record.InboxItem, error) {
				return s.unmerge(ctx, id, time.Now())
			})
	})
	handle("GET /api/v1/inbox/groups", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxGroups(s.gate, w, r, inboxview.ParseGroupQuery,
			func(
				q inboxview.GroupQuery, now time.Time,
				visCfg *assistantwire.InboxVisibilityConfig, providerAllowed map[string]bool,
			) assistantwire.InboxExternalGroupsReply {
				return assistantwire.InboxExternalGroupsReply{
					AsOf: now, Groups: s.book.ExternalGroups(q, now, visCfg, providerAllowed),
				}
			})
	})
}
