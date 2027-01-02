package devices

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The rest of the archive: records that name neither an app nor a bot, of sessions that work in a folder no rule blocks. One may still be a
// chat of a bot whose own folder is blocked, and only its computer knows (sessions.bots). There can be thousands, nearly all of them ordinary
// sessions, so they are not asked about like the others (unansweredBotChats): only while a bot is blocked there, when nothing else is to be
// asked, a batch at a time, and each once in a while, however often the computer connects or its bots change. That the computer has no word
// of a session is not that it is nobody's. It says only that there is no use in asking again soon, and is forgotten.

const (
	// restBatch is how many are asked about at once, some 20 KB of ids.
	restBatch = 500
	// restMost bounds those that are asked about, and what is kept of it: the records that changed last. A computer's book of chats has far
	// fewer (300).
	restMost = 10_000
	// restNoWord is how long the computer is not asked again about a session that it had no word of, and the longest that it is left alone
	// after it did not answer.
	restNoWord = time.Hour
	// restWait bounds the wait for an answer, as what cannot wait is asked about after it.
	restWait = 10 * time.Second
	// restNews is how soon it is asked again about one that it knew, when its bots have changed since: such a chat can be given to a bot.
	restNews = time.Minute
)

// restAnswer is when the computer answered about a session, whether it knew it, and when the session's record had last changed.
type restAnswer struct {
	at, changed time.Time
	known       bool
}

// restAsks is what is known of asking a computer about the rest of its archive, in memory alone. It belongs to botChats and its lock.
type restAsks struct {
	// changed are the sessions of the rest, with when their record last changed, as LearnBotChats was given them last.
	changed map[string]time.Time
	// answers are the computer's, of the program that it ran then: another may know more. A question it did not answer leaves none.
	answers map[string]restAnswer
	program string
	// news is when the computer last connected or said that its bots changed. quiet: until then nothing was to be asked, but for news.
	news, quiet time.Time
	// failed counts the questions in a row that it did not answer, and after is when the next may go.
	failed int
	after  time.Time
	// blocked: the computer's last roster has a bot as blocked. homes are the folders that all of its bots live in there, to be held against
	// the rules of now.
	blocked bool
	homes   []string
}

// take has the rest be changed. What was answered about sessions that it no longer has is let go of.
func (r *restAsks) take(changed map[string]time.Time) {
	r.changed, r.quiet = changed, time.Time{}
	maps.DeleteFunc(r.answers, func(session string, _ restAnswer) bool { _, still := changed[session]; return !still })
}

// runs notes the program that the computer runs. Another one may know more, and answer what the last one did not.
func (r *restAsks) runs(program string) {
	if r.program != program {
		r.program, r.answers, r.failed, r.after, r.quiet = program, nil, 0, time.Time{}, time.Time{}
	}
}

// tell notes that the computer connected or that its bots changed.
func (r *restAsks) tell(now time.Time) { r.news, r.quiet = now, time.Time{} }

// due: session is to be asked about now.
func (r *restAsks) due(session string, now time.Time) bool {
	was, answered := r.answers[session]
	switch {
	case !answered || !was.changed.Equal(r.changed[session]):
		return true
	case was.known:
		return r.news.After(was.at) && now.Sub(was.at) >= restNews
	}
	return now.Sub(was.at) >= restNoWord
}

// next are the sessions to ask the computer about now, at most a batch, those whose record changed last first. there are the ones that are
// asked about without waiting for this (inBlockedFolders), and settled says of which it is known whose they are.
func (r *restAsks) next(there []string, settled func(session string) bool, now time.Time) []wireids.SessionID {
	if now.Before(r.after) || now.Before(r.quiet) || len(r.changed) == 0 {
		return nil
	}
	sessions := slices.Collect(maps.Keys(r.changed))
	newest := func(a, b string) int { return cmp.Or(r.changed[b].Compare(r.changed[a]), cmp.Compare(a, b)) }
	if len(sessions) > restMost {
		slices.SortFunc(sessions, newest)
		sessions = sessions[:restMost]
	}
	urgent := make(map[string]bool, len(there))
	for _, session := range there {
		urgent[session] = true
	}
	sessions = slices.DeleteFunc(sessions, func(session string) bool {
		return urgent[session] || settled(session) || !r.due(session, now)
	})
	if len(sessions) == 0 {
		r.quiet = now.Add(restNews)
		return nil
	}
	slices.SortFunc(sessions, newest)
	var batch []wireids.SessionID
	for _, session := range sessions[:min(len(sessions), restBatch)] {
		batch = append(batch, wireids.SessionID(session))
	}
	return batch
}

// answered notes that the computer answered about sessions, and which of them it knew.
func (r *restAsks) answered(sessions []wireids.SessionID, known map[string]bool, now time.Time) {
	r.failed, r.after = 0, time.Time{}
	if r.answers == nil {
		r.answers = map[string]restAnswer{}
	}
	for _, id := range sessions {
		if changed, rest := r.changed[id.String()]; rest {
			r.answers[id.String()] = restAnswer{at: now, changed: changed, known: known[id.String()]}
		}
	}
}

// unanswered notes that the computer did not answer: it was away, was too slow, failed, or does not know the question. That says nothing of
// the sessions. The next question waits twice as long as the last one did, over a reconnect too.
func (r *restAsks) unanswered(now time.Time) {
	r.after = now.Add(min(botChatsAgain<<min(r.failed, 10), restNoWord))
	r.failed++
}

