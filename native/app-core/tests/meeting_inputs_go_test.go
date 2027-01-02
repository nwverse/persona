// Test-only Go overlay. Use the same adapter, visitors and parsers as the shared speaker
// tests. Pass retained documents through the hub's actual lenient wire decoder too.
package recordingspeakersadapt

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/recordingspeakers"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestNativeMeetingInputs(t *testing.T) {
	dir := os.Getenv("PERSONA_MEETING_TEST_DIR")
	read := func(file string, dst any) {
		data, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, dst); err != nil {
			t.Fatal(err)
		}
	}
	write := func(file string, v any) {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var requests []namesCase
	read("speakers.json", &requests)
	results := make([]any, len(requests))
	for i, c := range requests {
		input := c.Input
		if c.Kind == "display" {
			roster := domaintest.Ok(t, Restore(Record{Next: maxNextForPeople(input.People), People: input.People}))
			p := input.Position
			main := buildClaim(t, claimWire{Speaker: p.Speaker, SpeakerUnsure: p.SpeakerUnsure, Who: p.Who})
			var also []recordingspeakers.Claim
			for _, a := range p.Also {
				also = append(also, buildClaim(t, a))
			}
			displays := recordingspeakers.ResolvePositionDisplay(main, recordingspeakers.NewAlsoClaims(also), roster)
			results[i] = map[string]any{"displays": append([]displayWire{}, extractDisplays(displays)...)}
			continue
		}
		roster := domaintest.Ok(t, Restore(Record{Next: input.Next, People: input.People, Edits: input.Edits}))
		stats := buildStats(t, input.Stats)
		ops, f := outcome.Unpack(parseEditOps(input.Ops))
		var changed recordingspeakers.Edited
		if f == nil {
			changed, f = outcome.Unpack(recordingspeakers.Edit(roster, stats, ops))
		}
		if f != nil {
			kind, code := extractFail(f)
			results[i] = map[string]any{"error": kind, "error_code": code}
			continue
		}
		next, undo := extractEdited(changed)
		after := Store(next)
		restored := false
		if len(undo) != 0 {
			inverse := domaintest.Ok(t, parseEditOps(undo))
			back, rejected := outcome.Unpack(recordingspeakers.Edit(next, stats, inverse))
			if rejected == nil {
				original, _ := extractEdited(back)
				restored = slices.Equal(Store(original).People, input.People)
			}
		}
		results[i] = map[string]any{"people": append([]personRecord{}, after.People...), "edits": after.Edits,
			"undo": append([]editOpWire{}, undo...), "verify_undo_roundtrip": restored}
	}
	write("speaker-results.json", results)
	var minutes, materials []recordingwire.Minutes
	read("documents.json", &minutes)
	read("materials.json", &materials)
	write("decoded.json", append(minutes, materials...))
}
