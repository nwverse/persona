package knowledge

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type cardHistory interface {
	memorypurge.Store
	VisitCardAnswers(context.Context, time.Time, func(db.TodoRow, db.TodoDecisionRow, db.InteractionRecord, []string)) error
}

const cardCheckpointKey = "kb.retain.card-answers"

// Only coordinates cross the checkpoint. Pin the first scope before writing
// any text, so a task move cannot turn a private answer into a shared one.
type cardCheckpoint struct {
	Since     time.Time
	Scope     map[string]string
	Published map[string]bool
	Closed    map[string]bool
}

func (c *Component) cardLane() *Lane {
	start := time.Now().UTC()
	var due time.Time
	return &Lane{name: "card-answers", run: func(ctx context.Context, e *kb.Engine) {
		st, ok := c.host.Store().(cardHistory)
		if !ok || e.Store.ReadOnly() || !c.MemoryRetainConfigured() || time.Now().Before(due) {
			return
		}
		due = time.Now().Add(time.Minute)
		ctx, cancel := context.WithTimeout(ctx, memoryRetainRoundTimeout)
		defer cancel()
		ctx, err := memorypurge.CaptureWork(ctx, st)
		if err == nil {
			err = syncCardAnswers(ctx, st, e, start)
		}
		if err != nil {
			c.host.Logf("kb: card answer publication pending; will retry")
		}
	}}
}

type cardSnapshot struct {
	rows     []kb.ProjectMemoryRecord
	projects map[string]string
	last     map[[2]string]string
	replaced map[string]bool
}

func cardID(parts ...string) string {
	return fmt.Sprintf("card-%x", sha256.Sum256([]byte(strings.Join(parts, "\x00"))))
}

func unsafeCardText(text string) bool {
	return outboundtext.CredentialText(text) || outboundtext.PrivacySignal(text) || kb.PrivateProfileLine(text) || cardpolicy.CredentialPrompt(text)
}

func (s *cardSnapshot) add(t db.TodoRow, r db.TodoDecisionRow, rec db.InteractionRecord, replaced []string) {
	if unsafeCardText(t.Title) {
		return
	}
	if r.ID != "" {
		if r.Source != db.DecisionCard || t.ID == "" || t.ID != r.TodoID || !strings.HasPrefix(r.AskID, "todo:decision@") || r.SourceMessage != r.AskID || unsafeCardText(r.Question+"\n"+r.Choice) {
			return
		}
		s.record(t, cardID("review", t.ID, r.AskID), r.Question, r.Choice, r.CreatedAt)
		return
	}
	ix := rec.Interaction
	if !rec.OwnerAnsweredAskUser() || rec.EndedBy != "" && rec.EndedBy != db.EndedByDevice ||
		ix.Kind != proto.IxQuestion || ix.ID == "" || ix.CreatedAt.IsZero() || ix.Private || ix.MirrorOf != "" ||
		string(ix.TodoID) != t.ID || cardpolicy.SecretOrForm(ix) || cardpolicy.OwnerAuthLinkQuestion(ix) || proto.HasDuplicateQuestionText(ix.Questions) {
		return
	}
	// Screen the entire card before retaining even one sibling question.
	if unsafeCardText(ix.Summary) {
		return
	}
	for _, q := range ix.Questions {
		if unsafeCardText(q.Header + "\n" + q.Body + "\n" + q.Question + "\n" + rec.Resolution.Answers[q.Question]) {
			return
		}
		for _, o := range q.Options {
			if unsafeCardText(o.Label + "\n" + o.Description + "\n" + o.Preview) {
				return
			}
		}
	}
	for _, q := range ix.Questions {
		if slices.Contains(replaced, strings.TrimSpace(q.Question)) {
			continue
		}
		id := cardID("ask", ix.ID, ix.CreatedAt.UTC().Format(time.RFC3339Nano), q.Question)
		s.record(t, id, q.Question, rec.Resolution.Answers[q.Question], *rec.ResolvedAt)
	}
}