// asksRoster notes that the computer is about to be asked method, and answers what takes its answer on its way to who asked. That is noteRoster
// when it is the bots' roster, and nothing else is looked at. The extensions' manager reads that by CallNode, when the computer connects, when
// its bots change and every half minute; the hub would by Call.
func (m *Machine) asksRoster(method string, params json.RawMessage) (answered func(out json.RawMessage)) {
	if method != "agentbot.roster" {
		return func(json.RawMessage) {}
	}
	var request proto.OrcaBotRosterRequest
	_ = json.Unmarshal(params, &request) // one that cannot be read binds nothing
	c := &m.botChats
	c.mu.Lock()
	c.rosters++
	asked, rules, keeps := c.rosters, c.rules.is, c.keeps.is
	c.mu.Unlock()
	return func(out json.RawMessage) { m.noteRoster(asked, rules, keeps, request.Bound, out) }
}

// noteRoster takes from out, the computer's roster, whether a bot is blocked there, where the bots live now that a chat is known of, and which
// it says are blocked though that cannot be seen here. The first opens the questions about the rest of the archive. The others hold for the
// known chats, which are not asked about again: a bot that moved into a blocked folder takes them along, and one that moved out brings those
// back that did not work there. It says of no session whose it is. A computer whose Orca does not run says nothing, and a bot that the roster
// does not have is what it was last known to be, as is where one lives that it has without a folder.
//
// asked is the how many-th roster it is, rules and keeps what the computer went by when it was asked for, and binds the chats that the question
// named. One that comes after a later one says nothing any more. What it says of a block counts only for the rules of now, when the computer has
// gone by them all the while: it is asked again once it has been told others. That a bot is free counts only when it cannot go by others either.
func (m *Machine) noteRoster(asked int, rules, keeps *[]string, binds []proto.OrcaRef, out json.RawMessage) {
	var roster proto.OrcaBotRoster
	if json.Unmarshal(out, &roster) != nil || !roster.Running {
		return
	}
	ctx := context.Background()
	c, blocked, homes := m.knownBotChats(ctx), false, []string(nil)
	now, err := m.blockingRules(ctx)
	word := rosterWord{rules: now}
	for _, bot := range roster.Bots {
		blocked = blocked || bot.Blocked
		if bot.Folder != "" {
			homes = append(homes, bot.Folder)
		}
		word.bots = append(word.bots, botWord{id: proto.BotID(bot.BotID), home: bot.Folder, blocked: bot.Blocked, seen: bot.Folder != "" && m.folderMatches(bot.Folder, now)})
	}
	c.mu.Lock()
	if asked < c.heard {
		c.mu.Unlock()
		return
	}
	c.heard = asked
	news := blocked != c.rest.blocked || !slices.Equal(homes, c.rest.homes)
	c.rest.blocked, c.rest.homes = blocked, homes
	word.sure = err == nil && rules != nil && rules == c.rules.is && slices.Equal(*rules, now)
	rules, keeps = c.rules.only(rules), c.keeps.only(keeps)
	for i, bot := range roster.Bots {
		word.bots[i].free = rules != nil && freeBot(bot, roster.Bound, binds, keeps)
	}
	changed := c.hears(word) // each time: an answer from an older book may have come since the last one
	c.mu.Unlock()
	if changed {
		m.keepBotChats()
		if f := m.d.opts.HiddenAgentDirsChanged; f != nil && m.blocksFolder(ctx, "") {
			go f(m.cfg.ID) // the rows are told anew; who asked for the roster does not wait for that
		}
	}
	if news {
		m.askBotChats(false)
	}
}

// rosterWord is what a roster said of the bots when it came. What it says of a block counts when it is sure, and for rules.
type rosterWord struct {
	bots  []botWord
	rules []string
	sure  bool
}

// botWord is that of a bot: home is "" when the roster does not say it, and the others are as heardOf has them.
type botWord struct {
	id                  proto.BotID
	home                string
	blocked, seen, free bool
}

// hears takes into the book what a roster said of the bots, and reports whether that is new. As long as what was kept is not read there, it is held
// on to as well, and heard once more on top of that (knownBotChats): that a bot is free, or has moved, takes back what was kept of it, which is not
// seen before. One that says the same as the last one is not held twice. c.mu is held.
func (c *botChats) hears(word rosterWord) (changed bool) {
	if !c.read && (len(c.early) == 0 || !reflect.DeepEqual(c.early[len(c.early)-1], word)) {
		c.early = append(c.early, word)
	}
	known := map[proto.BotID]bool{}
	for _, chat := range c.book.Chats {
		known[chat.Bot.ID] = true
	}
	for _, bot := range word.bots {
		if known[bot.id] && c.lives(bot.id, bot.home) {
			changed = true
		}
		if word.sure && bot.id != "" && c.heardOf(bot.id, bot.blocked, bot.seen, bot.free, word.rules) {
			changed = true
		}
	}
	return changed
}

// hasBlockedBot: a bot of the computer's is blocked, by its last roster or by where its bots are known to live.
func (m *Machine) hasBlockedBot(ctx context.Context) bool {
	if !m.blocksFolder(ctx, "") {
		return false
	}
	c := &m.botChats
	c.mu.Lock()
	blocked, homes := c.rest.blocked, slices.AppendSeq(slices.Clone(c.rest.homes), maps.Values(c.book.Homes))
	c.mu.Unlock()
	slices.Sort(homes)
	return blocked || slices.ContainsFunc(slices.Compact(homes), func(home string) bool { return home != "" && m.blocksFolder(ctx, home) })
}

// nextOfRest are the sessions of the rest of the archive to ask the computer about now; none unless a bot is blocked there. there are those
// that are asked about before them.
func (m *Machine) nextOfRest(ctx context.Context, there []string) []wireids.SessionID {
	if !m.hasBlockedBot(ctx) {
		return nil
	}
	c := &m.botChats
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rest.next(there, func(session string) bool {
		bot := c.book.Chats[session].Bot
		return bot != (proto.BotRef{}) && c.book.Homes[bot.ID] != ""
	}, time.Now())
}
