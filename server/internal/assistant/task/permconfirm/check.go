package permconfirm

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	// checkTime is how long one check of a Start card waits for computers, ten seconds with the last moment that each later
	// question gets (platform.InTime). What has not come by then is as if the computer did not answer: such a row is never
	// better or worse than it was after every single wait had run out.
	checkTime = 9 * time.Second
	// extraTime is how long a card waits for what it can do without: a launcher's models and the usage, which change it
	// only when they say something else than what is known. The card is shown as it is by then and says that it is not
	// settled; whoever shows it asks once more with settle, which waits for them as long as there is time left for the
	// rest, and so does a start (Checks.Start).
	extraTime  = 2 * time.Second
	settleTime = 6 * time.Second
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
			extra = settleTime
		}
		var checking context.Context
		checking, run.cancel = context.WithCancel(context.WithoutCancel(ctx))
		go func() {
			defer run.cancel()
			review, err := card.check(platform.WithQuestions(checking, &card.questions, checkTime, extra), name, check)
			review.Unsettled = review.Unsettled && !settle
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

// check is one review, and what it went without.
func (card *checkedCard) check(ctx context.Context, name func(context.Context, string) string, check func(context.Context) (assistantwire.PlanPermissionReview, error)) (review assistantwire.PlanPermissionReview, err error) {
	defer rpc.CatchHandlerPanic("the check of a Start card", &err)
	if review, err = check(ctx); err != nil {
		return review, err
	}
	review.Unsettled = platform.Owed(ctx)
	for _, machine := range platform.Unanswered(ctx) {
		review.Unanswered = append(review.Unanswered, name(ctx, machine))
	}
	return review, nil
}

// placeTime is how long a check waits for the computers it may choose from: they are asked at the same time, and one that
// needs longer is passed over (platform.PassOver), so that it does not take the time of the others.
const placeTime = 5 * time.Second

// AskComputersAhead asks every one of machines what choosing among them needs, before they are looked at one by one.
// Outside a check they are asked when their turn comes.
func AskComputersAhead(ctx context.Context, logf func(string, ...any), machines []string, ask func(ctx context.Context, machine string)) {
	if !platform.InCheck(ctx) || len(machines) < 2 {
		return
	}
	ahead, cancel := context.WithTimeout(ctx, placeTime)
	defer cancel()
	var asked sync.WaitGroup
	for _, machine := range machines {
		asked.Go(func() {
			var err error
			defer func() {
				if err != nil {
					logf("placement: asking %s ahead: %v", machine, err)
				}
			}()
			defer rpc.CatchHandlerPanic("asking a computer ahead", &err)
			if ask(ahead, machine); platform.Missed(ctx, machine) {
				platform.PassOver(ctx, machine)
			}
		})
	}
	asked.Wait()
}

// After its check (Start) and before the plan is saved, a start settles the tasks that the check admitted, one after the
// other. Each has a clock of its own for each of two things.

// SettlingTarget is ctx for what one task starts with. The check has judged that already with what it knew, so what a
// computer did not say then is not waited for again.
func SettlingTarget(ctx context.Context) context.Context {
	target := platform.NextStep(ctx, checkTime, settleTime)
	for _, machine := range platform.Unanswered(ctx) {
		platform.PassOver(target, machine)
	}
	return target
}

// SettlingFolder is ctx for where one task runs. The check admitted no task whose folder it could not settle, so the
// computer has just answered that, and has the time to answer it again, whatever else it was late with.
func SettlingFolder(ctx context.Context) context.Context {
	return platform.NextStep(ctx, checkTime, settleTime)
}

// Start is ctx for the check that a start makes of its card: the same questions, and time for what a card can do without.
func (c *Checks) Start(ctx context.Context, choices string) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	return platform.WithQuestions(ctx, &c.card(choices).questions, checkTime, settleTime)
}
