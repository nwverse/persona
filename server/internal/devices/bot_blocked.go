package devices

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/devices/heldstore"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A bot whose folder a rule of its computer's blocks is handled in the app it runs in alone (#51007, docs/protocol/protocol.md "A
// bot in a blocked folder"). The node refuses what is asked of its chats, and so does the manager, by its own copy of the rules:
// at once when a rule is set, for a computer that is away, and for an older node. Its chats are in no list then, so what the
// manager goes by is what it knows of the computer's chats from before (bot_chats.go).

// blocksFolder: a rule of the computer's blocks folder, which is false while the rules cannot be read. With folder "" it says
// whether one may block any, which is true then: what the computer itself said of a bot stands.
func (m *Machine) blocksFolder(ctx context.Context, folder string) bool {
	patterns, err := m.blockingRules(ctx)
	if folder == "" {
		return err != nil || len(patterns) > 0
	}
	return m.folderMatches(folder, patterns)
}

// blockingRules are the patterns of the computer's rules that block.
func (m *Machine) blockingRules(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, blockedAgentDirsWait)
	defer cancel()
	rules, err := m.hiddenAgentDirs(ctx)
	return proto.BlockedAgentDirPatterns(rules), err
}

// folderMatches: one of patterns covers folder there. As long as the computer has not said where its home is, one that may cover it does:
// it has been away since this manager started.
func (m *Machine) folderMatches(folder string, patterns []string) bool {
	m.mu.Lock()
	home, real := m.info.Home, m.info.HomeReal
	m.mu.Unlock()
	if home == "" {
		return proto.DirPatternMayMatch(folder, patterns)
	}
	return proto.DirPatternMatchedOn(folder, home, real, patterns) != ""
}

// BlocksAgentFolder is blocksFolder for the computer id, for what the manager keeps of its bots (agents.BlocksFolder).
func (d *Devices) BlocksAgentFolder(id, folder string) bool {
	m := d.machineByID(id)
	return m != nil && m.blocksFolder(context.Background(), folder)
}

// blockedBotChat: session is a chat of a bot in a blocked folder, as far as it is known here, or of one that its computer says is blocked.
func (m *Machine) blockedBotChat(ctx context.Context, session string) bool {
	if session == "" || !m.blocksFolder(ctx, "") {
		return false
	}
	c := m.knownBotChats(ctx)
	return slices.ContainsFunc(c.folders(session), func(folder string) bool { return folder != "" && m.blocksFolder(ctx, folder) }) || m.saidBlocked(ctx, c.bot(session).ID)
}

// The computer's word that a bot is blocked (proto.OrcaBot.Blocked) is about the whole bot, by its id, and never about one chat. It knows more
// than can be seen here: where a bot lives while its Home Chat is not listed, as one without a message is not, which the roster does not say then,
// and where a link leads. The word is kept with the rules that the computer went by, as each of them may be the reason. It holds while one of
// those stands, for a computer that is away too. A rule that was not there then does not count, so a later one does not bring an old word back.
// When the roster itself says where the bot lives and a rule blocks that folder, no word is needed: that goes by the rules of now alone. Where it
// was known to live before does not do, as it may have moved. The rules of then are ruled out once the computer knows where the bot lives and
// finds it not blocked (freeBot).

// freeBot: bot, of a roster, is not blocked, and its computer knew where it lives when it said so. Without blocked alone it may not: it says the
// same of a bot that it cannot find, as after a restart, and an older one does not know the field. But while it goes by a rule it names a Home
// Chat only when it knows where that runs and no rule blocks it, and withholds it otherwise (orcahost.BlocksChats). That shows when it went by
// the question (bound, proto.OrcaBotRoster.Bound). Two are named whatever the rules say: one that the manager binds (binds), of which the Persona
// session is withheld all the same, and one that the computer goes on listing (kept, nil while nobody knows which those are). With the folder that
// it runs in those count as well.
func freeBot(bot proto.OrcaBot, bound bool, binds []proto.OrcaRef, kept *[]string) bool {
	switch {
	case bot.Blocked, !bound, bot.HomeSessionID == "", bot.HomeSessionID == proto.OrcaHomeWithheld:
		return false
	case bot.Folder != "":
		return true
	case bot.SessionID != "":
		return kept != nil && !slices.Contains(*kept, bot.SessionID.String())
	}
	return !slices.Contains(binds, bot.HomeSessionID)
}

