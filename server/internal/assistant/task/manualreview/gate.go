package manualreview

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/directionid"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	RequiresParent = "REVIEW_REQUIRES_PARENT_TODO"
	Disguised      = "REVIEW_DISGUISED_AS_NEW_TODO"
	External       = "external_or_untracked"
)

type input struct {
	Kind, Scope, Parent, Title, Goal, Prompt, Context, Continues string
	Distinct                                                     []briefs.TaskDistinctFrom
	Extra                                                        []string
	Readonly                                                     bool
}

type decision struct {
	Code       string   `json:"code"`
	Mode       string   `json:"mode"`
	Candidates []string `json:"open_parent_candidates"`
	Matches    []string `json:"matched_todos,omitempty"`
	Hint       string   `json:"hint"`
}

func (d decision) Error() string { b, _ := json.Marshal(d); return string(b) }

// Literal multilingual dispatch vocabulary. Match the purpose only in title
// or goal. References may also appear in the detailed instructions.
var reviewWords = lazyre.New("(?i)\\b(?:(?:code|pr|pull[ -]request|final|independent|mandatory|second[ -]tier)[ -]+review|re-?review|r[1-9][ -]+review)\\b|\u7ec8\u5ba1|\u590d\u5ba1|\u5f3a\u5ba1|\u4e8c\u6863\u5ba1|\u4ee3\u7801\u5ba1|\u72ec\u7acb\u5ba1\u67e5") // i18n-ignore: literal multilingual dispatch vocabulary
var reasonWords = lazyre.New("(?i)\u5ba1|\u590d\u6838|\u9a8c\u6536|\\b(?:review|verification|acceptance|recheck)\\b")                                                                                                                                              // i18n-ignore: literal multilingual dispatch vocabulary
var todoID = lazyre.New(`\btodo_[a-fA-F0-9]+\b`)

type lookup struct {
	Open         func() []book.Todo
	Find         func(context.Context, string) (book.Todo, bool, error)
	Repositories func(context.Context, []string) (map[string][]repository.TaskRepository, error)
	Visible      func([]string) (map[string]bool, error)
}

func (in input) explicit() bool { return strings.EqualFold(strings.TrimSpace(in.Kind), "review") }

// check evaluates before clipping, duplicate exemptions or workspace changes.
// Visibility filters the receipt only. A hidden parent still prevents bypass.
func check(ctx context.Context, mode string, in input, l lookup, now time.Time) (*decision, error) {
	if mode == Off || in.Parent != "" {
		return nil, nil
	}
	explicit := in.explicit()
	if !explicit && (!in.Readonly || !reviewWords.MatchString(in.Title+"\n"+in.Goal)) {
		return nil, nil
	}
	external := explicit && in.Scope == External
	parts := []string{in.Title, in.Goal, in.Prompt, in.Context, in.Continues}
	parts = append(parts, in.Extra...)
	for _, d := range in.Distinct {
		parts = append(parts, d.Reason)
	}
	text := strings.Join(parts, "\n")
	matches := map[string]bool{}
	seen := map[string]bool{}
	for _, id := range todoID.FindAllString(text, -1) {
		if seen[id] {
			continue
		}
		seen[id] = true
		t, ok, err := l.Find(ctx, id)
		if err != nil {
			return nil, errors.New("unable to verify review parent")
		}
		if ok && (t.DoneAt == nil || !explicit && !t.DoneAt.Before(now.Add(-72*time.Hour))) {
			matches[id] = true
		}
	}
	for _, d := range in.Distinct {
		if !explicit && !reasonWords.MatchString(d.Reason) {
			continue
		}
		t, ok, err := l.Find(ctx, strings.TrimSpace(d.TodoID))
		if err != nil {
			return nil, errors.New("unable to verify distinct task")
		}
		if ok && t.DoneAt == nil {
			matches[t.ID] = true
		}
	}
	refs, err := repository.PlanReferences(text)
	if err != nil {
		return nil, err
	}
	var ids []string
	if len(refs) > 0 || explicit {
		for _, t := range l.Open() {
			ids = append(ids, t.ID)
		}
	}
	if len(refs) > 0 && len(ids) > 0 {
		rows, err := l.Repositories(ctx, ids)
		if err != nil && len(matches) == 0 && (external || !explicit) {
			return nil, errors.New("unable to verify review parent links")
		}
		for _, id := range ids {
			for _, repo := range rows[id] {
				for _, link := range repo.Links {
					if refs[link.CanonicalURL] {
						matches[id] = true
					}
				}
			}
		}
	}
	if len(matches) == 0 && (!explicit || external) {
		return nil, nil
	}
	d := &decision{Mode: mode, Code: RequiresParent, Candidates: []string{}, Hint: `Use task_plan with task_type="review" and an existing todo_id. Use review_scope="external_or_untracked" only for external work.`}
	if !explicit {
		d.Code = Disguised
	}
	var hits []string
	for id := range matches {
		hits = append(hits, id)
	}
	slices.Sort(hits)
	slices.Sort(ids)
	visible, err := l.Visible(slices.Concat(hits, ids))
	if err == nil {
		for _, id := range hits {
			if visible[id] {
				d.Matches = append(d.Matches, id)
			}
		}
		for _, id := range ids {
			if visible[id] && (len(matches) == 0 || matches[id]) && len(d.Candidates) < 10 {
				d.Candidates = append(d.Candidates, id)
			}
		}
	}
	return d, nil
}

