package decisionbrief

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func normalized(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

func empty(s string) bool {
	switch normalized(s) {
	case "", "none", "na", "null", "nil", "nothing", "tbd", "todo", "placeholder", "notapplicable", "nochange", "nochanges", "sameasbefore", "unknown":
		return true
	}
	return false
}

func repeats(s string, titles ...string) bool {
	n := normalized(s)
	for _, t := range titles {
		if n != "" && n == normalized(t) {
			return true
		}
	}
	return false
}

// Review preserves the headline-only form while checking any supplied reason.
func (p Policy) Review(prior, changed, rec, headline, reason string, options []assistantwire.TodoDecisionOption) []string {
	out := p.Missing(prior, changed, rec)
	if repeats(changed, headline, reason) {
		out = append(out, "new_context (describe a change beyond the question)")
	}
	if reason != "" && empty(reason) || headline != "" && empty(headline) {
		out = append(out, "headline or reason (state the decision in words)")
	}
	for _, o := range options {
		if empty(o.Label) || o.LeadsTo != "" && empty(o.LeadsTo) {
			out = append(out, "options (give meaningful labels and outcomes)")
			break
		}
	}
	return out
}

const cooldown = 30 * time.Minute

// Intent separates the matter from the facts so that new facts only reopen closed cards.
type Intent struct{ matter, facts string }

func digest(v any) string {
	b, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func question(title string, labels []string) string {
	slices.Sort(labels)
	return digest([]string{normalized(title), digest(labels)})
}

func ReviewIntent(todo, title, changed string, options []assistantwire.TodoDecisionOption) Intent {
	var labels []string
	for _, o := range options {
		labels = append(labels, normalized(o.Label))
	}
	return Intent{digest([]string{"task", todo, question(title, labels)}), digest(normalized(changed))}
}

func AskIntent(ix proto.Interaction) Intent {
	var a askUserWire
	if ix.ToolName != "ask_user" || json.Unmarshal(ix.ToolInput, &a) != nil || !AskUserRequired(a.Scope, a.Action) {
		return Intent{}
	}
	scope := []string{"session", ix.MachineID, ix.SessionID}
	if ix.TodoID != "" {
		scope = []string{"task", string(ix.TodoID)}
	}
	var questions []string
	for _, q := range a.Questions {
		var labels []string
		for _, o := range q.Options {
			labels = append(labels, normalized(o.Label))
		}
		questions = append(questions, question(q.Question, labels))
	}
	slices.Sort(questions)
	return Intent{digest(append(scope, questions...)), digest(normalized(a.NewContext))}
}

func (i Intent) Key() string { return i.matter + i.facts }

// Previous checks the newest matching review. An empty key denotes a legacy review.
func (i Intent) Previous(key string, closed, now time.Time) (bool, error) {
	if i.matter == "" || !strings.HasPrefix(key, i.matter) {
		return false, nil
	}
	if closed.IsZero() {
		return true, fmt.Errorf("this decision is already pending; wait for the answer or withdraw the existing card")
	}
	if key == i.Key() && now.Sub(closed) < cooldown {
		return true, fmt.Errorf("this decision recently closed; supply changed facts in new_context or wait until %s", closed.Add(cooldown).UTC().Format(time.RFC3339))
	}
	return true, nil
}

type entry struct {
	intent Intent
	closed time.Time
}

// Book is guarded by the service question lock. Reservations span publication,
// including the interval before a card is visible in a snapshot.
type Book struct{ cards map[string]entry }

func (b *Book) Restore(id string, i Intent) {
	if i.matter == "" {
		return
	}
	if b.cards == nil {
		b.cards = make(map[string]entry)
	}
	b.cards[id] = entry{intent: i}
}

func (b *Book) Reserve(id string, i Intent, now time.Time) error {
	if i.matter == "" {
		return nil
	}
	var last entry
	for k, e := range b.cards {
		if !e.closed.IsZero() && now.Sub(e.closed) >= cooldown {
			delete(b.cards, k)
			continue
		}
		if e.intent.matter != i.matter {
			continue
		}
		if e.closed.IsZero() {
			_, err := i.Previous(e.intent.Key(), e.closed, now)
			return err
		}
		if e.closed.After(last.closed) {
			last = e
		}
	}
	if _, err := i.Previous(last.intent.Key(), last.closed, now); err != nil {
		return err
	}
	b.Restore(id, i)
	return nil
}

func (b *Book) End(id string, withdraw bool, now time.Time) {
	e, ok := b.cards[id]
	if !ok || !e.closed.IsZero() {
		return
	}
	if withdraw {
		delete(b.cards, id)
		return
	}
	e.closed = now
	b.cards[id] = e
}

// History walks the bounded review ledger newest first. The next review's
// timestamp closes a superseded round when no explicit answer was recorded.
func (i Intent) History(n int, pending bool, now time.Time, read func(int) (string, time.Time, time.Time, bool)) error {
	var next time.Time
	for j := n - 1; j >= 0; j-- {
		key, at, closed, withdrawn := read(j)
		if withdrawn {
			return nil
		}
		if closed.IsZero() {
			closed = next
		}
		if closed.IsZero() && !pending {
			closed = at
		}
		if found, err := i.Previous(key, closed, now); found {
			return err
		}
		next = at
	}
	return nil
}
