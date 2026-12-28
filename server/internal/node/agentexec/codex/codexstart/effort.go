package codexstart

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// CheckEffort preserves the ordinary fallback for a missing model. Persistent
// requires positive catalog evidence. A known empty list still refuses all efforts.
func CheckEffort(levels []string, known bool, model, effort string) error {
	if !known && effort != proto.CodexPersistentEffort {
		return nil
	}
	if !slices.Contains(levels, effort) {
		return fmt.Errorf("Codex model %q does not support effort %q (available: %s)", model, effort, strings.Join(levels, ", "))
	}
	return nil
}
