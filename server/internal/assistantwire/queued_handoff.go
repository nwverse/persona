package assistantwire

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// QueuedHandoff is the durable input for an Inbox handoff admitted before delivery.
type QueuedHandoff struct {
	Item             string        `json:"item"`
	Version          string        `json:"version,omitempty"`
	Text             string        `json:"text"`
	Images           []proto.Image `json:"images,omitempty"`
	Main             bool          `json:"main,omitempty"`
	Session          *SessionRef   `json:"session,omitempty"`
	Title            string        `json:"title,omitempty"`
	MarkDone         bool          `json:"mark_done,omitempty"`
	ReviewGeneration *uint64       `json:"review_generation,omitempty"`

	// What a new conversation starts on (#40534), only without Main and Session. Tier names a collaboration preset. The
	// other fields mean what they do in ConversationInput and override the preset's. All absent: the defaults.
	Tier        string            `json:"tier,omitempty"`
	Launcher    string            `json:"launcher,omitempty"`
	Runtime     string            `json:"runtime,omitempty"`
	Channel     string            `json:"channel,omitempty"`
	Model       string            `json:"model,omitempty"`
	Effort      string            `json:"effort,omitempty"`
	ServiceTier string            `json:"service_tier,omitempty"`
	MachineID   wireids.MachineID `json:"machine_id,omitempty"`
}

// HandoffCapabilities are what this manager's inbox hand-offs take beyond text.
func HandoffCapabilities() []string {
	return []string{CapabilityHandoffImages, CapabilityHandoffModel}
}

// StartsNew reports whether the hand-off opens a new conversation.
func (h QueuedHandoff) StartsNew() bool { return !h.Main && h.Session == nil }

// PicksStart reports whether the hand-off names anything a new conversation starts on.
func (h QueuedHandoff) PicksStart() bool {
	return h.Tier != "" || h.Launcher != "" || h.Runtime != "" || h.Channel != "" || h.Model != "" || h.Effort != "" ||
		h.ServiceTier != "" || h.MachineID != ""
}

// QueuedHandoffRawPicksStart inspects a raw JSON request body for any QueuedHandoff start field that is neither null
// nor an empty/whitespace-only string. Non-string values (such as numbers, booleans, objects or arrays) return true so
// an incapable older manager cannot silently ignore a mistyped start field. Malformed JSON syntax returns false so the
// manager answers with its normal bad-request error.
func QueuedHandoffRawPicksStart(raw []byte) bool {
	if !json.Valid(raw) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return false
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return false
		}
		key, ok := keyTok.(string)
		if !ok {
			return false
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return false
		}
		if isQueuedHandoffStartField(key) && rawStartFieldSet(val) {
			return true
		}
	}
	return false
}

func isQueuedHandoffStartField(key string) bool {
	switch strings.ToLower(key) {
	case "tier", "launcher", "runtime", "channel", "model", "effort", "service_tier", "machine_id":
		return true
	default:
		return false
	}
}

func rawStartFieldSet(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return true
		}
		return strings.TrimSpace(s) != ""
	}
	return true
}

// ConversationInput is the same start as POST /assistant/conversations takes it. A preset has no field there.
func (h QueuedHandoff) ConversationInput() ConversationInput {
	return ConversationInput{Prompt: h.Text, Images: h.Images, Launcher: h.Launcher, Runtime: h.Runtime, Channel: h.Channel,
		Model: h.Model, Effort: h.Effort, ServiceTier: h.ServiceTier, MachineID: h.MachineID}
}

// WithoutReviewGeneration returns the request form used for operation deduplication.
func (h *QueuedHandoff) WithoutReviewGeneration() *QueuedHandoff {
	if h == nil {
		return nil
	}
	out := *h
	out.ReviewGeneration = nil
	return &out
}