// Task projects the dispatch fields needed by the gate. Attach updates only
// the launch request. The persistent task and its author are never edited.
type Task struct {
	input
	direction                   string
	skipped, attached, pipeline bool
	attach                      func(book.TodoAgent)
}

type Gate struct {
	store Store
	lookup
	parent  func(context.Context, string, string) (book.Todo, error)
	resolve DirectionResolver
	logf    func(string, ...any)
}

func (g Gate) Enforce(ctx context.Context, caller string, tasks []Task, starting bool) ([]string, error) {
	var warnings []string
	var policy *config
	for i, t := range tasks {
		if starting && t.skipped {
			continue
		}
		if !t.explicit() && (!t.Readonly || t.Parent != "" || !reviewWords.MatchString(t.Title+"\n"+t.Goal)) {
			continue
		}
		if policy == nil {
			cfg, err := Resolve(ctx, g.store, caller, g.resolve)
			if err != nil {
				return nil, err
			}
			policy = &cfg
		}
		var dir directionid.ID
		if len(policy.Directions) > 0 {
			d, err := g.resolve(ctx, t.direction)
			if err != nil {
				return nil, err
			}
			dir = d
		}
		mode := policy.For(dir)
		// A main-conversation dispatch may omit the parent's direction.
		// Resolve its persisted label before considering ordinary takeover.
		if t.explicit() && t.Parent != "" && len(policy.Directions) > 0 {
			parent, found, err := g.Find(ctx, t.Parent)
			if err != nil {
				return nil, err
			}
			if found {
				pdir, err := g.resolve(ctx, parent.DirectionID)
				if err != nil {
					return nil, err
				}
				effective := *policy
				effective.Mode = mode
				mode = effective.For(pdir)
			}
		}
		if mode == Off && !t.attached {
			continue
		}
		if t.explicit() && t.Parent != "" {
			if t.Continues != "" || t.pipeline || len(tasks) != 1 {
				return nil, errors.New("dispatch one parent review without continues or a role pipeline")
			}
			parent, err := g.parent(ctx, caller, t.Parent)
			if err != nil {
				return nil, err
			}
			if err = Validate(parent); err != nil {
				return nil, err
			}
			t.attach(book.LastAgent(parent))
			continue
		}
		d, err := check(ctx, mode, t.input, g.lookup, time.Now())
		if err != nil {
			if mode == Enforce {
				return nil, err
			}
			g.logf("review_slot_gate shadow lookup failed for task %d", i+1)
			warnings = append(warnings, "Review parent check unavailable in shadow mode")
		} else if d != nil {
			if mode == Enforce {
				return nil, d
			}
			if !starting {
				g.logf("review_slot_gate %s", d.Error())
				warnings = append(warnings, d.Error())
			}
		}
	}
	return warnings, nil
}

func NewGate(st Store, parent func(context.Context, string, string) (book.Todo, error), logf func(string, ...any)) Gate {
	return Gate{store: st, parent: parent, logf: logf}
}

func (g Gate) WithParents(find func(context.Context, string) (book.Todo, bool, error), open func() []book.Todo, repos func(context.Context, []string) (map[string][]repository.TaskRepository, error), visible func([]string) (map[string]bool, error)) Gate {
	g.lookup = lookup{Find: find, Open: open, Repositories: repos, Visible: visible}
	return g
}

// WithDirectionResolver supplies the conversation/fixed-id to direction mapping used by the per-direction table.
func (g Gate) WithDirectionResolver(resolve DirectionResolver) Gate {
	g.resolve = resolve
	return g
}

func NewTask(kind, scope, parent, direction string) Task {
	return Task{input: input{Kind: kind, Scope: scope, Parent: parent}, direction: direction}
}
func (t Task) WithRequest(title, goal, prompt, extra string) Task {
	t.Title, t.Goal, t.Prompt, t.Context = title, goal, prompt, extra
	return t
}
func (t Task) WithReferences(continues string, distinct []briefs.TaskDistinctFrom, readonly bool) Task {
	t.Continues, t.Distinct, t.Readonly = continues, distinct, readonly
	return t
}
func (t Task) WithContext(partOf string, after, criteria, notes []string) Task {
	if t.explicit() || t.Readonly {
		t.Extra = slices.Concat([]string{partOf}, after, criteria, notes)
	}
	return t
}
func (t Task) WithLaunch(skipped, attached, pipeline bool, attach func(book.TodoAgent)) Task {
	t.skipped, t.attached, t.pipeline, t.attach = skipped, attached, pipeline, attach
	return t
}

// RejectSession checks even JSON-encoded task entries with the same decoder
// used at admission. A reviewer never inherits an existing session.
func RejectSession(raw json.RawMessage) error {
	var in struct {
		Tasks []struct {
			Session json.RawMessage `json:"session_id"`
			Resume  json.RawMessage `json:"resume_session_id"`
		}
	}
	if err := taskapp.DecodePlanTasks(raw, &in); err != nil {
		return err
	}
	for _, t := range in.Tasks {
		if len(t.Session) > 0 || len(t.Resume) > 0 {
			return errors.New("manual review requires a fresh session. Omit session_id and resume_session_id")
		}
	}
	return nil
}
