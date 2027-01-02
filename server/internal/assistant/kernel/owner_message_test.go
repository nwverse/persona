package kernel

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/modapi"
)

type routingModule struct{ silentModule }

func (routingModule) RouteOwnerMessage(context.Context, modapi.OwnerMessage) modapi.OwnerMessageRoute {
	return modapi.OwnerMessageRoute{Outcome: modapi.OwnerMessageMain, By: "test"}
}
func (routingModule) AnswerOwnerMessage(context.Context, modapi.OwnerMessage) string { return "" }

var _ modapi.OwnerMessageRouter = routingModule{}

type silentModule struct{}

func (silentModule) Info() modapi.Info {
	return modapi.Info{ID: "routing", API: modapi.API, Origin: modapi.OriginBuiltin, Feature: "module.routing"}
}
func (silentModule) Register(modapi.Host) error { return nil }

func TestOwnerMessageRouter(t *testing.T) {
	never := func(string) bool { return false }
	if r, ok := New([]modapi.Module{routingModule{}}, never, nil).OwnerMessageRouter(); !ok || r == nil {
		t.Error("a loaded module that routes owner messages is not found")
	}
	if _, ok := New([]modapi.Module{routingModule{}}, func(id string) bool { return id == "routing" }, nil).OwnerMessageRouter(); ok {
		t.Error("a module that is switched off routes owner messages")
	}
	if _, ok := New([]modapi.Module{silentModule{}}, never, nil).OwnerMessageRouter(); ok {
		t.Error("a module that does not route owner messages is taken for one that does")
	}
	if _, ok := (*Kernel)(nil).OwnerMessageRouter(); ok {
		t.Error("no kernel routes owner messages")
	}
}
