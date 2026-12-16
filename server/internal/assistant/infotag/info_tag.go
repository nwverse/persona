package infotag

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/infotagcap"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Tagging information with categories (#13246, docs/assistant/health.md "Information categories"). Collecting is not
// limited: every assistant conversation is tagged, whatever track it runs in, so its information can follow its
// categories wherever it is used. A conversation's categories are its track's default categories (a floor nobody
// takes away) and what was tagged since: by the info.tag use after each turn, by an agent, or by the user, who alone
// takes one away. The categories only grow otherwise.

const (
	// TurnText bounds how much of a turn (what the user said, then the reply) is tagged.
	TurnText = 1000
	cacheMax = 4000
	// StoreTimeout bounds reading or writing one object's categories.
	StoreTimeout = 5 * time.Second
)

// Completed-turn tagging is asynchronous, so a slow model stream has time to finish without delaying the user.
var turnTimeout = time.Minute // a var so tests can compress the budget without sleeping (hooks.go)

// CategoryStore keeps the categories (assistant_info_categories).
type CategoryStore interface {
	AddInfoCategories(ctx context.Context, kind, ref string, cats []string, by, model string) error
	RemoveInfoCategories(ctx context.Context, kind, ref string, cats []string) error
	InfoCategories(ctx context.Context, kind string, refs []string) (map[string][]db.InfoCategory, error)
}

var _ CategoryStore = (*db.DB)(nil)

// Who tags a category (assistant_info_categories.by): the user is the only one who takes one away.
const (
	ByModel = "model"
	ByUser  = db.InfoCategoryByUser
)

// NoneTagged is the category kept for a conversation tagged with none: it says the conversation was tagged, and is no
// category (normalization leaves it out).
const NoneTagged = ""

// normalize is cats as the manager keeps them: known ones only, each once, in order. ok is false when one was not a
// known category (it is left out).
func (c *Component) normalize(cats []string) (out []string, ok bool) {
	known, _ := c.host.Categories()
	return infotagcap.Normalize(cats, known)
}

// CategoryState is the information categories of conversation sid (a session id, on whichever computer it runs): its
// track's default categories and the ones tagged and not taken away by the user, and whether the conversation was
// ever tagged (the store keeps a row for it, NoneTagged for none found). ok is false when they could not all be told
// (its track or the store could not be read): a use outside its track takes it then for sensitive.
func (c *Component) CategoryState(ctx context.Context, sid string) (cats []string, tagged, ok bool) {
	space, known := c.host.ConversationSpace(ctx, sid)
	return c.CategoryStateIn(ctx, sid, space, known)
}

// CategoryStateIn is CategoryState of conversation sid of track space, known telling whether its track is.
func (c *Component) CategoryStateIn(ctx context.Context, sid, space string, known bool) (cats []string, tagged, ok bool) {
	floor, registered := c.host.TrackFloor(ctx, space)
	cats = append(cats, floor...)
	ok = known && registered
	if st, durable := c.host.Store().(CategoryStore); durable && sid != "" {
		rctx, cancel := context.WithTimeout(ctx, StoreTimeout)
		rows, err := st.InfoCategories(rctx, db.InfoCategoryConversation, []string{sid})
		cancel()
		if err != nil {
			c.host.Logf("info categories: read %s: %v", sid, err)
			ok = false
		}
		for _, r := range rows[sid] {
			tagged = true
			if !r.RemovedByUser {
				cats = append(cats, r.Category)
			}
		}
	}
	cats, _ = c.normalize(cats)
	return cats, tagged, ok
}

// tagConversation adds cats to conversation sid's categories, by a tagger (model names the model, when one did): a
// category the user took away is not added back unless by is the user. Unknown categories are left out.
func (c *Component) tagConversation(ctx context.Context, sid string, cats []string, by, model string) error {
	cats, _ = c.normalize(cats)
	st, durable := c.host.Store().(CategoryStore)
	if !durable || sid == "" || len(cats) == 0 {
		return nil
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), StoreTimeout)
	defer cancel()
	return st.AddInfoCategories(wctx, db.InfoCategoryConversation, sid, cats, by, model)
}

