package knowledge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/extmgr/memoryhost"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func originalProjectsAllowed(e *kb.Engine, opt kbwire.RawSourceOptions, projects []string) bool {
	return !slices.ContainsFunc(projects, func(p string) bool {
		return excludedProject(opt, p) || !e.Store.ConversationProjectAllowed(p) || e.ArchiveHidden(kb.KindProject, p)
	})
}

type rawWriter interface {
	PublishRawCoverage(kbwire.EventConsumer, map[string][]string)
	ConversationSources(kbwire.EventConsumer) map[string]string
	RawSourceOptions(kbwire.EventConsumer) kbwire.RawSourceOptions
	receiptPoller
}

func (c *Component) rawOptions(consumer kbwire.EventConsumer) kbwire.RawSourceOptions {
	if w, ok := c.memoryRetainer.(rawWriter); ok {
		return w.RawSourceOptions(consumer)
	}
	return kbwire.RawSourceOptions{}
}

func rawCandidate(ref kbwire.DurableSourceRef) bool {
	kind, _, ok := kb.SummarySourceEntity(string(ref.SourceID))
	return ok && ref.Kind == kbwire.SourceSummary && (kind == kb.KindDoc || kind == kb.KindProject && strings.HasPrefix(string(ref.SourceRevision), "decision-"))
}

// Read the original item only after checking its published revision and
// visibility. The reservation below checks that same revision at dispatch.
func (c *Component) rawMaterial(ctx context.Context, e *kb.Engine, consumer kbwire.EventConsumer, ref kbwire.DurableSourceRef) (*kbwire.RetainMaterial, []string, error) {
	if ref.Kind == kbwire.SourceRemember {
		m, err := c.retainRememberMaterial(ctx, e, consumer, ref, nil)
		return m, nil, err
	}
	if ref.Kind == "" && ref.Day != "" {
		m, err := c.retainChatMaterial(ctx, e, consumer, ref, nil, 0)
		if err != nil || m == nil {
			return nil, nil, err
		}
		chat, ok, err := e.Store.ChatStrict(string(ref.ChatID))
		if err != nil || !ok {
			return nil, nil, err
		}
		return m, chat.Projects, nil
	}
	kind, id, ok := kb.SummarySourceEntity(string(ref.SourceID))
	if !ok || !rawCandidate(ref) || e.ArchiveHidden(kind, id) {
		return nil, nil, nil
	}
	base, status, err := e.Store.ReadSummaryRef(ref)
	if err != nil || status != kbwire.SourceAvailable || len(base.Categories) > 0 || outboundtext.PrivacySignal(base.Context) || outboundtext.PrivacySignal(base.Content) || kb.PrivateProfileLine(base.Content) {
		return nil, nil, err
	}
	allowed, err := c.memoryRetainer.MemoryRetainAllowed(ctx, consumer, []string{})
	if err != nil || !allowed {
		return nil, nil, err
	}
	var projects []string
	var body string
	if kind == kb.KindDoc {
		it, found, err := e.Store.ItemStrict(kind, id)
		if err != nil || !found || kb.IsUserRemember(it) || len(it.SensitiveCategories) > 0 || kb.DocSensitive(kb.SensitivityOfItem(it)) {
			return nil, nil, err
		}
		projects = it.Projects
		if it.DocumentBodyPending() {
			return nil, projects, errRetainBackoff
		}
		if it.MetadataOnly() {
			return nil, nil, nil
		}
		body = it.Content
	} else {
		projects = []string{id}
		base.Project = id
		body, err = e.Store.OwnerDecision(id, ref)
		if err != nil {
			return nil, nil, err
		}
	}
	if !originalProjectsAllowed(e, c.rawOptions(consumer), projects) {
		return nil, nil, nil
	}
	if len(body) > kbwire.RetainContentMost || strings.TrimSpace(body) == "" || !utf8.ValidString(body) || strings.ContainsRune(body, 0) || kb.PrivateProfileLine(body) || outboundtext.PrivacySignal(body) {
		return nil, nil, nil
	}
	base.Content = body
	base.Categories = []string{}
	base.Ref.Digest = fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
	base.Ref.SourceEpoch = "raw-v1:" + ref.SourceEpoch
	return &base, projects, nil
}

// A job references an immutable archive receipt. No text, URL or credentials
// are copied to the checkpoint. Only a completed receipt counts as coverage.
type rawJob struct {
	Historical bool
	Position   kbwire.EventPosition
	Index      int
	Projects   []string
	Cost       int64
	Ticket     *kbwire.RetainSubmitted
	Retry      time.Time
}
type rawPlan struct {
	Pending                    map[string][]string
	Decisions                  map[string]bool
	EnabledAt                  time.Time
	Start, Connector, Excluded string
	Rate                       int64
	Head, Cursor               kbwire.EventPosition
	Jobs                       []rawJob
	Delivered                  map[string]bool
	Links                      map[string][]string
	Previewed                  bool
	Estimate                   int64
}
type rawSpend struct {
	Day   string
	Cents int64
}

