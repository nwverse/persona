package assembly

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/topics"
	"github.com/nwverse/persona/server/internal/proto"
)

// TopicsPorts are the settings, history, space and event questions the topics ask of the root beyond
// platform.Base, platform.Routes, and construction-time BridgeOptions.
// The exported alias names an unexported constructor record, keeping the composition API explicit without adding an
// exported-field record to the domain ratchet.
type TopicsPorts = topicsPorts

type topicsPorts struct {
	Settings                   func(ctx context.Context) topics.TopicSettings
	ConversationEvent          func(ctx context.Context, conversation string, ev any)
	HistoryEligible            func(ctx context.Context, machine string, sid string) bool
	HistorySession             func(ctx context.Context, machine string, sid string) (proto.Session, bool)
	NoteSpace                  func(ctx context.Context, machine string, id string, row proto.Session, listed bool) bool
	SpaceConversationOnMachine func(ctx context.Context, machine string, id string, in *string) (proto.Session, error)
}

// NewTopics constructs the conversation topics component on the root's narrow ports.
func NewTopics(base platform.Base, routes platform.Routes, p TopicsPorts, opts ...topics.BridgeOption) *topics.Component {
	requirePorts("NewTopics",
		portCheck{"Base", base != nil},
		portCheck{"Routes", routes != nil},
		portCheck{"Settings", p.Settings != nil},
		portCheck{"ConversationEvent", p.ConversationEvent != nil},
		portCheck{"HistoryEligible", p.HistoryEligible != nil},
		portCheck{"HistorySession", p.HistorySession != nil},
		portCheck{"NoteSpace", p.NoteSpace != nil},
		portCheck{"SpaceConversationOnMachine", p.SpaceConversationOnMachine != nil},
	)
	return topics.New(topicsHost{Base: base, Routes: routes, topicsPorts: p}, opts...)
}

type topicsHost struct {
	platform.Base
	platform.Routes
	topicsPorts
}

var _ topics.Host = topicsHost{}

func (h topicsHost) Settings(ctx context.Context) topics.TopicSettings {
	return h.topicsPorts.Settings(ctx)
}

func (h topicsHost) ConversationEvent(ctx context.Context, conversation string, ev any) {
	h.topicsPorts.ConversationEvent(ctx, conversation, ev)
}

func (h topicsHost) HistoryEligible(ctx context.Context, machine string, sid string) bool {
	return h.topicsPorts.HistoryEligible(ctx, machine, sid)
}

func (h topicsHost) HistorySession(ctx context.Context, machine string, sid string) (proto.Session, bool) {
	return h.topicsPorts.HistorySession(ctx, machine, sid)
}

func (h topicsHost) NoteSpace(ctx context.Context, machine string, id string, row proto.Session, listed bool) bool {
	return h.topicsPorts.NoteSpace(ctx, machine, id, row, listed)
}

func (h topicsHost) SpaceConversationOnMachine(ctx context.Context, machine string, id string, in *string) (proto.Session, error) {
	return h.topicsPorts.SpaceConversationOnMachine(ctx, machine, id, in)
}
