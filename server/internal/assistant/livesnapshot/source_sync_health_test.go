package livesnapshot

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
)

func TestSourceSyncHealthNamesStoppedLineAndExcludesDisabled(t *testing.T) {
	now := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	incident := connectorwire.SyncIncident{Source: "connector-a", Category: connectorwire.SyncCategoryLark,
		Health: connectorwire.SyncHealth{Stage: connectorwire.SyncArchiveBody, State: connectorwire.SyncReconnect,
			Code: connectorwire.SyncReadTimeout, FailureSince: now.Add(-30 * time.Minute), Failures: 3}}
	rows := SourceSyncHealth([]connectorwire.SyncIncident{incident}, "conv_main", now)
	if len(rows) != 1 {
		t.Fatalf("%+v", rows)
	}
	row := rows[0]
	if row.Owner != "conv_main" || row.Title != "connector-a archive_body" || !row.Since.Equal(incident.Health.FailureSince) {
		t.Fatalf("row=%+v", row)
	}
	for _, want := range []string{"source=connector-a", "stage=archive_body", "code=timeout", "failures=3", "link=/settings?tab=sources"} {
		if !strings.Contains(row.Reason, want) {
			t.Errorf("missing %q in %q", want, row.Reason)
		}
	}
	incident.Health = incident.Health.Disabled()
	if rows := SourceSyncHealth([]connectorwire.SyncIncident{incident}, "conv_main", now); len(rows) != 0 {
		t.Fatalf("disabled source must not alert: %+v", rows)
	}
}
