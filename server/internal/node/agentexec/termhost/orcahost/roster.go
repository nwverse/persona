package orcahost

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// What Agents → Bots shows of the computer's bots (docs/integrations/orca.md "Bots found on a computer", #41188):
// agentbot.roster's answer (BotRoster), and when the manager is told to read it again (Bridge.tellBots, tellItems).

// BotRoster answers agentbot.roster from the computer's local Orca: bots.roster for the bots and what each is for,
// bots.list for their Home Chats and what waits on the owner, worktree.ps for what their chats are doing. A current Orca
// is asked for all of that in one call each; one without bots.list is asked for each bot's chats and items. How many
// items a bot has open always takes a call per bot, so the count is remembered: a bot's items are read again while some
// wait on the owner, once one of its chats has done something, and after botItemsKeep. The zero value is ready.
type BotRoster struct {
	mu    sync.Mutex
	items map[proto.OrcaRef]botItemsRead
}

// botItemsRead is what a bot's items said when they were last read: how many waited on the owner and were open, and the
// newest change among the bot's chats then.
type botItemsRead struct {
	at            time.Time
	waiting, open int
	changed       int64
}

// botItemsKeep: an item its owner closes in Orca, or an event does, moves none of the bot's chats. It is counted anew
// after this at the latest.
const botItemsKeep = 2 * time.Minute

// botTextMax bounds the words the roster carries of a bot's reply or question, in characters.
const botTextMax = 400

// Read is the roster. sessions are the Orca chats this computer lists, Orca session → Persona session (nil: none).
// Orca not running is no bots, not a failure, and so is one that has no bots (an older one, or Bots switched off). A
// failed read of the workspaces is a failure, so what the manager knows of the bots stands; a bot whose own chats or
// items cannot be read is listed without them.
func (r *BotRoster) Read(ctx context.Context, c *orcart.Client, sessions map[string]string) (*proto.OrcaBotRoster, error) {
	bots, err := c.Bots(ctx)
	switch {
	case errors.Is(err, orcart.ErrNotRunning):
		return &proto.OrcaBotRoster{Running: false, Bots: []proto.OrcaBot{}}, nil
	case orcaNoMethod(err):
		return &proto.OrcaBotRoster{Running: true, Bots: []proto.OrcaBot{}}, nil
	case err != nil:
		return nil, agentBotRosterError(err)
	}
	list, homes, counted, err := c.BotsAtOnce(ctx)
	if err != nil && !orcaNoMethod(err) {
		return nil, agentBotRosterError(err)
	}
	trees, _, _, err := c.Worktrees(ctx, "")
	if err != nil {
		return nil, agentBotRosterError(err)
	}
	chats := botChatsOf(orcaOpenChats(trees, nil))
	for i := range bots {
		b := &bots[i]
		at := slices.IndexFunc(list, func(l proto.OrcaBot) bool { return l.BotID == b.BotID })
		if at >= 0 {
			b.HomeSessionID, b.NeedsYou, b.LastActiveMs = list[at].HomeSessionID, list[at].NeedsYou, list[at].LastActiveMs
		} else if home, title, active, err := c.BotHome(ctx, b.BotID); err == nil {
			b.HomeSessionID, b.HomeTitle, b.LastActiveMs = home, title, active
		}
		changed := chats.describe(b, homes[b.BotID], sessions)
		r.countItems(ctx, c, b, at >= 0 && counted, changed)
	}
	r.forget(bots)
	slices.SortStableFunc(bots, func(a, b proto.OrcaBot) int { return strings.Compare(a.Name, b.Name) })
	return &proto.OrcaBotRoster{Running: true, Bots: bots}, nil
}

// countItems fills in how many of b's items wait on the owner (unless counted: Orca said so for all bots) and are open,
// and the newest question that waits. changed is the newest change among the bot's chats.
func (r *BotRoster) countItems(ctx context.Context, c *orcart.Client, b *proto.OrcaBot, counted bool, changed int64) {
	r.mu.Lock()
	last, known := r.items[b.BotID]
	r.mu.Unlock()
	if counted && b.NeedsYou == 0 && known && last.waiting == 0 && last.changed == changed && time.Since(last.at) < botItemsKeep {
		b.Open = last.open
		return
	}
	items, err := c.BotItems(ctx, b.BotID)
	if err != nil {
		b.Open = max(last.open, b.NeedsYou)
		return
	}
	now := time.Now()
	waiting, ask := waitingItems(items.Items, now)
	if !counted {
		b.NeedsYou = waiting
	}
	if b.NeedsYou > 0 {
		b.Ask = textfmt.Cut(ask, botTextMax)
	}
	b.Open = items.Open
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.items == nil {
		r.items = map[proto.OrcaRef]botItemsRead{}
	}
	r.items[b.BotID] = botItemsRead{at: now, waiting: b.NeedsYou, open: b.Open, changed: changed}
}

// forget drops what is remembered of bots Orca no longer has.
func (r *BotRoster) forget(bots []proto.OrcaBot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	maps.DeleteFunc(r.items, func(id proto.OrcaRef, _ botItemsRead) bool {
		return !slices.ContainsFunc(bots, func(b proto.OrcaBot) bool { return b.BotID == id })
	})
}

