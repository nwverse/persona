package sessioncache

import (
	"net/url"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

// ItemsRead keeps the legacy RPC's number parsing separate from the cache key.
// In particular an absent cursor must stay absent on the wire.
type ItemsRead = itemsRead

type itemsRead struct {
	Params                      map[string]any
	UserInputs                  bool
	Query                       Query
	strict, latest, lazy, older bool
}

func itemNumber(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func PlanItems(sid string, q url.Values) ItemsRead {
	params := map[string]any{"session_id": sid}
	if q.Get("include_before_clear") == "1" {
		params["include_before_clear"] = true
	}
	strict := q.Get("strict") == "1"
	if strict {
		params["strict_read"] = true
	}
	userInputs := q.Get("user_inputs") == "1"
	if userInputs { // the index carries positions and bounded excerpts
		for _, key := range [...]string{"user_inputs", "meta_only", "highlights"} {
			if q.Get(key) == "1" {
				params[key] = true
			}
		}
		if q.Get("highlights") == "1" && q.Get("include_events") == "1" {
			params["include_events"] = true
		}
	}
	// An omitted or empty paging parameter differs from sequence zero on older runtimes.
	for _, k := range []string{"before_seq", "limit", "turns"} {
		if userInputs && k == "before_seq" {
			continue // the public index spans the conversation independently of page cursors
		}
		if v := q.Get(k); v != "" {
			params[k] = itemNumber(v)
		}
	}
	ApplyItemsRPCParams(params, q)
	if classes := q.Get("fold_classes"); classes != "" {
		params["fold_classes"] = classes
	}
	if q.Has("through_seq") { // opening a fold: its lines, from_seq through through_seq
		params["from_seq"], params["through_seq"] = itemNumber(q.Get("from_seq")), itemNumber(q.Get("through_seq"))
	}

	before, through := itemNumber(q.Get("before_seq")), itemNumber(q.Get("through_seq"))
	return ItemsRead{Params: params, UserInputs: userInputs, Query: QueryFrom(q), strict: strict, latest: before == 0 && through == 0, older: before > 0 || through > 0, lazy: q.Get("lazy_images") == "1"}
}

func (r ItemsRead) CompleteIndex(index proto.UserInputIndex) bool {
	return index.Inputs != nil && index.Total == len(index.Inputs)
}

func (r ItemsRead) Remote(page Page, cached Answer) (Answer, bool) {
	if page.Stale() {
		cached = AnswerStale
	}
	return cached, !r.strict || page.StrictRead()
}

func (r ItemsRead) Inline(page Page) (note, hasNewer bool) {
	return !r.strict && !page.Stale(), page.MoreAfter() || page.More() || r.older
}

func (r ItemsRead) Latest() bool                       { return r.latest }
func (r ItemsRead) Bind(page Page, readOnly bool) bool { return r.latest && !readOnly && !page.Stale() }
func (r ItemsRead) Project(page *Page) {
	if r.lazy {
		page.SetItems(proto.WithoutImageData(page.Items()))
	}
}

type ListRead struct{ history, paged bool }

func (r ListRead) History() bool { return r.history }
func (r ListRead) Paged() bool   { return r.paged }

// PlanList preserves the precedence of the historical window over cursor paging and lookups.
func PlanList(q url.Values) (ListRead, error) {
	history, err := HistoryModeValues(q["include_inactive"])
	if err != nil || history {
		return ListRead{history: history}, err
	}
	return ListRead{paged: q.Has("session_id") || sessionlist.Enabled(q)}, nil
}

func LegacyAllowed(mid, manager string, owner func(string) string) bool {
	return manager == "" || mid == "" || owner(mid) == manager
}

func (s LegacyListScope) Includes(mid, owner string) bool {
	return (s.machineID == "" || s.machineID == mid) && (s.extensionManager == "" || owner == s.extensionManager) && (s.named == "" || owner == s.named)
}