// toldList is a list that the computer goes by: is is the one that it has confirmed, nil while that is not known, as from the moment that it is
// told another one, telling, until it has answered, and was the one before that. adrift are those that it was told in calls which were given up
// on: it may still take one of them up, after a later one too, as nothing there keeps two calls in order. A new connection starts anew. The mutex
// of botChats guards it.
type toldList struct {
	is, was, telling *[]string
	adrift           [][]string
}

// tells notes that the computer is about to be told list, nil when that could not be read: it keeps the one that it has then, and nobody knows which.
func (l *toldList) tells(list []string) (telling *[]string) {
	l.is, l.was, l.telling = nil, l.is, &list
	return l.telling
}

// told notes how it went to tell it telling, which says nothing any more once it has been told another one since.
func (l *toldList) told(telling *[]string, err error) {
	switch {
	case l.telling != telling:
	case errors.Is(err, rpc.ErrNotSent):
		l.is = l.was
	case *telling == nil:
	case err == nil:
		l.is = telling
	default:
		l.adrift = append(l.adrift, *telling)
	}
}

// only is was, which the computer went by at some time, when it has gone by that ever since and cannot go by another one now; else nil.
func (l *toldList) only(was *[]string) *[]string {
	if was == nil || was != l.is || slices.ContainsFunc(l.adrift, func(list []string) bool { return !slices.Equal(list, *was) }) {
		return nil
	}
	return was
}

// tellsNode notes what params, those of a node.configure that goes now, tell the computer of the rules that block and of the sessions that it goes
// on listing. The function answered takes how that went. Those calls go one at a time (configureMu), and both are noted while this one does.
func (m *Machine) tellsNode(params map[string]any) (told func(err error)) {
	c := &m.botChats
	c.mu.Lock()
	defer c.mu.Unlock()
	telling := map[*toldList]*[]string{}
	for field, list := range map[string]*toldList{"agent_dirs_blocked": &c.rules, "keep_sessions": &c.keeps} {
		if what, tells := params[field]; tells {
			sent, _ := what.([]string) // nobody here knows what another one says
			telling[list] = list.tells(sent)
		}
	}
	return func(err error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		for list, sent := range telling {
			list.told(sent, err)
		}
	}
}

// withRulesOfNow is params, those of a node.configure, with the rules that block as they are now, when it tells them. It is asked for when the call
// goes: what was put together for one edit may be sent after the call of a later edit, and would leave the computer with the earlier rules.
func (m *Machine) withRulesOfNow(ctx context.Context, params map[string]any) map[string]any {
	if _, tells := params["agent_dirs_blocked"]; !tells {
		return params
	}
	params = maps.Clone(params)
	params["agent_dirs_blocked"] = m.blockedAgentDirsParam(ctx)
	return params
}

// connects: the computer may have come with other lists than those that it confirmed before.
func (c *botChats) connects() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rules, c.keeps = toldList{}, toldList{}
}

// heardOf notes what the computer's roster says of bot when it went by rules: that it is blocked, in a folder that the roster has and they block
// (seen) or not, or that it is free (freeBot). Anything else says nothing of the reasons. It reports whether that is new. c.mu is held.
func (c *botChats) heardOf(bot proto.BotID, blocked, seen, free bool, rules []string) bool {
	was := c.book.Blocked[bot]
	now := was
	switch {
	case blocked && seen:
		now = nil
	case blocked:
		now = rules
	case free:
		now = slices.DeleteFunc(slices.Clone(was), func(rule string) bool { return slices.Contains(rules, rule) })
	}
	if slices.Equal(was, now) {
		return false
	}
	if c.changed = true; len(now) == 0 {
		delete(c.book.Blocked, bot)
		return true
	}
	if c.book.Blocked == nil {
		c.book.Blocked = map[proto.BotID][]string{}
	}
	c.book.Blocked[bot] = now
	return true
}

// saidBlocked: the computer said that bot is blocked, and one of the rules that may be the reason stands. Rules that cannot be read lift nothing.
func (m *Machine) saidBlocked(ctx context.Context, bot proto.BotID) bool {
	c := m.knownBotChats(ctx)
	c.mu.Lock()
	reasons := c.book.Blocked[bot] // replaced as a whole
	c.mu.Unlock()
	if len(reasons) == 0 {
		return false
	}
	rules, err := m.blockingRules(ctx)
	return err != nil || slices.ContainsFunc(reasons, func(rule string) bool { return slices.Contains(rules, rule) })
}

// BlockedBotChat is blockedBotChat for the computer id, and whose chat it is, the zero bot when that is not known; folder is where the
// chat runs when that is known otherwise, as from a card.
func (d *Devices) BlockedBotChat(id, session, folder string) (proto.BotRef, bool) {
	m := d.machineByID(id)
	if m == nil {
		return proto.BotRef{}, false
	}
	return m.knownBotChats(context.Background()).bot(session), m.blockedBotChat(context.Background(), session) || folder != "" && m.blocksFolder(context.Background(), folder)
}

