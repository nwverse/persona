package node

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func init() { nodeRPC(assistantwire.DeviceChannelStart, (*Node).startChannelTurn) }

func (n *Node) startChannelTurn(ctx context.Context, req assistantwire.ChannelStartRequest) (any, error) {
	return n.channelStarts.call(ctx, req, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return n.handleMethod(ctx, "assistant.send", raw)
	})
}

// A channel starts through a dedicated method so an older node cannot silently
// ignore a replay guard. The epoch fences retries across a node restart. Within
// an epoch, keep the actual returned session, including runtimes that name
// their own sessions. The book retains receipts only, never a prompt.
type channelStartBook struct {
	mu       sync.Mutex
	epoch    string
	receipts map[assistantwire.ChannelStartID]*channelStartReceipt
}

type channelStartReceipt struct {
	done   chan struct{}
	result any
	err    error
}

func (b *channelStartBook) call(ctx context.Context, req assistantwire.ChannelStartRequest, start func(context.Context, json.RawMessage) (any, error)) (any, error) {
	b.mu.Lock()
	if b.epoch == "" {
		b.epoch = newUUID()
		b.receipts = make(map[assistantwire.ChannelStartID]*channelStartReceipt)
	}
	if req.ID == "" && req.Epoch == "" && len(req.Params) == 0 {
		epoch := b.epoch
		b.mu.Unlock()
		return assistantwire.ChannelStartResult{Epoch: epoch}, nil
	}
	if req.Epoch != b.epoch {
		b.mu.Unlock()
		return nil, &rpc.Error{Code: assistantwire.CodeChannelStartEpoch, Message: "the channel start receipt belongs to a different node process"}
	}
	if !validID(string(req.ID)) {
		b.mu.Unlock()
		return nil, errors.New("invalid channel start id")
	}
	if prior := b.receipts[req.ID]; prior != nil {
		b.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-prior.done:
			return prior.result, prior.err
		}
	}
	var input struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(req.Params, &input) != nil || input.SessionID != "" {
		b.mu.Unlock()
		return nil, errors.New("a channel start requires a new conversation")
	}
	receipt := &channelStartReceipt{done: make(chan struct{})}
	b.receipts[req.ID] = receipt
	b.mu.Unlock()

	// Losing the manager's connection should not throw away the node's answer.
	attempt, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer cancel()
	receipt.result, receipt.err = start(attempt, req.Params)
	b.mu.Lock()
	var refusal *rpc.Error
	if receipt.err != nil && (receipt.err.Error() == assistantwire.ConfigDirClaudeOnly ||
		errors.As(receipt.err, &refusal) && refusal.Code == proto.CodeNodeOutdated) {
		delete(b.receipts, req.ID) // startOn can retry these preflight refusals without a profile
	}
	close(receipt.done)
	b.mu.Unlock()
	return receipt.result, receipt.err
}