// TurnStart starts tagging the turns of assistant conversation machine/sid that wait, now that one ended, in the
// background and within the turn's budget, when the conversation waits for that (Host.Waiting); a send joins the run.
// The turn end is counted in the store first (TurnStore), so it still waits after a restart. At most one such start
// per conversation per debounce window (throttle): turns that end inside it share the call at its end.
func (c *Component) TurnStart(ctx context.Context, machine, sid string) {
	waiting := c.host.Waiting()
	if !waiting.Has(sid) {
		return
	}
	c.noteTurnEnded(ctx, machine, sid)
	waiting.Debounce(ctx, sid, c.throttleNow(ctx).debounce, c.latest(machine, sid, turnTimeout, true))
}

// TurnSettled tags the turns of assistant conversation machine/sid that still wait once the turn that ended has
// settled, unless a send or the run its end started (TurnStart) already tagged them (shared through infotagwait), or a
// tagging of them is set to start on its own (its debounce window's end, the merged call of held background turns):
// the settle delay does not cut either short. A meeting's batch is no turn here (the root's turnEnded).
func (c *Component) TurnSettled(ctx context.Context, machine, sid string) {
	waiting := c.host.Waiting()
	if waiting.Scheduled(sid) {
		return
	}
	waiting.Resolve(ctx, sid, turnTimeout+StoreTimeout, c.latest(machine, sid, turnTimeout, true))
}

// Latest tags the turns of assistant conversation machine/sid that no tagging covered yet within timeout, for a caller
// that needs its categories now (a send): it holds nothing back. It reports whether nothing is left to tag; a turn
// that cannot be read or tagged, or a newer one at work, leaves the conversation's categories as they were and the
// conversation waiting.
func (c *Component) Latest(machine, sid string, timeout time.Duration) func(context.Context) bool {
	return c.latest(machine, sid, timeout, false)
}

// latest is Latest; hold lets it hold background turns back for one merged call.
//
// It reads every item after the seq the last tagging covered (turns.go) and tags the turns, of each what the user
// said and the reply, its first TurnText characters, mergeTurns of them a call, recording how far it got after each.
// It asks no model when the answer cannot change anything: when the conversation already carries every category, or
// the user took away what it lacks (covers); the track's default categories it carries then become its own, so it
// keeps them if they shrink. With hold, when every turn read is a background turn (background) and the owner turned
// that on (throttle), it tags nothing and holds them back (infotagwait's Defer): the conversation keeps waiting for
// every use, and its next tagging covers them: a send's, the next turn's, or one merged call once the first of them
// has waited background_minutes or mergeTurns of them wait.
func (c *Component) latest(machine, sid string, timeout time.Duration, hold bool) func(context.Context) bool {
	return func(ctx context.Context) bool {
		if _, durable := c.host.Store().(CategoryStore); !durable {
			return true
		}
		waiting := c.host.Waiting()
		sess, ok := c.host.DecoratedSession(machine, sid)
		if !ok {
			sess, ok = c.host.Session(ctx, machine, sid)
		}
		switch {
		case !ok && c.keptWaiting(ctx, sid):
			return false // its turns wait in the store: it stays waiting until its computer answers for it
		case !ok || !sess.Assistant:
			waiting.Forget(sid) // a conversation that is not tagged keeps nothing here
			return true
		case sess.Starting:
			return false // a conversation still starting is tagged at its turn's end
		case sess.Status == proto.StatusWorking:
			return false // a newer turn: tagged when it ends
		}
		rows, err := c.rows(ctx, sid)
		if err != nil {
			return false
		}
		pos, err := c.position(ctx, sid, len(rows) > 0)
		if err != nil {
			return false
		}
		if floor, ok := c.covers(ctx, sid, rows); ok {
			if err := c.keepFloor(ctx, sid, floor, rows); err != nil {
				c.host.Logf("info categories: tag %s: %v", sid, err)
				return false
			}
			through, _ := turnread.LastSeq(ctx, c.host, machine, sid)
			return c.covered(ctx, sid, max(through, pos.through), pos, true)
		}
		turns, through, more, known, err := c.read(ctx, machine, sid, pos)
		if err != nil {
			return false
		}
		if t := c.throttleNow(ctx); hold && t.skipBackground && known && !more && len(turns) < mergeTurns &&
			background(turns) && !waiting.Defer(ctx, sid, t.background, c.latest(machine, sid, turnTimeout, true)) {
			return false // held back: waiting for every use, and a send tags them now
		}
		focus := c.Focus(ctx, spaceOf(sess))
		for chunk := range slices.Chunk(turns, mergeTurns) {
			var items []proto.Item
			var texts []string
			for _, turn := range chunk {
				items = append(items, turn...)
				ask, answer := turnread.Exchange(turn)
				if text := infotagcap.TurnText(ask, answer, TurnText); text != "" {
					texts = append(texts, text)
				}
			}
			// Native transcript close only: a pre-read session status must not invent a turn identity.
			turnID, _ := transcript.LastTurnEnd(items)
			if len(texts) > 0 && !c.tagTurns(ctx, sid, strings.Join(texts, turnsSeparator), focus, timeout, turnID) {
				return false
			}
			if seq := lastSeq(items); known && seq > 0 && !c.covered(ctx, sid, seq, pos, false) {
				return false
			}
		}
		return c.covered(ctx, sid, through, pos, !more) && !more
	}
}

