package assistant

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
)

// withOwnerTrust stands in for an owner App/web save by attaching the current owner fingerprint to a task fixture.
// The production type exposes no mutator; this helper lives outside the locked testkit_* line count.
func withOwnerTrust(t schedule.Task) schedule.Task {
	raw, _ := json.Marshal(map[string]string{"config_fingerprint": schedule.OwnerConfigFingerprint(t)})
	t.OwnerConfigTrust = raw
	return t
}
