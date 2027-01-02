//go:build !persona_without_front_lane && !persona_core_only

package all

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/conversation/frontlane"
	"github.com/nwverse/persona/server/internal/modapi"
)

// frontLane is the optional front lane of the main conversation (#52083): it says who should take a message the owner
// sends while that conversation works. The core finds it by modapi.OwnerMessageRouter, and keeps the message, its
// delivery and the metrics. Without it every message goes to the main conversation, as before.
type frontLane struct{}

var _ modapi.OwnerMessageRouter = frontLane{}

func (frontLane) Info() modapi.Info {
	return modapi.Info{
		ID: "front-lane", API: modapi.API, Origin: modapi.OriginBuiltin,
		Feature: "module.front-lane", Title: "Front lane",
		Categories: []string{"apps"}, Tier: modapi.TierAdvanced,
	}
}

func (frontLane) Register(modapi.Host) error { return nil }

func (frontLane) RouteOwnerMessage(ctx context.Context, m modapi.OwnerMessage) modapi.OwnerMessageRoute {
	return frontlane.Route(ctx, m)
}

func (frontLane) AnswerOwnerMessage(ctx context.Context, m modapi.OwnerMessage) string {
	return frontlane.Answer(ctx, m)
}

func init() { modules = append(modules, frontLane{}) }
