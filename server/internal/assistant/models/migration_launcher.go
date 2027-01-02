package models

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// MigrationLauncher resolves the assistant launcher actually advertised by the target machine. An exact name is
// preferred; a different assistant-capable name is an explicit mapping. Partial or unknown inventory fails closed.
func (c *Component) MigrationLauncher(ctx context.Context, machine, preferred string) (
	name, state, mapping, reason string) {
	if c == nil {
		return "", "unknown", "unknown", "launcher_inventory_unavailable"
	}
	list, _, known, partial, err := c.machineLaunchersOn(ctx, machine, "")
	if err != nil || !known || partial {
		return "", "unknown", "unknown", "launcher_inventory_unknown"
	}
	preferred = strings.TrimSpace(preferred)
	return selectMigrationLauncher(list, preferred)
}

func selectMigrationLauncher(list []proto.Launcher, preferred string) (
	name, state, mapping, reason string) {
	if preferred != "" {
		for _, launcher := range list {
			if launcher.Name == preferred && launcher.Assistant {
				return launcher.Name, "available", "exact", ""
			}
		}
	}
	for _, launcher := range list {
		if launcher.Assistant {
			return launcher.Name, "available", "mapped", ""
		}
	}
	return "", "unavailable", "unknown", "launcher_not_advertised"
}

// MissingAssistantLauncher reports launcher when machine's assistant-capable launcher inventory is known and does not
// include launcher; otherwise it returns "" so unreachable or unstubbed nodes do not trigger false warnings.
func (c *Component) MissingAssistantLauncher(ctx context.Context, machine, launcher string) string {
	if c == nil || strings.TrimSpace(launcher) == "" {
		return ""
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	picker, known, err := c.PickerLaunchersKnown(probeCtx, machine, "")
	if err != nil || !known {
		return ""
	}
	ls, err := c.AssistantLaunchersOf(probeCtx, machine, picker)
	if err != nil || slices.ContainsFunc(ls, func(l assistantwire.ConfiguredLauncher) bool { return l.Name == launcher }) {
		return ""
	}
	return launcher
}
