package livesnapshot

import (
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/prompts"
)

// SourceSyncHealth adds sustained connector synchronization failures to the
// same radar inventory. Disabled and healthy source states are not alertable.
// Subject identifiers and raw errors stay out of prompt-visible context.
func SourceSyncHealth(incidents []connectorwire.SyncIncident, main string, now time.Time) []prompts.MatterObservation {
	out := make([]prompts.MatterObservation, 0, len(incidents))
	for _, incident := range incidents {
		h := incident.Health
		if !h.AlertableAt(now) {
			continue
		}
		since := h.FailureSince
		if since.IsZero() {
			since = h.LastAttemptAt
		}
		lastSuccess := "never"
		if !h.LastSuccessAt.IsZero() {
			lastSuccess = h.LastSuccessAt.UTC().Format(time.RFC3339)
		}
		link := deeplink.Settings("sources", "")
		reason := fmt.Sprintf("source=%s stage=%s code=%s failures=%d last_success=%s link=%s",
			incident.Source, h.Stage, h.Code, h.Failures, lastSuccess, link)
		out = append(out, prompts.MatterObservation{
			Kind: "job", ID: incident.Source + ":" + string(h.Stage), Owner: main, Origin: main,
			Title: incident.Source + " " + string(h.Stage), State: string(h.State), Reason: reason, Since: since,
		})
	}
	return out
}