func rawCost(size int, rate int64) int64 {
	return (int64(size)*rate + (1 << 20) - 1) >> 20
}
func (s *rawSpend) reserve(now time.Time, cost, limit int64) bool {
	day := now.UTC().Format(time.DateOnly)
	if day > s.Day {
		*s = rawSpend{Day: day}
	}
	if day != s.Day || cost <= 0 || cost > limit-s.Cents {
		return false
	}
	s.Cents += cost
	return true
}

// Reserve before sending. A failed attempt may have been billed, so a
// restart may consume more budget but never refunds an uncertain operation.
func (c *Component) rawReserve(ctx context.Context, consumer kbwire.EventConsumer, cost, limit int64) error {
	st := memorypurge.StoreOf(c.host.Store())
	if st == nil {
		return memorypurge.ErrUnavailable
	}
	return memorypurge.CommitWork(ctx, func() error {
		_, err := st.UpdateSetting(ctx, "kb.retain.raw.spend."+string(consumer), func(raw json.RawMessage) (json.RawMessage, error) {
			var spend rawSpend
			if len(raw) > 0 && json.Unmarshal(raw, &spend) != nil {
				return nil, errRetainChanged
			}
			if !spend.reserve(time.Now(), cost, limit) {
				return nil, errRetainBackoff
			}
			return json.Marshal(spend)
		})
		return err
	})
}

func (c *Component) rawLane() *Lane {
	var due, nextDocument time.Time
	return &Lane{name: "raw-retain", run: func(ctx context.Context, e *kb.Engine) {
		if e.Store.ReadOnly() || time.Now().Before(due) {
			return
		}
		consumer := c.memoryRetainer.MemoryRetainConsumer()
		opt := c.rawOptions(consumer)
		if !opt.Enabled || consumer == "" {
			return
		}
		due = time.Now().Add(time.Minute)
		round, cancel := context.WithTimeout(ctx, memoryRetainRoundTimeout)
		defer cancel()
		work, err := memorypurge.CaptureWork(round, c.host.Store())
		if err == nil {
			err = c.rawRound(work, e, consumer, opt)
			if time.Now().After(nextDocument) && work.Err() == nil {
				nextDocument = time.Now().Add(time.Minute)
				if fillErr := c.fillOriginalDocument(work, e, consumer, opt); fillErr != nil {
					c.host.Logf("kb: document body pending sync")
				}
			}
		}
		if err == nil {
			due = time.Time{}
		} else if !errors.Is(err, errRetainBackoff) {
			c.host.Logf("kb: original source delivery pending; will retry")
		}
	}}
}

// The normal chat window and explicit-memory writer can have their own
// backlog when the switch flips. Let only the priced lane send those rows.
func (c *Component) rawHistorical(ctx context.Context, e *kb.Engine, consumer kbwire.EventConsumer, position kbwire.EventPosition) (bool, error) {
	if position == 0 || !c.rawOptions(consumer).Enabled {
		return false, nil
	}
	stream, _, err := e.Store.SourceEventHead()
	if err != nil {
		return false, err
	}
	st := memorypurge.StoreOf(c.host.Store())
	if st == nil {
		return false, memorypurge.ErrUnavailable
	}
	var fence struct{ Head kbwire.EventPosition }
	found, err := st.Setting(ctx, "kb.retain.raw."+string(consumer)+"."+string(stream), &fence)
	if err != nil {
		return false, err
	}
	if !found {
		return false, errRetainBackoff
	}
	return position <= fence.Head, nil
}

