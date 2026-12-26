package permconfirm

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	// checkTime is how long one check of a Start card waits for computers in all. What has not come by then is as if the
	// computer did not answer: such a row is never better or worse than it was after every single wait had run out.
	checkTime = 10 * time.Second
	// extraTime is how long a card waits for what it can do without: a launcher's models and the usage, which change it
	// only when they say something else than what is known. The card is shown as it is by then and says that it is not
	// settled; whoever shows it asks once more with settle, which waits for them, and so does a start (Checks.Start).
	extraTime = 2 * time.Second
	// cardKept is how long a card's answers are kept for its next check.
	cardKept = time.Minute
)

// Checks are the checks of Start cards. Whoever looks at a card with the same choices shares the check under way, and
// the next check asks only what no computer has answered yet.
type Checks struct {
	mu    sync.Mutex
	cards map[string]*checkedCard
}

type checkedCard struct {
	questions platform.Questions
	used      time.Time
	running   map[bool]*sharedCheck // by settle
}

type sharedCheck struct {
	waiting int
	cancel  context.CancelFunc
	done    chan struct{}
	review  assistantwire.PlanPermissionReview
	err     error
}

// card is choices' card. The caller holds mu.
func (c *Checks) card(choices string) *checkedCard {
	now := time.Now()
	for key, card := range c.cards {
		if len(card.running) == 0 && now.Sub(card.used) >= cardKept {
			delete(c.cards, key)
		}
	}
	card := c.cards[choices]
	if card == nil {
		if c.cards == nil {
			c.cards = map[string]*checkedCard{}
		}
		card = &checkedCard{running: map[bool]*sharedCheck{}}
		c.cards[choices] = card
	}
	card.used = now
	return card
}

// Preview is check's review of a card, or that of the check of the same choices under way. choices names the card, what
// was changed on it, and the settings it is checked by; settle also waits for what a card can do without. When nobody
// waits any more, the check stops asking. name is what the user calls a computer.
func (c *Checks) Preview(ctx context.Context, choices string, settle bool, name func(ctx context.Context, machine string) string, check func(context.Context) (assistantwire.PlanPermissionReview, error)) (assistantwire.PlanPermissionReview, error) {
	c.mu.Lock()
	card := c.card(choices)
	run := card.running[settle]
	if run == nil {
		run = &sharedCheck{done: make(chan struct{})}
		card.running[settle] = run
		extra := extraTime
		if settle {
			extra = checkTime
		}
		var checking context.Context
		checking, run.cancel = context.WithCancel(context.WithoutCancel(ctx))
		go func() {
			defer run.cancel()
			checking := platform.WithQuestions(checking, &card.questions, checkTime, extra)
			review, err := check(checking)
			review.Unsettled = !settle && platform.Owed(checking)
			for _, machine := range card.questions.Unanswered() {
				review.Unanswered = append(review.Unanswered, name(checking, machine))
			}
			c.mu.Lock()
			if run.review, run.err = review, err; card.running[settle] == run {
				delete(card.running, settle)
			}
			card.used = time.Now()
			c.mu.Unlock()
			close(run.done)
		}()
	}
	run.waiting++
	c.mu.Unlock()
	select {
	case <-run.done:
		return run.review, run.err
	case <-ctx.Done():
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if run.waiting--; run.waiting == 0 {
		run.cancel()
		if card.running[settle] == run {
			delete(card.running, settle) // the next one starts its own
		}
	}
	return assistantwire.PlanPermissionReview{}, ctx.Err()
}

// Start is ctx for the check that a start makes of its card, and for what it settles before the plan is saved: the same
// questions and as much time in all, with nothing done without early.
func (c *Checks) Start(ctx context.Context, choices string) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	return platform.WithQuestions(ctx, &c.card(choices).questions, checkTime, checkTime)
}
