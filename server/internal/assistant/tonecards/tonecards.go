// Package tonecards is the assistant's tone cards component (docs/assistant/tone-cards.md): it keeps the current set of
// cards and bindings in memory (rebuilt from Postgres after a restart), resolves the card that speaks at a place and
// renders it inside the core guardrail, plans a proposed change into the owner's confirmation card and commits it once
// the owner allows it, and answers the extensions' style.* calls. It reaches the rest of the assistant only through
// its Host; the root reaches it only through its exported methods.
//
//persona:layer application
package tonecards

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/tonecard/tonecardadapt"
	"github.com/nwverse/persona/server/internal/assistant/tonecardstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Host is what the component takes from the rest of the assistant. The root's rulebooks_wire.go implements it.
type Host interface {
	// Store is where the sets are kept (a tonecardstore.Store); nil before the assistant has a database, when every
	// place resolves to no card and nothing can be saved.
	Store() Sets
	Now() time.Time
	// Owner is the owner's name as prompts call them; "" is the word for "the user".
	Owner(ctx context.Context) string
	// AssistantName is the name the owner gave the assistant; "" is the default name.
	AssistantName(ctx context.Context) string
	// Lang is the owner's language (en, zh-Hans or ja).
	Lang(ctx context.Context) assistantwire.ToneLang
	// AskOwner puts ask on the owner's phone as a confirmation card and returns its id; allowing it calls Commit.
	AskOwner(ctx context.Context, ask Ask) (assistantwire.ToneApprovalID, error)
	// Proposal is where the confirmation card id stands.
	Proposal(ctx context.Context, id assistantwire.ToneApprovalID) (assistantwire.ToneProposalStatus, error)
	// Changed is told the revision a commit made, after the cache holds it.
	Changed(ctx context.Context, rev assistantwire.ToneRevision)
}

// Sets is the store of every revision: tonecardstore.Store, a fake in tests.
type Sets interface {
	Current(ctx context.Context) (assistantwire.ToneSet, error)
	At(ctx context.Context, rev assistantwire.ToneRevision) (assistantwire.ToneSet, error)
	Save(ctx context.Context, base assistantwire.ToneRevision, next assistantwire.ToneSet, byExtension, reason string) (assistantwire.ToneSet, error)
}

var _ Sets = (*tonecardstore.Store)(nil)

const (
	// cacheFresh is how long the cached set is used before it is read again, so a save another manager process made
	// arrives within it; a commit here refreshes it at once.
	cacheFresh = time.Minute
	// loadWait bounds one read of the current set on the speaking path.
	loadWait = 2 * time.Second
	// loadRetry is how long after a failed read the cached set (or none) is used before the next try.
	loadRetry = 10 * time.Second
)

// Component is the tone cards component. Its zero value is not usable; New makes one.
type Component struct {
	host Host

	mu       sync.Mutex
	set      assistantwire.ToneSet
	loaded   bool
	loadedAt time.Time
	failedAt time.Time
}

func New(h Host) *Component { return &Component{host: h} }

// current is the cached set, read again when it is older than cacheFresh. It never fails: a failed read keeps the
// cached set (the empty one before the first read) and is logged.
func (c *Component) current(ctx context.Context) assistantwire.ToneSet {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.host.Now()
	if (c.loaded && now.Sub(c.loadedAt) < cacheFresh) || (!c.failedAt.IsZero() && now.Sub(c.failedAt) < loadRetry) {
		return c.set
	}
	store := c.host.Store()
	if store == nil {
		return c.set
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loadWait)
	defer cancel()
	set, err := store.Current(ctx)
	if err != nil {
		c.failedAt = now
		log.Printf("tone cards: read the current set: %v", err)
		return c.set
	}
	c.keep(set, now)
	return c.set
}

