package livesnapshot

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

type HealthReader interface {
	MatterHealth(context.Context, time.Time) ([]db.MatterHealthRow, error)
}

type health struct{ matters, violations, jobs, ok, alerts int }

func (h health) suffix() string {
	if h.jobs+h.matters == 0 {
		return ""
	}
	return fmt.Sprintf(" matters=%d(violations=%d) jobs=%d(ok=%d/alert=%d)", h.matters, h.violations, h.jobs, h.ok, h.alerts)
}

func visibleOwner(hidden map[string]bool, o prompts.SnapshotOwner) bool {
	return !hidden[o.Origin] && !hidden[o.Supervisor]
}

// AddRadar enriches the existing rows, without adding a second directory.
// Unknown supervisors are aggregate-only too, including retired seats.
func AddRadar(ctx context.Context, st HealthReader, c *prompts.AssistantContext, main string, hidden map[string]bool, now time.Time) string {
	if st == nil {
		return ""
	}
	rows, err := st.MatterHealth(ctx, now.Add(-30*time.Minute))
	if err != nil {
		return ""
	}
	public := map[string]bool{main: true}
	for _, d := range c.Directions {
		public[d.ID] = true
	}
	for _, s := range c.SpaceSupervisors {
		if s.ID != "" {
			public[string(s.ID)] = true
		}
	}
	r := prompts.MatterRadar{Language: c.Language}
	byOwner := map[string]health{}
	for _, row := range rows {
		private := !public[row.Owner] || hidden[row.Destination] || !visibleOwner(hidden, prompts.SnapshotOwner{Supervisor: row.Owner, Origin: row.Origin})
		h := byOwner[row.Owner]
		alert := row.State != "ok"
		switch row.Kind {
		case "matter":
			r.Matters++
			h.matters++
			if alert {
				r.Violations++
				h.violations++
				if private {
					r.PrivateViolations++
				}
			}
		case "handoff":
			r.Overdue++
			if private {
				r.PrivateOverdue++
			}
		case "job":
			r.Jobs++
			h.jobs++
			if row.State == "unknown" {
				alert = false
			}
			if row.State == "ok" {
				h.ok++
			}
			if alert {
				r.Alerts++
				h.alerts++
				if private {
					r.PrivateAlerts++
				}
			}
		default:
			continue
		}
		if private {
			continue
		}
		byOwner[row.Owner] = h
		if alert && len(r.Items) < 12 {
			item := prompts.MatterAlert{Kind: row.Kind, ID: row.ID, Title: fmt.Sprintf("%.60s", row.Title), Owner: row.Owner, State: row.State, Reason: row.Reason, Minutes: max(0, int(now.Sub(row.Since).Minutes()))}
			if row.Kind == "handoff" {
				item.Destination = row.Destination
			}
			r.Items = append(r.Items, item)
		}
	}
	if !c.Direct {
		for i, d := range c.Directions {
			c.Directions[i].Name += byOwner[d.ID].suffix()
		}
		for i, s := range c.SpaceSupervisors {
			c.SpaceSupervisors[i].Name += byOwner[string(s.ID)].suffix()
		}
	}
	return prompts.RenderMatterRadar(r, c.Direct)
}