// waitingItems is how many of items wait on the owner now, and the newest question among them: what it asks to decide,
// else its gist or its words. Items come newest activity first; one put off until later does not wait yet.
func waitingItems(items []proto.OrcaBotItem, now time.Time) (n int, ask string) {
	for _, it := range items {
		if it.Status != proto.OrcaItemNeedsYou || it.SnoozedUntilMs > now.UnixMilli() {
			continue
		}
		n++
		if q := it.Question; q != nil && ask == "" {
			if len(q.Decisions) > 0 {
				ask = q.Decisions[0].Question
			}
			ask = firstOf(strings.TrimSpace(ask), strings.TrimSpace(q.Gist), strings.TrimSpace(q.Text))
		}
	}
	return n, ask
}

// botChats are Orca's chats on this computer, by their Orca session and by the workspace they run in.
type botChats struct {
	bySession map[string]orcaChat
	bySpace   map[string][]orcaChat
}

func botChatsOf(chats []orcaChat) botChats {
	out := botChats{bySession: make(map[string]orcaChat, len(chats)), bySpace: map[string][]orcaChat{}}
	for _, c := range chats {
		out.bySession[c.orca] = c
		out.bySpace[c.tree.WorktreeID] = append(out.bySpace[c.tree.WorktreeID], c)
	}
	return out
}

// describe fills in what the chats say of b, whose Home Chat it names: from the Home Chat its folder, agent, last words
// and last turn, and what any chat in the bot's home folder is doing, since the runs it starts by itself are its work
// too. space is that folder's workspace, "" for the one the Home Chat is in. It answers the newest change among them.
func (chats botChats) describe(b *proto.OrcaBot, space string, sessions map[string]string) (changed int64) {
	b.SessionID = wireids.SessionID(sessions[string(b.HomeSessionID)])
	if home, ok := chats.bySession[string(b.HomeSessionID)]; ok && b.HomeSessionID != "" {
		space = home.tree.WorktreeID
		b.Folder, b.Agent = home.tree.Path, home.agent
		b.LastSaid = textfmt.Cut(home.row.LastAssistantMessage, botTextMax)
		// When the state it is in began: its last turn's end, or its start while it works. The row's own time moves with
		// Orca's notes in the chat too.
		b.LastActiveMs = max(b.LastActiveMs, cmp.Or(home.row.StateStartedAt, home.rev))
	}
	b.AgentLabel = agentLabel(b.Agent)
	for _, c := range chats.bySpace[space] {
		changed = max(changed, c.rev)
		switch status := orcaChatStatus(*c.row); {
		case status == proto.StatusBlocked:
			b.State = status
		case status == proto.StatusWorking && b.State != proto.StatusBlocked:
			b.State = status
		case b.State == "":
			b.State = proto.StatusIdle
		}
	}
	return changed
}

// tellBots has the manager read the bots again when what their chats say of them is not what it was at the last call: a
// bot's Home Chat, what its chats are doing and, once they rest, its last words. While a bot works its words change with
// every line; the manager sees them at its next look or when the bot is done. A bot that has just come to rest may have
// left its owner a question, so the bots' items are read right away and not at the next orcaBotsPoll.
func (b *Bridge) tellBots(chats []orcaChat, orcaOf map[string]string) {
	meta := b.bots.botMeta()
	if meta == nil {
		return
	}
	sessions := make(map[string]string, len(orcaOf))
	for persona, orca := range orcaOf {
		sessions[orca] = persona
	}
	all := botChatsOf(chats)
	now := make(map[string]proto.OrcaBot, len(meta.homes))
	for home := range meta.homes {
		bot := proto.OrcaBot{HomeSessionID: proto.OrcaRef(home)}
		all.describe(&bot, "", sessions)
		if bot.State == proto.StatusWorking {
			bot.LastSaid = ""
		}
		now[home] = bot
	}
	st := &b.bots
	st.mu.Lock()
	changed := !maps.Equal(st.rows, now)
	for home, bot := range now {
		if st.rows[home].State == proto.StatusWorking && bot.State != proto.StatusWorking {
			st.at = time.Time{}
		}
	}
	st.rows = now
	st.mu.Unlock()
	if changed {
		b.local.BotsChanged()
	}
}

// tellItems does the same for what only the bots' own list says: the bots there are, their names, what they are for,
// whether they are paused, and which questions wait on the owner (waiting: their keys).
func (b *Bridge) tellItems(bots []proto.OrcaBot, waiting map[string]bool) {
	var said strings.Builder
	for _, bot := range bots {
		fmt.Fprintf(&said, "%q %q %q %q %v\n", bot.BotID, bot.Name, bot.Agent, bot.Specialty, bot.Paused)
	}
	for _, key := range slices.Sorted(maps.Keys(waiting)) {
		fmt.Fprintf(&said, "%q\n", key)
	}
	st := &b.bots
	st.mu.Lock()
	changed := st.list != said.String()
	st.list = said.String()
	st.mu.Unlock()
	if changed {
		b.local.BotsChanged()
	}
}
