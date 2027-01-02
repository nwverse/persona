package channelpace

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
)

// NewLarkMirror carries the shared live guards into a native Lark mirror retry. The module owns retries and transport;
// this closure owns Core's quiet-turn, push-ledger and current-turn checks. A scheduled group keeps its MayBeMain
// guard. A space topic is not a scheduled group, but its retries still consult the recent-push ledger.
func NewLarkMirror(p NotifyPort, machine, session, label string, main, group, spaceTopic bool, answer, turn string,
	mayBeMain func(context.Context) bool) assistantwire.LarkMirror {
	m := assistantwire.LarkMirror{
		SessionRef: assistantwire.SessionRef{MachineID: machine, SessionID: session},
		Main:       main,
		Label:      label,
		StillDue: func(ctx context.Context, pushes bool) bool {
			if group && mayBeMain != nil && mayBeMain(ctx) || p.QuietTaskTurn(ctx, machine, session) {
				return false
			}
			if pushes && (!group || spaceTopic) && p.PushedLately(channel.Feishu, machine, session) {
				return false
			}
			_, current, last, ok := p.LastTurn(ctx, machine, session)
			return ok && current == answer && last == turn
		},
	}
	return m
}
