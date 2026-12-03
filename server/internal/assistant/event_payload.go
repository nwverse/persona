package assistant

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	eventFYIBytes         = 2 << 10
	eventExternalBytes    = 3 << 10
	eventRelayBytes       = 4 << 10
	eventA2ABytes         = 4 << 10
	eventSupervisionBytes = 8 << 10
	eventActionBytes      = 16 << 10
	eventPageBytes        = 4 << 10
	expandEventTool       = assistantwire.ExpandEventTool
	eventIDPrefix         = "event_"
)

type systemEventStore interface {
	PutSystemEventPayload(ctx context.Context, machine, session, id string, payload []byte) error
	SystemEventPayloadPage(ctx context.Context, machine, session, id string, offset, limit int) ([]byte, error)
}

type systemEvent struct {
	budget                           int
	key, title, source, status, link string
	payload, excerpt                 string
}

type expandEventInput struct {
	ID     string `json:"id"`
	Offset int    `json:"offset,omitempty"`
}

type verifiedEventCallerKey struct{}

// budgetSystemEvent only handles Manager-provided payloads. Callers keep
// transport markers and any owner-authored or actionable fields outside it.
// A failed write leaves the original delivery available for its existing retry.
func (s *Service) budgetSystemEvent(ctx context.Context, machine, session string, event systemEvent) (string, error) {
	if len(event.payload) <= event.budget {
		return event.payload, nil
	}
	machine = s.canonical(machine)
	st, ok := s.store().(systemEventStore)
	if !ok || machine == "" || session == "" {
		return "", errors.New("cannot retain system event for this conversation")
	}
	// Bind retries to the same content without overwriting a previously
	// delivered ID if a queued event is refreshed before a subsequent send.
	digest := sha256.New()
	for _, part := range []string{machine, session, event.key} {
		_, _ = io.WriteString(digest, part)
		_, _ = io.WriteString(digest, "\x00")
	}
	payload := []byte(event.payload)
	_, _ = digest.Write(payload)
	id := eventIDPrefix + hex.EncodeToString(digest.Sum(nil)[:16])
	if err := st.PutSystemEventPayload(ctx, machine, session, id, payload); err != nil {
		s.logf("store system event %s: %v", id, err)
		return "", errors.New("system event could not be retained")
	}

	excerpt := event.excerpt
	if excerpt == "" {
		excerpt = event.payload
	}
	summary, _ := json.Marshal(struct {
		Title       string           `json:"title"`
		Source      string           `json:"source"`
		Status      string           `json:"status"`
		Excerpt     string           `json:"excerpt"`
		URL         string           `json:"url,omitempty"`
		EventID     string           `json:"event_id"`
		ExpandEvent expandEventInput `json:"expand_event"`
	}{
		Title: eventSummaryField(event.title, 192), Source: eventSummaryField(event.source, 96),
		Status: eventSummaryField(event.status, 96), Excerpt: eventSummaryField(excerpt, 512),
		URL: event.link, EventID: id, ExpandEvent: expandEventInput{ID: id},
	})
	return string(summary), nil
}

func eventUTF8Prefix(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

// Bound the JSON representation as well as the source bytes. In particular,
// quotes, control bytes and angle brackets cannot expand the preview past the budget.
func eventSummaryField(text string, limit int) string {
	text = eventUTF8Prefix(strings.TrimSpace(text), limit)
	for {
		encoded, _ := json.Marshal(text)
		size := len(encoded) - 2
		if size <= limit {
			return text
		}
		text = eventUTF8Prefix(text, len(text)*limit/size)
	}
}

func (s *Service) toolExpandEvent(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	var in expandEventInput
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF || in.Offset < 0 {
		return "", errors.New("expand_event requires an event id and an optional non-negative byte offset")
	}
	id, prefixed := strings.CutPrefix(in.ID, eventIDPrefix)
	if !prefixed || len(id) != 32 {
		return "", errors.New("expand_event requires a complete event id")
	}
	if _, err := hex.DecodeString(id); err != nil {
		return "", errors.New("expand_event requires a complete event id")
	}
	unavailable := errors.New("system event is unavailable in this conversation or has expired")
	machine = s.canonical(machine)
	st, ok := s.store().(systemEventStore)
	if !ok || machine == "" || session == "" {
		return "", unavailable
	}
	body, err := st.SystemEventPayloadPage(ctx, machine, session, in.ID, in.Offset, eventPageBytes+1)
	if err != nil {
		s.logf("read system event %s: %v", in.ID, err)
		return "", errors.New("system event could not be read")
	}
	if len(body) == 0 {
		return "", unavailable
	}
	if !utf8.RuneStart(body[0]) {
		return "", errors.New("use the next_offset returned by expand_event")
	}
	text := eventUTF8Prefix(string(body), eventPageBytes)
	var next int
	if len(text) < len(body) {
		next = in.Offset + len(text)
	}
	raw, _ := json.Marshal(struct {
		EventID    string `json:"event_id"`
		Text       string `json:"text"`
		NextOffset int    `json:"next_offset,omitempty"`
	}{in.ID, text, next})
	return string(raw), nil
}

func (s *Service) pruneSystemEventPayloads(ctx context.Context) {
	store, ok := s.store().(interface{ PruneSystemEventPayloads(context.Context) error })
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := store.PruneSystemEventPayloads(ctx); err != nil && ctx.Err() == nil {
		s.logf("prune system events: %v", err)
	}
}
