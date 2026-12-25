package agents

import (
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The row of an Orca bot (docs/integrations/orca.md "Bots found on a computer", #41188). The manager reads every
// computer's bots in one roster (extmgr/orcabots.go), and a source bound to a bot makes its row from what was read last:
// a list asks no computer, and what is decided about a bot (its status, its words as one line) is decided here for every
// client.

// BotLookup is what the manager last read of a bot on a computer. ok is false for one it has not read yet; reachable is
// false while the bot's computer is away or its Orca does not run. machineName is "" when unknown.
type BotLookup func(machineID, botID string) (bot proto.OrcaBot, machineName string, reachable, ok bool)

// UseLookup has the sources made from now on take their rows from what was read last.
func (r *BotRegistry) UseLookup(last BotLookup) { r.last = last }

// row is the bot's row as last read; ok is false for a source bound to a session and for a bot not read yet, which ask
// the computer.
func (s *BotSource) row() (row Session, ok bool) {
	if s.reg.BotID == "" || s.last == nil {
		return Session{}, false
	}
	b, machineName, reachable, ok := s.last(s.reg.MachineID, s.reg.BotID)
	if !ok {
		return Session{}, false
	}
	row = Wrap(s.Name(), AgentSession{SessionKey: BotSessionKey, AccountID: s.reg.ID, Provider: "bot", Title: s.reg.Title,
		Kind: "bot", RankTimeMs: b.LastActiveMs, PreviewText: botLine(b.LastSaid),
		// Its Home Chat runs in a workspace the computer lists: what agentbot.send asks for.
		CanSend: reachable && b.Folder != ""}, "")
	row.Bot = &proto.SessionBot{MachineID: wireids.MachineID(s.reg.MachineID), MachineName: machineName, SessionID: b.SessionID, Agent: b.Agent,
		AgentLabel: b.AgentLabel, Purpose: botLine(b.Specialty), Status: botStatus(b, reachable), NeedsYou: b.NeedsYou, OpenItems: b.Open}
	if b.NeedsYou > 0 {
		row.Bot.Ask = botLine(b.Ask)
	}
	return row, true
}

// reportsChanges: the manager tells the service of every change of a row it makes this way (Service.Updated), so the poll
// has none to find.
func (s *BotSource) reportsChanges() bool {
	_, ok := s.row()
	return ok
}

// errBotAway is a bot's status while its row says unavailable.
var errBotAway = fail(http.StatusBadGateway, "agents: bot is unavailable")

// botStatus is what a bot is doing: the first of proto's bot statuses that holds. An item waiting on the owner and a
// chat of the bot's that waits for an approval or an answer both need them.
func botStatus(b proto.OrcaBot, reachable bool) proto.BotStatus {
	switch {
	case !reachable || b.HomeSessionID == "":
		return proto.BotUnavailable
	case b.NeedsYou > 0 || b.State == proto.StatusBlocked:
		return proto.BotNeedsYou
	case b.State == proto.StatusWorking:
		return proto.BotWorking
	case b.Paused:
		return proto.BotPaused
	}
	return proto.BotIdle
}

// botLineMax is how long a bot's words get in its row.
const botLineMax = 200

// botLine is text as one plain line, without its Markdown marks; "" for a reply that only says there is nothing to say.
func botLine(text string) string {
	if SilentReply(text) {
		return ""
	}
	return textfmt.Clip(textfmt.OneLine(textfmt.PushText(text)), botLineMax)
}

// SilentReply: a bot's reply has no words, or only Orca's for having nothing to say. Refs #41190: that one is
// transcript.ReadOrcaReply's to tell, once it is on main.
func SilentReply(text string) bool {
	text = strings.TrimSpace(text)
	return text == "" || text == "NO_REPLY"
}
