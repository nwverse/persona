package httpauth

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Allowed is the route ceiling for a credential role. Scoped, read-only and extension credentials have their own
// narrower authorizers and do not reach this fallback.
func Allowed(role, method, path string) bool {
	switch role {
	case RoleFull:
		return true
	case RoleLink:
		return method == http.MethodGet && (path == link.Path || path == link.StreamPath)
	case RoleLinkPair:
		return method == http.MethodPost && path == "/api/v1/auth/tokens"
	case RolePeer:
		return method == http.MethodGet && path == PeerPath
	case RolePeerPair:
		return method == http.MethodPost && path == PeerPairPath
	case RoleAnswer:
		return AnswerAllowed(method, path)
	}
	return false
}

// answerKey is a key the watch can press on a screen card it could not read: a menu's number, Esc, Return.
var answerKey = lazyre.New(`^([1-9]|esc|enter)$`)

// AnswerMayResolve is what an answer-only device may say to a card: pick an answer, say yes or no and why. Typing into a
// terminal, pressing more than a menu's key, filling in a card's fields and making a tool's approval stand (always) are
// for a full device. A screen card's own "don't ask again" is one of its options, and the watch shows it.
func AnswerMayResolve(r proto.Resolution) bool {
	if r.Text != "" || r.EditedText != "" || r.EditedFrom != "" || len(r.PreKeys) > 0 || r.Always || r.AlwaysAllow != nil || r.Message != "" || len(r.Values) > 0 || r.Action != "" || len(r.Content) > 0 {
		return false
	}
	return len(r.Keys) == 0 || len(r.Keys) == 1 && answerKey.MatchString(r.Keys[0])
}

// PendingCardFinder is the manager-reported card snapshot needed by the free-text answer rule.
type PendingCardFinder interface {
	Find(id string) (proto.Interaction, bool)
}

// PicksFreeText reports whether the answer picks a screen card's free-text field ("Type something"), alone or among a
// multi-select's options. That field takes text the answer-only device does not bring: the node would open the field
// and press enter on nothing (#1185). The caller checks before claiming the card so a refused answer leaves it pending.
func PicksFreeText(cards PendingCardFinder, id string, r proto.Resolution) bool {
	ix, ok := cards.Find(id) // as the manager told it (fleet_link.go)
	if !ok || ix.Dialog == nil {
		return false
	}
	d := ix.Dialog
	for _, k := range append([]string{r.Option}, r.Options...) {
		if o := d.Option(k); k != "" && o != nil && o.Kind == screen.KindTypeSomething {
			return true
		}
	}
	return false
}
