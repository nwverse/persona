package assistantwire

import (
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