func (c *Component) rawRound(ctx context.Context, e *kb.Engine, consumer kbwire.EventConsumer, opt kbwire.RawSourceOptions) error {
	stream, head, err := e.Store.SourceEventHead()
	if err != nil {
		return err
	}
	st := memorypurge.StoreOf(c.host.Store())
	if st == nil {
		return memorypurge.ErrUnavailable
	}
	key := "kb.retain.raw." + string(consumer) + "." + string(stream)
	var plan rawPlan
	if _, err := st.Setting(ctx, key, &plan); err != nil {
		return err
	}
	start, err := time.Parse(time.DateOnly, opt.Start)
	if err != nil && opt.Start != "" || opt.Rate < 0 || opt.Rate > 100000000 {
		return errRetainChanged
	}
	if plan.Delivered == nil || plan.Start != opt.Start || plan.Connector != opt.Connector || plan.Rate != opt.Rate || plan.Excluded != opt.Excluded {
		enabled, boundary := plan.EnabledAt, plan.Head
		if enabled.IsZero() {
			enabled, boundary = time.Now().UTC(), head
		}
		plan = rawPlan{Pending: map[string][]string{}, Decisions: map[string]bool{}, EnabledAt: enabled, Start: opt.Start, Excluded: opt.Excluded, Connector: opt.Connector, Rate: opt.Rate, Head: boundary, Delivered: map[string]bool{}, Links: map[string][]string{}}
	}
	save := func() error {
		return memorypurge.CommitWork(ctx, func() error {
			_, err := st.UpdateSetting(ctx, key, func(json.RawMessage) (json.RawMessage, error) { return json.Marshal(plan) })
			return err
		})
	}
	if plan.Cursor < head {
		events, err := e.Store.SourceEventReceipts(plan.Cursor, 64)
		if err != nil {
			return err
		}
		for _, ev := range events {
			for i, ref := range ev.SourceRefs {
				if ref.Kind == kbwire.SourceSummary {
					kind, id, _ := kb.SummarySourceEntity(string(ref.SourceID))
					switch kind {
					case kb.KindProject:
						if strings.HasPrefix(string(ref.SourceRevision), "decision-") {
							plan.Decisions[id] = true
						} else if !strings.HasPrefix(string(ref.SourceRevision), "log-") {
							plan.Links[string(ref.SourceID)] = memoryhost.SummarySegments(stream, ref, id)
						}
					case kb.KindPerson:
						if x, ok, _ := e.Store.PersonStrict(id); ok {
							plan.Links[string(ref.SourceID)] = x.Projects
						}
					case kb.KindTopic:
						if x, ok := e.Store.Topic(id); ok {
							plan.Links[string(ref.SourceID)] = x.Projects
						}
					case kb.KindChat:
						if x, ok, _ := e.Store.ChatStrict(id); ok {
							plan.Links[string(ref.SourceID)] = x.Projects
						}
					}
				}
				historical := ev.Position <= plan.Head
				stamp := ref.ObservedAt
				if kind, id, _ := kb.SummarySourceEntity(string(ref.SourceID)); kind == kb.KindDoc {
					if item, ok, err := e.Store.ItemStrict(kind, id); err != nil {
						return err
					} else if ok {
						seen := item.Seen
						if seen.IsZero() {
							seen = item.At
						}
						if !seen.IsZero() && seen.Before(plan.EnabledAt) {
							stamp, historical = seen, true
						} else if seen.IsZero() && !item.BodyFetchedAt.IsZero() {
							historical = true
						}
					}
				}
				if ref.Day != "" && ref.Kind == "" && ref.Day < opt.Start {
					continue
				}
				if !rawCandidate(ref) && !(historical && (ref.Kind == "" && ref.Day != "" || ref.Kind == kbwire.SourceRemember)) || historical && (opt.Start == "" || stamp.Before(start)) {
					continue
				}
				job := rawJob{Historical: historical, Position: ev.Position, Index: i}
				m, projects, err := c.rawMaterial(ctx, e, consumer, ref)
				if errors.Is(err, errRetainBackoff) {
					plan.Pending[string(ref.SourceID)] = projects
					continue
				}
				if m == nil && err == nil {
					continue
				}
				delete(plan.Pending, string(ref.SourceID))
				job.Projects = projects
				if historical && m != nil {
					plan.Previewed = false
					job.Cost = rawCost(len(m.Content), opt.Rate)
					plan.Estimate += job.Cost
				}
				if historical {
					plan.Jobs = append(plan.Jobs, job)
				} else {
					plan.Jobs = slices.Insert(plan.Jobs, 0, job)
				}
			}
			plan.Cursor = ev.Position
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		if err := save(); err != nil {
			return err
		}
		if plan.Cursor < head {
			return nil
		}
	}
	if !plan.Previewed {
		c.host.Logf("kb: original source estimate: %d candidates, %d US cents; unavailable bodies priced on retry", len(plan.Jobs), plan.Estimate)
		plan.Previewed = true
		plan.Estimate = 0
		return save()
	}
	c.publishCoverage(e, consumer, plan)
	w := c.memoryRetainer.(rawWriter)
	if !c.rawSend.TryLock() {
		return errRetainBackoff
	}
	defer c.rawSend.Unlock()
	for i := range plan.Jobs {
		j := &plan.Jobs[i]
		if time.Now().Before(j.Retry) {
			continue
		}
		finish := func(delivered bool) error {
			if delivered {
				for _, p := range j.Projects {
					plan.Delivered[p] = true
				}
			}
			plan.Jobs = slices.Delete(plan.Jobs, i, i+1)
			return save()
		}
		if j.Ticket != nil {
			status, err := w.PollMemoryRetain(ctx, consumer, *j.Ticket)
			if err != nil {
				return err
			}
			if status == "complete" {
				return finish(true)
			}
			if status == "failed" || status == "cancelled" {
				j.Ticket = nil
			}
			j.Retry = time.Now().Add(time.Minute)
			return save()
		}
		historical := j.Historical
		if historical && (opt.Daily <= 0 || opt.Rate <= 0) {
			continue
		}
		events, err := e.Store.SourceEventReceipts(j.Position-1, 1)
		if err != nil || len(events) != 1 || j.Index >= len(events[0].SourceRefs) {
			return kbwire.ErrSourceEventGap
		}
		ev := events[0]
		ref := ev.SourceRefs[j.Index]
		m, projects, err := c.rawMaterial(ctx, e, consumer, ref)
		if err != nil {
			j.Retry = time.Now().Add(time.Hour)
			return save()
		}
		if m == nil {
			return finish(false)
		}
		j.Projects = projects
		if historical {
			cost := rawCost(len(m.Content), opt.Rate)
			if cost != j.Cost {
				j.Cost = cost
				c.host.Logf("kb: revised original source estimate: %d US cents", cost)
				return save()
			}
			if err := c.rawReserve(ctx, consumer, cost, opt.Daily); err != nil {
				if errors.Is(err, errRetainBackoff) {
					j.Retry = time.Now().UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
					return save()
				}
				return err
			}
		}
		original := *m
		original.Ref = ref
		if ref.Kind == kbwire.SourceSummary {
			ev.SourceRefs = []kbwire.DurableSourceRef{m.Ref}
			ev.EventID = kbwire.SourceEventID(fmt.Sprintf("%x", sha256.Sum256([]byte("raw-v1:"+string(ev.EventID)+":"+m.Ref.Digest))))
		}
		err = c.memoryRetainer.RetainMemorySource(ctx, consumer, ev, *m, func() (func(), error) {
			if c.rawOptions(consumer) != opt {
				return nil, errRetainChanged
			}
			return e.Store.ReserveRetainDispatch(original)
		})
		if err == nil {
			return finish(true)
		}
		if !errors.As(err, &j.Ticket) {
			j.Retry = time.Now().Add(5 * time.Minute)
		}
		return save()
	}
	return errRetainBackoff
}

func (p rawPlan) coverage() map[string]bool {
	ready := map[string]bool{}
	for project := range p.Delivered {
		ready[project] = true
	}
	for _, projects := range p.Pending {
		for _, project := range projects {
			ready[project] = false
		}
	}
	for _, j := range p.Jobs {
		for _, project := range j.Projects {
			ready[project] = false
		}
	}
	return ready
}

func (c *Component) publishCoverage(e *kb.Engine, consumer kbwire.EventConsumer, plan rawPlan) {
	w := c.memoryRetainer.(rawWriter)
	ready := plan.coverage()
	out := map[string][]string{"raw:coverage": {"1"}}
	for project := range plan.Decisions {
		if !excludedProject(kbwire.RawSourceOptions{Excluded: plan.Excluded}, project) && !e.ArchiveHidden(kb.KindProject, project) {
			if digests := e.Store.CurrentOwnerDecisions(project); len(digests) > 0 {
				out["raw:decision:"+project] = digests
			}
		}
	}
	value, _ := c.rawInventory.Load(consumer)
	rows, _ := value.(map[string]kbwire.OriginalConversation)
	for session, b := range rows {
		project := b.Project
		key := conversationKey(consumer, project, session)
		caught, _ := c.rawCaughtUp.Load(key)
		health, ok := c.conversationHealth.Load(key + ".original")
		if caught == originalGrant(kbwire.RawSourceOptions{Start: plan.Start}, b.Since) && ok && health.(conversationHealth).replacesSummaries(time.Now()) {
			if _, known := ready[project]; !known {
				ready[project] = true
			}
		} else {
			ready[project] = false
		}
	}
	for project, ok := range ready {
		if ok {
			out["raw:ready:"+project] = []string{"1"}
		}
	}
	for id, projects := range plan.Links {
		if p, ok := strings.CutPrefix(id, "project:"); ok {
			if !ready[p] {
				out["raw:summary:"+p] = projects
			}
			continue
		}
		if slices.ContainsFunc(projects, func(p string) bool { return !ready[p] }) {
			out["raw:fallback:"+id] = []string{"1"}
		}
	}
	w.PublishRawCoverage(consumer, out)
}
