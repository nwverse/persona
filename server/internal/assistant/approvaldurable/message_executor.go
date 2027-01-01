// Persona: layer application

package approvaldurable

import (
	"context"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/proto"
)

// messageExecutor is the message-send family's execution/discard executor. The
// port and discard recorder are fetched at call time so constructing the Host
// never initializes root components.
type messageExecutor struct {
	p        MessageSendPort
	recorder func() DiscardRecorder
}

// NewMessageExecutor builds the message-send executor.
func NewMessageExecutor(p MessageSendPort, recorder func() DiscardRecorder) MessageExecutor {
	return messageExecutor{p: p, recorder: recorder}
}

func (m messageExecutor) ExecuteMessageSend(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	return (MessageSendFlow{}).ExecuteDurable(m.p, ctx, d, r)
}

func (m messageExecutor) DiscardMessageSend(ctx context.Context, d approvalops.Durable, status string) {
	if m.recorder != nil {
		if recorder := m.recorder(); recorder != nil {
			recorder.RecordCardDiscarded(DurableMessageSendEventID(d), status)
		}
	}
	DiscardDurableMessageSend(m.p, ctx, d, status)
}
