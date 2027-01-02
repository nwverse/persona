package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startreceipt"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// reviewSeat is a connection as a Codex review sees it: it can ask the user there, and have the start it holds up go on
// there. The zero seat is none.
type reviewSeat struct{ n *Node }

func (s reviewSeat) connected() bool { return s.n != nil && s.n.peer != nil && s.n.peer.Err() == nil }

// takeStart has the start in pane go on under s, with session id when claimed says its old connection held it.
func (s reviewSeat) takeStart(ref *startflow.Handover, pane, id string, claimed bool) (*Node, error) {
	if claimed && !s.n.panes.Claim(pane, id) {
		return nil, startreceipt.UnknownOutcome()
	}
	ref.Transfer(s.n.startCommit())
	return s.n, nil
}

// reviewSeat is where a review of n's is asked now: on n while its hub is there, else on the connection that serves by
// then.
func (n *Node) reviewSeat() reviewSeat {
	own := reviewSeat{n}
	if own.connected() || n.reviews == nil {
		return own
	}
	next, _ := n.reviews.Serving()
	return next
}

// joinReviews: n begins. Reviews that outlive their connection go to it once its state has loaded (takeReviews), until
// it ends (stopReviews).
func (n *Node) joinReviews() {
	if n.reviews != nil {
		n.reviews.Begin(reviewSeat{n})
	}
}

func (n *Node) takeReviews() {
	if n.reviews != nil {
		n.reviews.Loaded(reviewSeat{n})
	}
}

func (n *Node) stopReviews() {
	if n.reviews != nil {
		n.reviews.End(reviewSeat{n})
	}
}

func (p reviewSite) Ask(ctx context.Context, ix proto.Interaction) proto.Resolution {
	n := p.n
	res, ok, err := nodeassistant.AskResumableWith(ctx, ix, n.processes.Resident() != nil, time.Until(ix.ExpiresAt), nodeclient.ResumeRetry, time.Now,
		func(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
			if seat := n.reviewSeat(); seat.connected() {
				return seat.n.askOnce(ctx, ix)
			}
			return proto.Resolution{}, false, hooks.ErrDisconnected
		}, func(err error) bool { return errors.Is(err, hooks.ErrDisconnected) }, nil)
	if err != nil || !ok {
		return proto.Resolution{Dismiss: true}
	}
	return res
}
