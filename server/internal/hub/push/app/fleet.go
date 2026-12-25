package app

import (
	"bytes"
	"encoding/json"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// FleetStaleIn is the Live Activity stale-date window: buttons disappear if the
// hub goes quiet this long.
const FleetStaleIn = 15 * time.Minute

// PickLoad returns the chosen machine's load, or else the busiest machine.
func PickLoad(loads []assistantwire.FleetLoad, machine string) []assistantwire.FleetLoad {
	var best *assistantwire.FleetLoad
	for i := range loads {
		if string(loads[i].ID) == machine {
			return []assistantwire.FleetLoad{loads[i]}
		}
		if best == nil || loads[i].Percent > best.Percent {
			best = &loads[i]
		}
	}
	if best == nil {
		return nil
	}
	return []assistantwire.FleetLoad{*best}
}

func needsYouIDs(s assistantwire.FleetState) map[string]bool {
	out := map[string]bool{}
	for _, it := range s.Items {
		if it.Kind != "working" && it.Kind != "unread" {
			out[string(it.ID)+"#"+it.Interaction+"#"+strconv.FormatFloat(it.Since, 'f', -1, 64)] = true
		}
	}
	return out
}

// FleetRelevance computes the APNs Live Activity relevance score for s.
func FleetRelevance(s assistantwire.FleetState) float64 {
	switch s.Phase {
	case "needsYou":
		return 1
	case "working":
		return 0.5
	}
	return 0.2
}

// FleetCoalescer decides when a new fleet state goes out: a change in what needs
// the user (a request arriving, answered, or gone) goes out immediately; anything
// else waits for the coalesce window so intermediate changes ride along.
// All fields are unexported.
type FleetCoalescer struct {
	sent     []byte
	needs    map[string]bool
	needsYou int
	pending  bool
}

// Pending reports whether an ordinary change is awaiting a coalesced flush.
func (c *FleetCoalescer) Pending() bool { return c.pending }

// Offer returns whether st should be pushed now, or whether a delayed flush
// should be scheduled.
func (c *FleetCoalescer) Offer(st assistantwire.FleetState) (now, schedule bool) {
	b, _ := json.Marshal(st)
	if bytes.Equal(b, c.sent) {
		c.pending = false
		return false, false
	}
	if needs := needsYouIDs(st); !maps.Equal(needs, c.needs) && (len(needs) > 0 || len(c.needs) > 0) {
		return true, false
	}
	if st.NeedsYou != c.needsYou {
		return true, false
	}
	if c.pending {
		return false, false
	}
	c.pending = true
	return false, true
}

// SentState records st as the last state flushed to devices.
func (c *FleetCoalescer) SentState(st assistantwire.FleetState) {
	c.sent, _ = json.Marshal(st)
	c.needs = needsYouIDs(st)
	c.needsYou = st.NeedsYou
	c.pending = false
}

// LiveActivityPayload builds the APNs body for one Live Activity event in the
// default language.
func LiveActivityPayload(event string, st assistantwire.FleetState, now time.Time) map[string]any {
	return LiveActivityPayloadIn(i18n.Default, event, st, now)
}

// LiveActivityPayloadIn builds the APNs body for one Live Activity event with
// its push-to-start alert formatted in l.
func LiveActivityPayloadIn(l i18n.Lang, event string, st assistantwire.FleetState, now time.Time) map[string]any {
	aps := map[string]any{"timestamp": now.Unix(), "event": event, "content-state": st}
	switch event {
	case "end":
		aps["dismissal-date"] = now.Unix()
	default:
		aps["stale-date"] = now.Add(FleetStaleIn).Unix()
		aps["relevance-score"] = FleetRelevance(st)
	}
	if event == "start" {
		aps["attributes-type"] = "PersonaActivityAttributes"
		aps["attributes"] = map[string]any{"kind": "fleet"}
		aps["alert"] = map[string]any{"title": "Persona", "body": FleetSentence(l, st)}
	}
	return map[string]any{"aps": aps}
}

// StartPayloadIn builds a push-to-start payload in l; quiet drops its alert.
func StartPayloadIn(l i18n.Lang, st assistantwire.FleetState, now time.Time, quiet bool) map[string]any {
	p := LiveActivityPayloadIn(l, "start", st, now)
	if quiet {
		delete(p["aps"].(map[string]any), "alert")
	}
	return p
}

// FleetSentence formats the localized push-to-start alert summary for st.
func FleetSentence(l i18n.Lang, st assistantwire.FleetState) string {
	var parts []string
	if st.NeedsYou > 0 {
		parts = append(parts, i18n.T(l, "hub-liveactivity.needs_you", i18n.Args{"count": st.NeedsYou}))
	}
	if st.Working > 0 {
		parts = append(parts, i18n.T(l, "hub-liveactivity.working", i18n.Args{"count": st.Working}))
	}
	if st.Unread > 0 {
		parts = append(parts, i18n.T(l, "hub-liveactivity.unread", i18n.Args{"count": st.Unread}))
	}
	return strings.Join(parts, " · ")
}
