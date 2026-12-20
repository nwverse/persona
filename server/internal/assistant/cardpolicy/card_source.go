package cardpolicy

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// cardSessionPrefix is the shortest session prefix that names a card's source: interaction_answer takes a "session id
// or 8-char prefix", and the supervision messages show a card's session by its first eight characters.
const cardSessionPrefix = 8

// NamesCardSource reports whether the machine and session of an interaction_answer call name the source of card ix
// the way the tool names an agent: session is the card's session id or a prefix of it at least eight characters long,
// and machine, when given, is the card's computer by its id or its name. machineID turns either into the id the
// manager keeps, and the card's own machine too. A card with no session has no source to name.
func NamesCardSource(ix proto.Interaction, machine, session string, machineID func(string) string) bool {
	session, machine = strings.TrimSpace(session), strings.TrimSpace(machine)
	if ix.SessionID == "" || session != ix.SessionID && (len(session) < cardSessionPrefix || !strings.HasPrefix(ix.SessionID, session)) {
		return false
	}
	return machine == "" || machineID(machine) == machineID(ix.MachineID)
}
