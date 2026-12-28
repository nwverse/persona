package hub

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A node can report before its runtime attaches. Bridge that race once for
// metadata reads, before the client starts its multi-second failure backoff.
func (m *Machine) readInputIndex(ctx context.Context, params map[string]any, allowRetry bool) (proto.UserInputIndex, error) {
	var index proto.UserInputIndex
	err := m.call(ctx, "session.items", params, &index)
	if err == nil || !allowRetry || !m.awaitInputRuntime(ctx, err) {
		return index, err
	}
	var fresh proto.UserInputIndex
	err = m.call(ctx, "session.items", params, &fresh)
	return fresh, err
}

func (m *Machine) awaitInputRuntime(ctx context.Context, err error) bool {
	const grace = 120 * time.Millisecond
	var refusal *rpc.Error
	if time.Until(m.indexWarmUntil) <= grace || !errors.As(err, &refusal) || refusal.Code != "runtime_away" {
		return false
	}
	var detail struct {
		Delivered string `json:"delivered"`
		Reason    string `json:"reason"`
	}
	if json.Unmarshal(refusal.Data, &detail) != nil || detail.Delivered != "none" || detail.Reason != "" {
		return false // includes quarantined runtimes and unknown delivery
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(grace):
		return ctx.Err() == nil && time.Now().Before(m.indexWarmUntil)
	}
}
