package timezone

import (
	"encoding/json"
	"fmt"
	"testing"

	"pgregory.net/rapid"
)

// TestRapidTakesIsWhatApplySaves runs any sequence of edits, each with or without a zone and with the selection mode
// unsaid, false or true, against a model. Takes must say "changed" exactly when the saved JSON changes, and a report
// that does not say how the zone was chosen must never move a picked one.
func TestRapidTakesIsWhatApplySaves(t *testing.T) {
	const unsaid, follow, picked = 0, 1, 2
	zones := rapid.SampledFrom([]string{"", "UTC", "Asia/Tokyo", "America/New_York"})
	modes := rapid.IntRange(unsaid, picked)
	body := func(zone string, mode int) string {
		fields := map[string]any{}
		if zone != "" {
			fields["timezone"] = zone
		}
		if mode != unsaid {
			fields["timezone_picked"] = mode == picked
		}
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	rapid.Check(t, func(rt *rapid.T) {
		parse := func(raw string) (s Settings) {
			rt.Helper()
			if err := json.Unmarshal([]byte(raw), &s); err != nil {
				rt.Fatal(err)
			}
			return s
		}
		saved := func(s Settings) string {
			rt.Helper()
			raw, err := json.Marshal(s)
			if err != nil {
				rt.Fatal(err)
			}
			return string(raw)
		}
		zone, mode := zones.Draw(rt, "saved zone"), modes.Draw(rt, "saved mode")
		s := parse(body(zone, mode))
		for step := range rapid.IntRange(1, 12).Draw(rt, "edits") {
			sentZone, sentMode := zones.Draw(rt, "sent zone"), modes.Draw(rt, "sent mode")
			edit := fmt.Sprintf("edit %d, %s over %s", step, body(sentZone, sentMode), body(zone, mode))
			patch, before := parse(body(sentZone, sentMode)), saved(s)

			nextZone, nextMode := zone, mode
			if report := sentMode == unsaid; sentZone != "" && !(report && mode == picked) {
				nextZone = sentZone
			}
			if sentMode != unsaid {
				nextMode = sentMode
			}

			if patch.Sent() != (sentZone != "" || sentMode != unsaid) {
				rt.Fatalf("%s: Sent = %t", edit, patch.Sent())
			}
			takes := s.Takes(patch)
			if saved(s) != before {
				rt.Fatalf("%s: Takes changed the saved value to %s", edit, saved(s))
			}
			s.Apply(patch)
			if changed := saved(s) != before; takes != changed {
				rt.Fatalf("%s: Takes = %t, but Apply saved %s", edit, takes, saved(s))
			}
			if got, want := saved(s), saved(parse(body(nextZone, nextMode))); got != want {
				rt.Fatalf("%s: saved %s, want %s", edit, got, want)
			}
			if s.Takes(patch) {
				rt.Fatalf("%s: the same edit again would be saved again", edit)
			}
			zone, mode = nextZone, nextMode
		}
	})
}