// keep caches set unless a newer revision is cached already. The caller holds c.mu.
func (c *Component) keep(set assistantwire.ToneSet, now time.Time) {
	if !c.loaded || set.Revision >= c.set.Revision {
		c.set = set
	}
	c.loaded, c.loadedAt, c.failedAt = true, now, time.Time{}
}

// Resolve is the card that speaks at place, rendered inside the guardrail, with the assistant's name. It reads the
// cached set, never fails and never waits long: anything wrong resolves to no card.
func (c *Component) Resolve(ctx context.Context, place assistantwire.TonePlace) assistantwire.ToneResolution {
	set := c.current(ctx)
	res := tonecardadapt.Resolve(set, place)
	res.AssistantName = c.host.AssistantName(ctx)
	if res.Card == nil {
		return res
	}
	lang := place.Lang
	if !lang.Valid() {
		lang = c.host.Lang(ctx)
	}
	card := prompts.ToneCard{
		Lang:      string(lang),
		AsOwner:   res.Speaker == assistantwire.ToneSpeakerAsOwner,
		Assistant: res.AssistantName,
		Owner:     c.host.Owner(ctx),
		Name:      res.Card.Name,
		Rules:     res.Card.Rules,
		Examples:  examplesIn(*res.Card, lang),
		Push:      c.coversPush(set, place, res),
	}
	res.Block = prompts.RenderToneCard(card)
	// The bounds let a full card's examples outgrow a block: the last examples give way first.
	for utf8.RuneCountInString(res.Block) > assistantwire.ToneBlockMost && len(card.Examples) > 0 {
		card.Examples = card.Examples[:len(card.Examples)-1]
		res.Block = prompts.RenderToneCard(card)
	}
	if res.Block == "" {
		res.Card, res.Level = nil, assistantwire.ToneLevelNone
	}
	return res
}

// examplesIn are the card's examples written in lang (Chinese when lang is unknown).
func examplesIn(card assistantwire.ToneCard, lang assistantwire.ToneLang) []string {
	if !lang.Valid() {
		lang = assistantwire.ToneLangZHHans
	}
	var out []string
	for _, e := range card.Examples {
		if e.Lang == lang {
			out = append(out, e.Text)
		}
	}
	return out
}

// coversPush says whether the card that speaks in a chat with the owner or a briefing also speaks in the
// notification and card text the same conversation writes.
func (c *Component) coversPush(set assistantwire.ToneSet, place assistantwire.TonePlace, res assistantwire.ToneResolution) bool {
	if place.Surface != assistantwire.ToneSurfaceMainChat && place.Surface != assistantwire.ToneSurfaceBriefing {
		return false
	}
	place.Surface = assistantwire.ToneSurfacePush
	push := tonecardadapt.Resolve(set, place)
	return push.Card != nil && push.Card.ID == res.Card.ID
}

// HasCards says whether the current set holds a card.
func (c *Component) HasCards(ctx context.Context) bool { return len(c.current(ctx).Cards) > 0 }

// Revision is the current revision, 0 before the first save.
func (c *Component) Revision(ctx context.Context) assistantwire.ToneRevision {
	return c.current(ctx).Revision
}

// Current is revision rev, or the current one (read afresh) when rev is 0.
func (c *Component) Current(ctx context.Context, rev assistantwire.ToneRevision) (assistantwire.ToneSet, error) {
	store := c.host.Store()
	switch {
	case store == nil:
		return assistantwire.ToneSet{}, errUnavailable()
	case rev < 0:
		return assistantwire.ToneSet{}, toneInvalid("revision must not be negative")
	case rev > 0:
		set, err := store.At(ctx, rev)
		if errors.Is(err, tonecardstore.ErrNotFound) {
			return assistantwire.ToneSet{}, notFound(rev)
		}
		return set, err
	}
	set, err := store.Current(ctx)
	if err != nil {
		return assistantwire.ToneSet{}, err
	}
	c.mu.Lock()
	c.keep(set, c.host.Now())
	c.mu.Unlock()
	return set, nil
}
