package nodeupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// AppBundle is the macOS .app bundle a node program runs from, whose own updater replaces the node with the rest of
// the app. The zero AppBundle is a program in no bundle.
type AppBundle struct {
	root   string
	launch func(ctx context.Context, bundlePath, channel string) error
}

// NewAppBundle is the bundle that encloses exe on goos. Only a Mac has them.
func NewAppBundle(goos, exe string) AppBundle {
	if goos != "darwin" {
		return AppBundle{}
	}
	return AppBundle{root: enclosingAppBundle(exe), launch: openBundleUpdater}
}

func openBundleUpdater(ctx context.Context, bundlePath, channel string) error {
	targetURL := "persona://check-updates"
	if channel != "" {
		targetURL += "?channel=" + channel
	}
	out, err := exec.CommandContext(ctx, "/usr/bin/open", "-g", "-a", bundlePath, targetURL).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("launch bundle updater: %w: %s", err, msg)
		}
		return fmt.Errorf("launch bundle updater: %w", err)
	}
	return nil
}

// ManagedBy is what updates the program instead of a node update, "" when nothing does.
func (b AppBundle) ManagedBy() proto.UpdateManagedBy {
	if b.root == "" {
		return ""
	}
	return proto.UpdateManagedByPersonaLinkApp
}

// Trigger asks the bundle's updater to look for an update on the channel in params.
func (b AppBundle) Trigger(ctx context.Context, params json.RawMessage) (proto.NodeUpdateTriggerBundleResult, error) {
	var p proto.NodeUpdateTriggerBundleParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return proto.NodeUpdateTriggerBundleResult{}, err
		}
	}
	channel := strings.TrimSpace(p.Channel)
	switch channel {
	case "", "stable", "beta":
	default:
		return proto.NodeUpdateTriggerBundleResult{}, fmt.Errorf("invalid bundle update channel %q", channel)
	}
	if b.root == "" {
		return proto.NodeUpdateTriggerBundleResult{}, errors.New("resident node is not running inside a macOS .app bundle")
	}
	if err := b.launch(ctx, b.root, channel); err != nil {
		return proto.NodeUpdateTriggerBundleResult{}, err
	}
	return proto.NodeUpdateTriggerBundleResult{Triggered: true}, nil
}
