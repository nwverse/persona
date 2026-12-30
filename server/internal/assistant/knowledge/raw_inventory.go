package knowledge

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type originalReader interface {
	conversationReader
	OriginalCurrent(string, kbwire.OriginalConversation) bool
	OriginalConversations(context.Context, string) map[string]kbwire.OriginalConversation
}
type originalPublisher interface {
	PublishRawRoster(kbwire.EventConsumer, map[string]func() bool)
}

func excludedProject(opt kbwire.RawSourceOptions, project string) bool {
	return project != "" && slices.ContainsFunc(strings.Split(opt.Excluded, ","), func(p string) bool { return strings.TrimSpace(p) == project })
}

func originalOrder(rows map[string]kbwire.OriginalConversation) []string {
	ids := slices.Sorted(maps.Keys(rows))
	slices.SortStableFunc(ids, func(a, b string) int { return rows[b].Updated.Compare(rows[a].Updated) })
	return ids
}

// The roster is built away from recall. Publish a complete replacement, never
// an additive cache: disappearing or re-bound sources lose their read grant.
func (c *Component) originalInventory(ctx context.Context, e *kb.Engine, consumer kbwire.EventConsumer, r originalReader, opt kbwire.RawSourceOptions) map[string]kbwire.OriginalConversation {
	rows := r.OriginalConversations(ctx, "")
	refs := map[string]func() bool{}
	projects := map[string]bool{}
	for id, b := range rows {
		allowed, known := projects[b.Project]
		if !known {
			allowed = !excludedProject(opt, b.Project) && e.Store.ConversationProjectAllowed(b.Project) && (b.Project == "" || !e.ArchiveHidden(kb.KindProject, b.Project))
			projects[b.Project] = allowed
		}
		if !allowed {
			delete(rows, id)
			continue
		}
		key := conversationKey(consumer, b.Project, id)
		if value, ok := c.rawCaughtUp.Load(key); ok && value == originalGrant(opt, b.Since) {
			refs[ext.ExperimentalConversationSource(b.Project, id)] = func() bool { return r.OriginalCurrent(id, b) }
		}
	}
	if ctx.Err() != nil {
		rows = nil
		refs = nil
	}
	c.rawInventory.Store(consumer, rows)
	if p, ok := c.memoryRetainer.(originalPublisher); ok {
		p.PublishRawRoster(consumer, refs)
	}
	return rows
}

type originalReadGrant struct {
	Start  string
	Since  time.Time
	Purges uint64
}

func originalGrant(opt kbwire.RawSourceOptions, since time.Time) originalReadGrant {
	return originalReadGrant{opt.Start, since.UTC(), memorypurge.Revision()}
}

// The initial pass stages a price for each readable historical session.
// The queue survives short round deadlines. A restart re-estimates unsent
// work using durable per-session receipts and the original activation time.
type originalSweep struct {
	consumer kbwire.EventConsumer
	options  kbwire.RawSourceOptions
	enabled  time.Time
	queue    []string
	visited  map[string]time.Time
	count    int
	cents    int64
	preview  bool
}

func (c *Component) originalRound(ctx context.Context, e *kb.Engine, r originalReader, w conversationWriter, consumer kbwire.EventConsumer, opt kbwire.RawSourceOptions) {
	rows := c.originalInventory(ctx, e, consumer, r, opt)
	if len(rows) == 0 {
		return
	}
	scan := c.rawScan
	if scan == nil || scan.consumer != consumer || scan.options != opt {
		scan = &originalSweep{consumer: consumer, options: opt, preview: true}
		st := memorypurge.StoreOf(c.host.Store())
		if st == nil {
			return
		}
		raw, err := st.UpdateSetting(ctx, "kb.retain.raw.activation."+string(consumer), func(old json.RawMessage) (json.RawMessage, error) {
			if len(old) > 0 {
				return old, nil
			}
			return json.Marshal(time.Now().UTC())
		})
		if err != nil || json.Unmarshal(raw, &scan.enabled) != nil || scan.enabled.IsZero() {
			return
		}
		c.rawScan = scan
	}
	if len(scan.queue) == 0 {
		scan.visited = map[string]time.Time{}
	}
	// Re-sort the outstanding tail on each tick. A changed or newly
	// discovered conversation gets its turn before older history.
	scan.queue = scan.queue[:0]
	for _, id := range originalOrder(rows) {
		if at, ok := scan.visited[id]; !ok || rows[id].Updated.After(at) {
			scan.queue = append(scan.queue, id)
		}
	}
	until := time.Now().Add(40 * time.Second)
	for len(scan.queue) > 0 {
		if ctx.Err() != nil || time.Now().After(until) || c.rawOptions(consumer) != opt {
			return
		}
		id := scan.queue[0]
		scan.queue = scan.queue[1:]
		b := rows[id]
		scan.visited[id] = b.Updated
		key := conversationKey(consumer, b.Project, id)
		if last, ok := c.rawChecked.Load(key); ok && last == b && !b.Updated.IsZero() {
			if grant, ok := c.rawCaughtUp.Load(key); ok && grant == originalGrant(opt, b.Since) {
				continue
			}
		}
		round, cancel := context.WithTimeout(ctx, memoryRetainRoundTimeout)
		work, err := memorypurge.CaptureWork(round, c.host.Store())
		if err == nil {
			err = c.rawConversation(work, e, r, w, consumer, id, b.Project, b.Machine, b.Since, opt, func() {})
		}
		cancel()
		if err != nil && err != errRetainBackoff {
			c.host.Logf("kb: original conversation pending; will retry")
		}
	}
	if scan.preview {
		c.host.Logf("kb: original conversation estimate: %d documents, %d US cents at %d cents/MiB; unreadable and active sessions excluded", scan.count, scan.cents, opt.Rate)
		scan.preview = false
	}
}