// turnsSeparator stands between the turns one call tags.
const turnsSeparator = "\n\n---\n\n"

// tagTurns tags text, the turns of conversation sid one call covers, within timeout and keeps what the model found.
// It reports whether that is settled: tagged, or settled with the track floor at the failure cap (infotagcap).
func (c *Component) tagTurns(ctx context.Context, sid, text string, focus []string, timeout time.Duration, turnID string) bool {
	fp, fpErr := c.host.Models().ModelFingerprint(ctx, models.PurposeInfoTag)
	answers := c.host.Answers()
	capKey := ""
	if fpErr == nil {
		_, version := c.host.Categories()
		capKey = infotagcap.Key(version, fp, strings.Join(focus, ","), text)
		if cached, ok := answers.Get(capKey); ok {
			answers.RecordSuccess(sid)
			if err := c.keepTurnTags(ctx, sid, cached); err != nil {
				c.host.Logf("info categories: tag %s: %v", sid, err)
				return false
			}
			return true // consume a successful local answer even if this sid was capped
		}
		now := c.host.Waiting().Now()
		allowed := false
		if timeout < turnTimeout {
			allowed = answers.BeforeShort(sid, fp, capKey, now)
		} else {
			allowed = answers.Before(sid, fp, capKey, now)
		}
		if !allowed {
			if turnID == "" {
				return false // no native closing identity: never turn a suppressed probe into a known floor
			}
			fails := answers.Failures(sid)
			c.host.Logf("info tag %s: failure cap after %d attempts; using the deterministic track floor", sid, fails)
			return true // settle the waiter; CategoryStateIn merges the floor without a fake model-none row
		}
	}
	var cats []string
	var err error
	if fpErr != nil {
		err = fpErr // one fingerprint snapshot; never do a second, differently-attributed model call
	} else {
		cats, err = c.tagResolved(ctx, text, focus, timeout, fp, capKey)
	}
	if err != nil && !ai.IsNotConfigured(err) {
		// A proven terminal model-unavailable answer is in the shared (provider, model) cooldown: the call was
		// not sent. Do not burn this conversation's failure streak on a global model condition (that would cap
		// every sid independently and delay recovery); leave the turn waiting so the settle path retries once
		// the cooldown's half-open probe clears. The resolve gate itself makes this a cheap local skip.
		if models.IsTerminalModelCooldown(err) {
			c.host.Logf("info tag %s: model cooldown skip: %v", sid, Failure(err))
			return false
		}
		shortDeadline := errors.Is(err, context.DeadlineExceeded) && timeout < turnTimeout
		if fpErr == nil && !shortDeadline {
			record := answers.RecordFailure
			if timeout < turnTimeout {
				record = answers.RecordShortFailure
			}
			if record(sid, fp, capKey, turnID, c.host.Waiting().Now()) {
				c.host.Logf("info tag %s: consecutive failure cap reached across turns", sid)
				return true // the cap-reaching failure itself settles the waiter with the track floor
			}
		}
		c.host.Logf("info tag %s: %v", sid, Failure(err))
		return false
	}
	if err == nil {
		if fpErr == nil {
			answers.RecordSuccess(sid)
		}
		if err := c.keepTurnTags(ctx, sid, cats); err != nil {
			c.host.Logf("info categories: tag %s: %v", sid, err)
			return false
		}
	}
	return true
}

// rows are conversation sid's category rows, removed ones included.
func (c *Component) rows(ctx context.Context, sid string) ([]db.InfoCategory, error) {
	st, _ := c.host.Store().(CategoryStore)
	rctx, cancel := context.WithTimeout(ctx, StoreTimeout)
	defer cancel()
	rows, err := st.InfoCategories(rctx, db.InfoCategoryConversation, []string{sid})
	return rows[sid], err
}