// BlockedBotChats are all such chats of the computer id. A chat the computer lists no more is one too: its archive record or a held
// message still makes a row of it. A held message that the block ended says so itself, which counts while nobody has said whose chat it is.
func (d *Devices) BlockedBotChats(id string) (sessions []string) {
	m, ctx := d.machineByID(id), context.Background()
	if m == nil || !m.blocksFolder(ctx, "") {
		return nil
	}
	blocks, said := map[string]bool{"": false}, map[proto.BotID]bool{} // a folder and a bot have many chats
	m.knownBotChats(ctx).each(func(session string, bot proto.BotID, folders ...string) {
		if _, known := said[bot]; !known {
			said[bot] = m.saidBlocked(ctx, bot)
		}
		if said[bot] || slices.ContainsFunc(folders, func(folder string) bool {
			if _, known := blocks[folder]; !known {
				blocks[folder] = m.blocksFolder(ctx, folder)
			}
			return blocks[folder]
		}) {
			sessions = append(sessions, session)
		}
	})
	for _, session := range d.heldEndedByBlock(id) {
		if m.knownBotChats(ctx).folders(session) == nil {
			sessions = append(sessions, session)
		}
	}
	return sessions
}

// heldEndedByBlock are the sessions of machine with a held message that heldBlock, or the refusal of a try, ended.
func (d *Devices) heldEndedByBlock(machine string) (sessions []string) {
	h, reason := &d.held, i18n.T(i18n.Default, "rpc-errors.bot_blocked")
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.rows[machine] {
		if r.State == heldstore.HeldFailed && r.Error == reason {
			sessions = append(sessions, r.SessionID)
		}
	}
	return sessions
}

// refuseBlockedBot refuses a call about such a chat, before anything of it goes to the node or is kept to go later. One about a session that
// nobody is given as nobody knows whose it is is answered as for one that is not there (refuseUnknownOwner).
func (m *Machine) refuseBlockedBot(ctx context.Context, method string, params any) error {
	if !proto.RefusedForBlockedBot(method) || !m.blocksFolder(ctx, "") {
		return nil
	}
	if slices.ContainsFunc(proto.SessionsOfCall(params), func(session string) bool { return m.blockedBotChat(ctx, session) }) {
		return proto.BotBlockedRefusal(i18n.T(i18n.From(ctx), "rpc-errors.bot_blocked"))
	}
	for _, session := range proto.SessionsOfCall(params) {
		if err := m.refuseUnknownOwner(ctx, session); err != nil {
			return err
		}
	}
	return nil
}

// heldBlock ends the wait of the messages held for the chats of machine's bots that are blocked now: they go neither when the
// computer is back nor when the rule is lifted, but when the owner says so (HeldRetry). One that may have arrived stays one that
// may have.
func (d *Devices) heldBlock(ctx context.Context, m *Machine) {
	h, machine := &d.held, m.cfg.ID
	h.mu.Lock()
	var waiting []heldRow
	for _, r := range h.rows[machine] {
		if r.State == heldstore.HeldWaiting && !r.taken() {
			waiting = append(waiting, *r)
		}
	}
	h.mu.Unlock()
	st, changed := d.heldStore(), false
	for _, r := range waiting {
		if st == nil || !m.blockedBotChat(ctx, r.SessionID) {
			continue
		}
		failure, reason := heldstore.HeldRefused, i18n.T(i18n.Default, "rpc-errors.bot_blocked")
		if r.Failure == heldstore.HeldUnclear {
			failure, reason = heldstore.HeldUnclear, ""
		}
		sctx, cancel := heldStoreCtx(ctx)
		ok, err := st.SettleHeldOperation(sctx, r.Seq, heldstore.HeldWaiting, heldstore.HeldFailed, failure, reason)
		cancel()
		if err != nil {
			d.logf("[%s] %s: a held message for a blocked bot not ended: %v", machine, r.SessionID, err)
			continue // refused when it is about to go
		}
		if !ok {
			d.heldSync(ctx, machine, r.Seq) // it went meanwhile, or the owner changed it
			continue
		}
		h.mu.Lock()
		if row := h.rowLocked(machine, r.Seq); row != nil && row.State == heldstore.HeldWaiting {
			row.State, row.Failure, row.Error, changed = heldstore.HeldFailed, failure, reason, true
		}
		h.mu.Unlock()
	}
	if changed {
		d.heldChanged(machine)
	}
}
