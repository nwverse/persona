package terminal

import (
	"context"
	"fmt"
	"log"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

type Inventory interface {
	PaneForRoute(string, proto.SessionRouteRef) (string, error)
	RefreshHostInventory(context.Context, bool, ...host.Host) error
	DrivenClaudePane(string) (string, bool)
	OutsidePaneOf(string) string
	ParkedPane(context.Context, string) (string, bool)
}

type Suggestions interface{ Drop(string) }

type Routes struct {
	input       Input
	inventory   Inventory
	suggestions Suggestions
}

func NewRoutes(input Input, inventory Inventory, suggestions Suggestions) Routes {
	return Routes{input, inventory, suggestions}
}

// paneFor returns the pane hosting a live session, refreshing herdr state once if needed.
func (n Routes) PaneFor(ctx context.Context, id string) (string, error) {
	if route, ok := sessionexec.RouteFrom(ctx); ok && route.Kind == proto.SessionRouteTerminal {
		return n.inventory.PaneForRoute(id, route)
	}
	if a, ok := n.input.pane.view.Agent(id); ok {
		return a.PaneID, nil
	}
	if err := n.inventory.RefreshHostInventory(ctx, false); err == nil { // the whole snapshot: agents the host does not detect (a compatible CLI) too
		if a, ok := n.input.pane.view.Agent(id); ok {
			return a.PaneID, nil
		}
	}
	// A claude Persona drives still has the session open (its process names an enabled engine's pane) even when the
	// live list lost the row: a socket blip, or a process read that missed. Type there. Do not resume.
	if pane, ok := n.inventory.DrivenClaudePane(id); ok {
		log.Printf("session %s: not on the live list; its claude is in %s", id, pane)
		return pane, nil
	}
	// A botmux session parked for too long to be listed is still botmux's: a reply goes to botmux, which resumes it,
	// not to a claude --resume of ours.
	if pane, ok := n.inventory.ParkedPane(ctx, id); ok {
		return pane, nil
	}
	// A claude the user started in tmux has no host agent: its own record names the pane (#2562).
	if pane := n.inventory.OutsidePaneOf(id); pane != "" {
		return pane, nil
	}
	return "", fmt.Errorf("session %s is not running", id)
}

func (n Routes) Keys(ctx context.Context, id string, keys []string, text string) error {
	if err := n.input.switches.Refusal(id); err != nil { // a launcher switch, maybe on the last connection's Node
		return err
	}
	n.suggestions.Drop(id) // whatever goes in replaces or sends it
	pane, err := n.PaneFor(ctx, id)
	if err != nil {
		return err
	}
	if text != "" && !n.input.pane.CanTypeText(pane) {
		// A host that cannot type without submitting: text and then enter is a prompt; anything else was refused
		// before any key was pressed (typingRefusal).
		if len(keys) != 1 || keys[0] != "enter" {
			return sessionexec.Refusal(CannotType, CannotTypeMessage, nil)
		}
		err := n.input.pane.HostPrompt(ctx, pane, text)
		if r := n.input.botmux.Refusal(err); r != nil {
			return r
		}
		return err
	}
	if text != "" {
		if err := n.input.pane.SendText(ctx, pane, text); err != nil {
			return err
		}
	}
	if len(keys) > 0 {
		return n.input.pane.SendKeys(ctx, pane, keys...)
	}
	return nil
}