// covers reports whether a tagging of conversation sid, of rows, could add nothing: every category the manager knows
// is its track's default (floor), already tagged, or taken away by the user, which no tagger but the user adds back.
// A conversation whose track cannot be told, or a track the registry does not know, covers nothing.
func (c *Component) covers(ctx context.Context, sid string, rows []db.InfoCategory) (floor []string, covered bool) {
	space, placed := c.host.ConversationSpace(ctx, sid)
	floor, registered := c.host.TrackFloor(ctx, space)
	if !placed || !registered || sid == "" {
		return nil, false
	}
	have := slices.Clone(floor)
	for _, r := range rows {
		have = append(have, r.Category)
	}
	known, _ := c.host.Categories()
	for _, cat := range known {
		if !slices.Contains(have, cat) {
			return nil, false
		}
	}
	return floor, true
}

// keepFloor keeps the track's default categories (floor) a covered conversation sid carries as its own rows, the ones
// it does not have yet: what tagging could have found stays then if the track's defaults shrink or the conversation
// moves to another track. With none to add, a conversation never tagged gets the marker that it was (NoneTagged).
func (c *Component) keepFloor(ctx context.Context, sid string, floor []string, rows []db.InfoCategory) error {
	var add []string
	for _, cat := range floor {
		if !slices.ContainsFunc(rows, func(r db.InfoCategory) bool { return r.Category == cat }) {
			add = append(add, cat)
		}
	}
	if len(add) == 0 && len(rows) > 0 {
		return nil
	}
	return c.keepTurnTags(ctx, sid, add)
}

// keepTurnTags keeps what the model tagged of a turn of conversation sid: its categories, or that it was tagged with
// none (NoneTagged).
func (c *Component) keepTurnTags(ctx context.Context, sid string, cats []string) error {
	cats, _ = c.normalize(cats)
	if len(cats) > 0 {
		return c.tagConversation(ctx, sid, cats, ByModel, "")
	}
	st, durable := c.host.Store().(CategoryStore)
	if !durable {
		return nil
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), StoreTimeout)
	defer cancel()
	return st.AddInfoCategories(wctx, db.InfoCategoryConversation, sid, []string{NoneTagged}, ByModel, "")
}

// Focus are the categories a track's tagging looks for especially (InfoTag.Focus): its effective tag_focus (#13472)
// and its default categories, which everything from it carries anyway (the health space's focus stays health). None
// for the main space or a track the registry does not know.
func (c *Component) Focus(ctx context.Context, space string) []string {
	defaults, tagFocus, ok := c.host.TrackFocus(ctx, space)
	if !ok {
		return nil
	}
	focus, _ := c.normalize(append(slices.Clone(defaults), tagFocus...))
	return focus
}

// Failure says why tagging failed, never the text: unconfigured, paused, timeout or the error.
func Failure(err error) string {
	switch {
	case ai.IsNotConfigured(err):
		return "no model set up"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	}
	var paused *ai.PausedError
	if errors.As(err, &paused) {
		return "model paused"
	}
	return err.Error()
}

// Tag tags text with the information categories it carries, by the info.tag use; timeout bounds the model's call
// alone, not reading which model it is. Answers are kept by the text, the focus and the model, so the same text is
// tagged once.
func (c *Component) Tag(ctx context.Context, text string, focus []string, timeout time.Duration) ([]string, error) {
	return c.tagResolved(ctx, text, focus, timeout, "", "")
}

func (c *Component) tagResolved(ctx context.Context, text string, focus []string, timeout time.Duration, fp, key string) ([]string, error) {
	focus, _ = c.normalize(focus)
	known, version := c.host.Categories()
	var err error
	if fp == "" {
		fp, err = c.host.Models().ModelFingerprint(ctx, models.PurposeInfoTag)
		if err != nil {
			return nil, err
		}
	}
	if key == "" {
		key = infotagcap.Key(version, fp, strings.Join(focus, ","), text)
	}
	answers := c.host.Answers()
	if cats, ok := answers.Get(key); ok {
		return cats, nil
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	// An answer naming a category the manager does not know keeps the known ones.
	cats, err := infotagcap.TagInfoWith(cctx, c.host.Models().PurposeModel(models.PurposeInfoTag), text, focus, known)
	cancel()
	if err != nil {
		return nil, err
	}
	answers.Put(key, cats, cacheMax)
	return cats, nil
}
