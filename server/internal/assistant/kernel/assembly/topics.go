package assembly

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/topicprogress"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/topics"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// TopicsPorts are the settings, history, space and to-do questions the topics ask of the root.
// The exported alias names an unexported constructor record, keeping the composition API explicit without adding an
// exported-field record to the domain ratchet.
type TopicsPorts = topicsPorts

type topicsPorts struct {
	Settings                   func(ctx context.Context) topics.TopicSettings
	ConversationEvent          func(ctx context.Context, conversation string, ev any)
	HistoryEligible            func(ctx context.Context, machine string, sid string) bool
	HistorySession             func(ctx context.Context, machine string, sid string) (proto.Session, bool)
	IsBackgroundSession        func(ctx context.Context, id string) bool
	NoteSpace                  func(ctx context.Context, machine string, id string, row proto.Session, listed bool) bool
	Persistent                 func(ctx context.Context, machine string, id string) bool
	RecoverySpace              func(ctx context.Context, p assistantwire.ContextParams) (string, bool)
	RequestMachine             func(ctx context.Context, id string) string
	SourceExecutionIdentity    func(ctx context.Context, machine string, row proto.Session, listed bool) (engine, launcher string)
	SpaceConversationOnMachine func(ctx context.Context, machine string, id string, in *string) (proto.Session, error)
	TodoJourney                func(ctx context.Context, todoID string) (topicprogress.JourneyInput, error)
	TodoOpen                   func(ctx context.Context, todoID string) bool
	TodoViews                  func(ctx context.Context, rows []db.AssistantConversationTopicRow) map[string]assistantwire.ConversationTopicTodoProjection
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
		portCheck{"IsBackgroundSession", p.IsBackgroundSession != nil},
		portCheck{"NoteSpace", p.NoteSpace != nil},
		portCheck{"Persistent", p.Persistent != nil},
		portCheck{"RecoverySpace", p.RecoverySpace != nil},
		portCheck{"RequestMachine", p.RequestMachine != nil},
		portCheck{"SourceExecutionIdentity", p.SourceExecutionIdentity != nil},
		portCheck{"SpaceConversationOnMachine", p.SpaceConversationOnMachine != nil},
		portCheck{"TodoJourney", p.TodoJourney != nil},
		portCheck{"TodoOpen", p.TodoOpen != nil},
		portCheck{"TodoViews", p.TodoViews != nil},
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

func (h topicsHost) IsBackgroundSession(ctx context.Context, id string) bool {
	return h.topicsPorts.IsBackgroundSession(ctx, id)
}

func (h topicsHost) NoteSpace(ctx context.Context, machine string, id string, row proto.Session, listed bool) bool {
	return h.topicsPorts.NoteSpace(ctx, machine, id, row, listed)
}

func (h topicsHost) Persistent(ctx context.Context, machine string, id string) bool {
	return h.topicsPorts.Persistent(ctx, machine, id)
}

func (h topicsHost) RecoverySpace(ctx context.Context, p assistantwire.ContextParams) (string, bool) {
	return h.topicsPorts.RecoverySpace(ctx, p)
}

func (h topicsHost) RequestMachine(ctx context.Context, id string) string {
	return h.topicsPorts.RequestMachine(ctx, id)
}

func (h topicsHost) SourceExecutionIdentity(ctx context.Context, machine string, row proto.Session, listed bool) (string, string) {
	return h.topicsPorts.SourceExecutionIdentity(ctx, machine, row, listed)
}

func (h topicsHost) SpaceConversationOnMachine(ctx context.Context, machine string, id string, in *string) (proto.Session, error) {
	return h.topicsPorts.SpaceConversationOnMachine(ctx, machine, id, in)
}

func (h topicsHost) TodoJourney(ctx context.Context, todoID string) (topicprogress.JourneyInput, error) {
	return h.topicsPorts.TodoJourney(ctx, todoID)
}

func (h topicsHost) TodoOpen(ctx context.Context, todoID string) bool {
	return h.topicsPorts.TodoOpen(ctx, todoID)
}

func (h topicsHost) TodoViews(ctx context.Context, rows []db.AssistantConversationTopicRow) map[string]assistantwire.ConversationTopicTodoProjection {
	return h.topicsPorts.TodoViews(ctx, rows)
}
