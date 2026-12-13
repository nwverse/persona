// Package hookreceipt joins Claude permission decisions to their synchronous tool results.
//
//persona:layer library
package hookreceipt

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Queue is local to a node. Its zero value is ready for use. PermissionRequest
// normally omits tool_use_id, so retain a digest of the original invocation,
// never its arguments. Identical calls without IDs consume one receipt each.
type Queue struct {
	mu      sync.Mutex
	pending []entry
}

type entry struct {
	session, scope, call, card, text string
	digest                           [32]byte
	until                            time.Time
}

// Save runs only after the card wins and immediately before returning allow.
func (q *Queue) Save(ix proto.Interaction, r proto.Resolution, scope, key string) {
	if !ix.CanAttachReceipt || !r.AttachReceipt || r.AnsweredBy != proto.AnsweredByAssistant || r.ReceiptMessage == "" {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	q.trim(now, "")
	for _, e := range q.pending {
		if e.session == ix.SessionID && e.card == ix.ID {
			return
		}
	}
	q.pending = append(q.pending, entry{session: ix.SessionID, scope: scope, call: ix.ToolUseID, card: ix.ID, text: r.ReceiptMessage, digest: sha256.Sum256([]byte(key)), until: now.Add(time.Hour)})
}

func (q *Queue) trim(now time.Time, session string) {
	kept := q.pending[:0]
	for _, e := range q.pending {
		if e.until.After(now) && e.session != session {
			kept = append(kept, e)
		}
	}
	clear(q.pending[len(kept):])
	q.pending = kept
}

// End discards unconsumed decisions at a turn boundary.
func (q *Queue) End(session string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.trim(time.Now(), session)
}

// Result returns context next to the result, before the next model request.
// An exact question ID survives a changed or omitted question payload.
func (q *Queue) Result(event, scope, call, key string) any {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.trim(time.Now(), "")
	digest := sha256.Sum256([]byte(key))
	for i, e := range q.pending {
		if e.scope != scope || (e.call != "" && e.call != call) || (e.call == "" && e.digest != digest) {
			continue
		}
		q.pending = append(q.pending[:i], q.pending[i+1:]...)
		return map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": event, "additionalContext": e.text}}
	}
	return nil
}

// Input canonicalizes the original arguments for both hook decisions and result matching.
func Input(raw json.RawMessage, question bool) string {
	input := string(raw)
	var v any
	if json.Unmarshal(raw, &v) == nil {
		if fields, ok := v.(map[string]any); ok && question {
			questions, hasQuestions := fields["questions"]
			clear(fields)
			if hasQuestions {
				fields["questions"] = questions
			}
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if enc.Encode(v) == nil {
			input = b.String()
		}
	}
	return input
}
