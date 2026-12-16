package autocompact

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

type auditHost interface {
	AuditWaits(context.Context, string, string, string)
}

type auditStore interface {
	UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
}

// A transcript notice is only a boundary. The runtime may deliberately
// replace summary text with a fixed notice. Read only its handoff summary.
func (c *Component) audit(ctx context.Context, ref maincompact.Ref, h auditHost, since time.Time) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	items, err := (bookHost{c}).ProbeItems(ctx, ref, maincompact.ItemsLimit)
	if err != nil || !maincompact.HasBoundary(items, since) {
		return
	}
	var answer struct {
		Summary string `json:"summary"`
	}
	if c.host.Call(ctx, ref.Machine(), assistantwire.DeviceAssistantHandoff, map[string]any{"session_id": ref.Session(), "skip_background": true}, &answer) != nil || ctx.Err() != nil || !truth.ClaimsWait(answer.Summary) {
		return
	}
	h.AuditWaits(ctx, ref.Machine(), ref.Session(), answer.Summary)
}

// Correct reserves the digest under a row lock across concurrent probes and
// restarts. Release only our own reservation on a failed relay admission.
func Correct(ctx context.Context, store any, waits truth.Projection, machine, sid, summary, language string, queue func(string, string) error) {
	st, ok := store.(auditStore)
	if !ok || ctx.Err() != nil || !waits.Unsupported(summary) {
		return
	}
	scope := fmt.Sprintf("assistant.compact_wait.%x", sha256.Sum256([]byte(machine+"/"+sid)))
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(scope+summary)))
	raw, _ := json.Marshal(key)
	claimed := false
	var previous json.RawMessage
	_, err := st.UpdateSetting(ctx, scope, func(current json.RawMessage) (json.RawMessage, error) {
		claimed = string(current) != string(raw)
		if !claimed {
			return nil, nil
		}
		previous = current
		return raw, nil
	})
	if err != nil || !claimed {
		return
	}
	if ctx.Err() == nil && queue(key, prompts.RenderWaitCorrection(language)) == nil {
		return
	}
	retry, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_, _ = st.UpdateSetting(retry, scope, func(current json.RawMessage) (json.RawMessage, error) {
		if string(current) != string(raw) {
			return nil, nil
		}
		if len(previous) == 0 {
			return json.RawMessage("null"), nil
		}
		return previous, nil
	})
}
