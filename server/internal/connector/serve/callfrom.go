package serve

import (
	"context"
	"slices"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/connector"
)

// CallFrom is where tools.call, actions.describe and actions.do come from (#13246, connector.CallContext,
// docs/protocol/connector-protocol.md "Call context"): the calling conversation's track, its kind, and its
// information categories. Categories absent means not known (an older hub, or not told): a connector takes that for
// sensitive; an empty list is general.
type CallFrom struct {
	Track          string    `json:"track,omitempty"`
	TrackKind      string    `json:"track_kind,omitempty"`
	Categories     *[]string `json:"categories,omitempty"`
	ConversationID string    `json:"conversation_id,omitempty"`
	OriginDeviceID string    `json:"origin_device_id,omitempty"`
	CallerScene    string    `json:"caller_scene,omitempty"`
}

// CallFromContext is what ctx says of where its call comes from (connector.WithCallContext), for the hub's side of
// the wire.
func CallFromContext(ctx context.Context) CallFrom {
	c, ok := connector.CallContextOf(ctx)
	if !ok {
		return CallFrom{}
	}
	out := CallFrom{
		Track:          c.Track,
		TrackKind:      c.TrackKind,
		ConversationID: c.ConversationID,
		OriginDeviceID: c.OriginDeviceID,
		CallerScene:    connector.ValidCallerScene(c.CallerScene),
	}
	if c.Categories != nil {
		cats := slices.Clone(c.Categories)
		out.Categories = &cats
	}
	return out
}

// context is ctx carrying f, for the connector's side (connector.CallContextOf). Nothing said leaves ctx as it is.
func (f CallFrom) context(ctx context.Context) context.Context {
	var scene wire.MemoryCallerScene
	connector.SetCallerScene(&scene, wire.MemoryCallerScene(f.CallerScene))
	if f.Track == "" && f.TrackKind == "" && f.Categories == nil && f.ConversationID == "" && f.OriginDeviceID == "" && scene == "" {
		return ctx
	}
	c := connector.CallContext{Track: f.Track, TrackKind: f.TrackKind, ConversationID: f.ConversationID, OriginDeviceID: f.OriginDeviceID, CallerScene: scene}
	if f.Categories != nil {
		c.Categories = append([]string{}, *f.Categories...)
	}
	return connector.WithCallContext(ctx, c)
}