func (s *cardSnapshot) record(t db.TodoRow, id, q, a string, at time.Time) {
	q, a = strings.TrimSpace(q), strings.TrimSpace(a)
	if q == "" || a == "" || at.IsZero() || len(q)+len(a)+len(t.Title)+512 > kbwire.RetainContentMost {
		return
	}
	row := kb.ProjectMemoryRecord{
		ID: id, TodoID: cmp.Or(t.ID, id), Question: q, Decision: a,
		Type: kb.ProjectMemoryDecision, Origin: kb.OriginHuman, Verification: kb.ProjectMemoryAccepted,
		RecordedAt: at.UTC().Format(time.RFC3339Nano),
		Reason:     "Only for this occurrence, never standing permission.",
	}
	if t.Project != "" {
		row.Reason += " " + t.Title
	}
	if t.ID != "" {
		key := [2]string{t.ID, q}
		row.SupersedesID = s.last[key]
		s.replaced[row.SupersedesID] = true
		s.last[key] = id
	}
	s.rows = append(s.rows, row)
	s.projects[id] = t.Project
}

func syncCardAnswers(ctx context.Context, st cardHistory, e *kb.Engine, start time.Time) error {
	var cp cardCheckpoint
	found, err := st.Setting(ctx, cardCheckpointKey, &cp)
	if err != nil {
		return err
	}
	save := func() error {
		return memorypurge.CommitWork(ctx, func() error {
			_, err := st.UpdateSetting(ctx, cardCheckpointKey, func(raw json.RawMessage) (json.RawMessage, error) {
				return json.Marshal(cp)
			})
			return err
		})
	}
	if !found {
		cp = cardCheckpoint{start, map[string]string{}, map[string]bool{}, map[string]bool{}}
		if err := save(); err != nil {
			return err
		}
	}
	if cp.Since.IsZero() || cp.Scope == nil || cp.Published == nil || cp.Closed == nil {
		return kbwire.ErrSourceEventGap
	}
	snapshot := cardSnapshot{projects: map[string]string{}, last: map[[2]string]string{}, replaced: map[string]bool{}}
	if err := st.VisitCardAnswers(ctx, cp.Since, snapshot.add); err != nil {
		return err
	}
	dirty := false
	for id, slug := range snapshot.projects {
		if _, seen := cp.Scope[id]; !seen {
			cp.Scope[id] = slug
			dirty = true
		}
	}
	if dirty {
		if err := save(); err != nil {
			return err
		}
	}
	var pending error
	dirty = false
	var private []kb.ProjectMemoryRecord
	for _, r := range snapshot.rows {
		slug := cp.Scope[r.ID]
		if cp.Closed[r.ID] || slug != snapshot.projects[r.ID] || snapshot.replaced[r.ID] {
			continue
		}
		if slug == "" {
			private = append(private, r)
			continue
		}
		if cp.Published[r.ID] {
			continue
		}
		err := memorypurge.CommitWork(ctx, func() error { return e.PublishCardDecision(slug, r) })
		if err != nil {
			pending = errors.Join(pending, err)
			continue
		}
		cp.Published[r.ID] = true
		dirty = true
	}
	if err := memorypurge.CommitWork(ctx, func() error { return e.Store.RefreshPrivateAnswers(private) }); err != nil {
		pending = errors.Join(pending, err)
	}
	for id, slug := range cp.Scope {
		cur, ok := snapshot.projects[id]
		if cp.Closed[id] || ok && slug == cur && !snapshot.replaced[id] {
			continue
		}
		if slug != "" {
			err := memorypurge.CommitWork(ctx, func() error {
				_, err := e.RetireProjectMemory(slug, id, "Card superseded or withdrawn", kb.ProjectMemoryOwner, time.Now())
				return err
			})
			if err != nil && !errors.Is(err, kb.ErrMemoryRecordGone) {
				pending = errors.Join(pending, err)
				continue
			}
		}
		cp.Closed[id] = true
		dirty = true
	}
	if dirty {
		pending = errors.Join(pending, save())
	}
	return pending
}
