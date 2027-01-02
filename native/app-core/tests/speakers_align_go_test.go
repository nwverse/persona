// Compiled with go test -overlay in the real fixture package. Its visitors read
// the domain results; the differential supplies no case names or expected values.
package recordingspeakersadapt

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	sp "github.com/nwverse/persona/server/internal/recordingspeakers"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestNativeAlignmentReference(t *testing.T) {
	dir := os.Getenv("PERSONA_CONTRACT_TRACE")
	b, err := os.ReadFile(filepath.Join(dir, "speakers_align.json"))
	if err != nil {
		t.Fatal(err)
	}
	var inputs []json.RawMessage
	if err := json.Unmarshal(b, &inputs); err != nil {
		t.Fatal(err)
	}
	results := make([]any, len(inputs))
	for i, input := range inputs {
		results[i] = nativeAlignment(t, input)
	}
	out, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "speakers_align.go.json"), out, 0600); err != nil {
		t.Fatal(err)
	}
}

// A nil result means the reference refused to parse or construct the input.
func nativeAlignment(t *testing.T, raw json.RawMessage) any {
	var request struct {
		Operation string
		Input     struct {
			Record
			Raw              []recordingwire.RawSpeakerTurn `json:"raw_turns"`
			Prev             []recordingwire.SpeakerTurn    `json:"prev_turns"`
			Turns            []recordingwire.SpeakerTurn
			Covered          []recordingwire.SpeakerSpan
			Segments         []segmentFixture
			Length, Duration float64
			Timing, Quality  string
			Attendees        int
		}
	}
	if json.Unmarshal(raw, &request) != nil {
		return nil
	}
	in := request.Input
	roster, failure := outcome.Unpack(Restore(in.Record))
	if failure != nil {
		return nil
	}
	turns, err := parseWireTurns(in.Turns)
	if err != nil {
		return nil
	}
	switch request.Operation {
	case "number", "pair":
		next, err := parseWireRawTurns(in.Raw)
		if err != nil {
			return nil
		}
		prev, err := parseWireTurns(in.Prev)
		if err != nil {
			return nil
		}
		var n sp.Numbered
		if request.Operation == "number" {
			n = sp.Number(next)
		} else {
			n = sp.Pair(prev, roster, next)
		}
		var result numberedCollector
		n.Accept(&result)
		stored := Store(result.roster)
		return map[string]any{"turns": extractWireTurns(result.turns), "next": stored.Next, "people": append([]personRecord{}, stored.People...)}
	case "trim":
		length, failure := outcome.Unpack(sp.ParseSeconds(in.Length))
		if failure != nil {
			return nil
		}
		return map[string]any{"turns": extractWireTurns(sp.TrimTurns(turns, length))}
	}
	covered, err := parseWireCovered(in.Covered)
	if err != nil {
		return nil
	}
	timing := parseTimingWord(in.Timing)
	env, failure := outcome.Unpack(sp.NewAlignEnv(turns, covered, timing))
	if failure != nil {
		return nil
	}
	// The shared fixture helper calls Fatal on invalid constructors. Use the
	// same constructors here so a rejected segment can be compared as well.
	lines := make([]sp.Segment, 0, len(in.Segments))
	for _, line := range in.Segments {
		start, sf := outcome.Unpack(sp.ParseSeconds(line.Start))
		end, ef := outcome.Unpack(sp.ParseSeconds(line.End))
		if sf != nil || ef != nil {
			return nil
		}
		span, f := outcome.Unpack(sp.NewSpan(start, end))
		if f != nil {
			return nil
		}
		echo := sp.EchoSpeech()
		if line.Echo {
			echo = sp.EchoPersona()
		}
		segment, f := outcome.Unpack(sp.NewSegment(span, parseSourceWord(line.Source), echo, sp.ParseLineText(line.Text)))
		if f != nil {
			return nil
		}
		lines = append(lines, segment)
	}
	if request.Operation == "align" {
		q := parseQualityWord(in.Quality)
		if q == (sp.Quality{}) {
			return nil
		}
		results := make([]map[string]any, len(lines))
		for i, line := range lines {
			a := extractAlignment(sp.AlignLine(line, env, roster, q))
			results[i] = map[string]any{"over": a.Over}
			if a.Skip != "" {
				results[i]["skip"] = a.Skip
			} else {
				results[i]["speaker"], results[i]["speaker_unsure"] = a.Speaker, a.SpeakerUnsure
			}
		}
		return map[string]any{"results": results}
	}
	segments := sp.NewSegments(lines)
	stats := sp.ComputeStats(turns, segments, timing, covered)
	switch request.Operation {
	case "stats":
		minor := []string{}
		for _, p := range Store(sp.MarkMinor(stats, roster)).People {
			if p.Minor {
				minor = append(minor, p.ID)
			}
		}
		return map[string]any{"original": extractWireStats(stats), "merged": extractWireStats(sp.SumStats(stats, roster)), "minor_ids": minor}
	case "quality":
		duration, df := outcome.Unpack(sp.ParseSeconds(in.Duration))
		count, cf := outcome.Unpack(sp.ParseAttendeeCount(in.Attendees))
		if df != nil || cf != nil {
			return nil
		}
		labels := sp.AlignSegments(segments, env, roster, sp.QualityOk())
		query, failure := outcome.Unpack(sp.NewQualityInputBuilder(segments, labels).Coverage(covered, duration).Context(stats, roster, count).Build())
		if failure != nil {
			return nil
		}
		quality, reason := extractQuality(sp.EvaluateQuality(query))
		return map[string]any{"quality": quality, "reason": reason}
	default:
		t.Fatalf("unsupported operation %q", request.Operation)
		return nil
	}
}
