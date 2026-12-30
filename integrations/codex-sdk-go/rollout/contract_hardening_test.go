package rollout

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestDecodeRejectsNonObjectLines(t *testing.T) {
	for _, line := range []string{
		"null",
		" null ",
		"[]",
		"[{}]",
		`"text"`,
		"42",
		"true",
		"",
		"   \n\t",
	} {
		ev, err := Decode([]byte(line), 7)
		if err == nil {
			t.Fatalf("Decode(%q) = %+v, want error", line, ev)
		}
		if ev != nil {
			t.Fatalf("Decode(%q) returned event %+v alongside error", line, ev)
		}
	}
	ev, err := Decode([]byte("\t{\"type\":\"world_state\"}\n"), 7)
	if err != nil || ev == nil || ev.Type != TypeWorldState || ev.Offset != 7 {
		t.Fatalf("object line: ev=%+v err=%v", ev, err)
	}
}

func TestDecodeTolerantTimestamps(t *testing.T) {
	t.Run("envelope RFC3339 and RFC3339Nano preserved", func(t *testing.T) {
		for _, s := range []string{
			"2026-01-01T00:00:00Z",
			"2026-01-01T00:00:00.725Z",
			"2026-01-01T08:00:00.123456789+08:00",
		} {
			want, err := time.Parse(time.RFC3339Nano, s)
			if err != nil {
				t.Fatal(err)
			}
			ev, err := Decode([]byte(fmt.Sprintf(`{"timestamp":%q,"type":"world_state"}`, s)), 0)
			if err != nil {
				t.Fatalf("Decode timestamp %q: %v", s, err)
			}
			if !ev.Timestamp.Equal(want) {
				t.Fatalf("Timestamp = %v, want %v", ev.Timestamp, want)
			}
		}
	})

	t.Run("envelope absent or unparseable timestamp is zero and event still decodes", func(t *testing.T) {
		for _, ts := range []string{`""`, `" "`, `"not-a-time"`, `"2026-01-01"`, `null`, `12345`, `true`, `{"t":1}`, `[]`} {
			line := fmt.Sprintf(`{"timestamp":%s,"type":"event_msg","payload":{"type":"agent_message","message":"hi"}}`, ts)
			ev, err := Decode([]byte(line), 0)
			if err != nil {
				t.Fatalf("Decode(%s): %v", line, err)
			}
			if !ev.Timestamp.IsZero() {
				t.Fatalf("Timestamp = %v for %s, want zero", ev.Timestamp, ts)
			}
			if ev.Message == nil || ev.Message.Message != "hi" {
				t.Fatalf("Message = %+v for %s, want decoded agent_message", ev.Message, ts)
			}
		}
		ev, err := Decode([]byte(`{"type":"event_msg","payload":{"type":"agent_message","message":"hi"}}`), 0)
		if err != nil || !ev.Timestamp.IsZero() || ev.Message == nil || ev.Message.Message != "hi" {
			t.Fatalf("absent timestamp: ev=%+v err=%v", ev, err)
		}
	})

	t.Run("session_meta timestamp tolerant without dropping the session", func(t *testing.T) {
		valid := `{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"s1","timestamp":"2026-01-01T00:00:00.5Z"}}`
		ev, err := Decode([]byte(valid), 0)
		if err != nil || ev.Session == nil {
			t.Fatalf("valid session_meta: ev=%+v err=%v", ev, err)
		}
		want, _ := time.Parse(time.RFC3339Nano, "2026-01-01T00:00:00.5Z")
		if ev.Session.ID != "s1" || !ev.Session.Timestamp.Equal(want) {
			t.Fatalf("Session = %+v, want id s1 timestamp %v", ev.Session, want)
		}
		for _, ts := range []string{`""`, `"not-a-time"`, `null`, `42`, `true`, `{}`} {
			line := fmt.Sprintf(`{"type":"session_meta","payload":{"id":"s1","cwd":"/w","timestamp":%s}}`, ts)
			ev, err := Decode([]byte(line), 0)
			if err != nil {
				t.Fatalf("Decode session_meta timestamp %s: %v", ts, err)
			}
			if ev.Session == nil || ev.Session.ID != "s1" || ev.Session.Cwd != "/w" {
				t.Fatalf("Session = %+v for timestamp %s, want decoded session", ev.Session, ts)
			}
			if !ev.Session.Timestamp.IsZero() {
				t.Fatalf("Session.Timestamp = %v for %s, want zero", ev.Session.Timestamp, ts)
			}
		}
		var direct SessionMeta
		if err := json.Unmarshal([]byte(`{"id":"s2","timestamp":""}`), &direct); err != nil {
			t.Fatalf("direct unmarshal empty timestamp: %v", err)
		}
		if direct.ID != "s2" || !direct.Timestamp.IsZero() {
			t.Fatalf("direct SessionMeta = %+v", direct)
		}
	})
}

func TestDecodeNonStringPayloadTypeStillDecodesTypedRecords(t *testing.T) {
	cases := []struct {
		name  string
		line  string
		check func(t *testing.T, ev *Event)
	}{
		{
			name: "session_meta",
			line: `{"type":"session_meta","payload":{"type":42,"id":"s1","cwd":"/w","timestamp":"2026-01-01T00:00:00Z"}}`,
			check: func(t *testing.T, ev *Event) {
				if ev.Session == nil || ev.Session.ID != "s1" || ev.Session.Cwd != "/w" || ev.Session.Timestamp.IsZero() {
					t.Fatalf("Session = %+v", ev.Session)
				}
			},
		},
		{
			name: "turn_context",
			line: `{"type":"turn_context","payload":{"type":42,"model":"gpt-5","effort":"high"}}`,
			check: func(t *testing.T, ev *Event) {
				if ev.Context == nil || ev.Context.Model != "gpt-5" || ev.Context.Effort != "high" {
					t.Fatalf("Context = %+v", ev.Context)
				}
			},
		},
		{
			name: "token_usage_record",
			line: `{"type":"token_usage_record","payload":{"type":{"nested":1},"thread_id":"t1","usage":{"input_tokens":5,"output_tokens":2}}}`,
			check: func(t *testing.T, ev *Event) {
				if ev.UsageRecord == nil || ev.UsageRecord.ThreadID != "t1" ||
					ev.UsageRecord.Usage.Input != 5 || ev.UsageRecord.Usage.Output != 2 {
					t.Fatalf("UsageRecord = %+v", ev.UsageRecord)
				}
			},
		},
		{
			name: "history_mutation",
			line: `{"type":"history_mutation","payload":{"type":true,"turn_id":"t1","display_completions":[{"item":{"type":"AgentMessage","id":"m1","content":[{"type":"text","text":"ok"}]}}]}}`,
			check: func(t *testing.T, ev *Event) {
				if ev.HistoryMutation == nil || ev.HistoryMutation.TurnID != "t1" || len(ev.HistoryMutation.DisplayCompletions) != 1 {
					t.Fatalf("HistoryMutation = %+v", ev.HistoryMutation)
				}
				dc := ev.HistoryMutation.DisplayCompletions[0]
				if dc.TurnID != "t1" || dc.Item == nil || dc.Item.TextContent() != "ok" {
					t.Fatalf("DisplayCompletion = %+v", dc)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev, err := Decode([]byte(tc.line), 0)
			if err != nil {
				t.Fatalf("Decode: %v", err)
			}
			if ev.PayloadType != "" {
				t.Fatalf("PayloadType = %q, want empty for non-string type", ev.PayloadType)
			}
			tc.check(t, ev)
		})
	}
}

func TestReaderExportsErrPartialLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "partial.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"session_meta","payload":{"id":"a"}}`+"\n"+`{"type":"event_msg"`), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := NewReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := r.Next(); err != nil {
		t.Fatalf("first Next: %v", err)
	}
	if _, err := r.Next(); !errors.Is(err, ErrPartialLine) {
		t.Fatalf("partial err = %v, want errors.Is(err, rollout.ErrPartialLine)", err)
	}
}

func TestMalformedLineErrorWrapsDecodeCause(t *testing.T) {
	path := writeRollout(t, "{bad\n")
	r, err := NewReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	_, err = r.Next()
	if !errors.Is(err, ErrMalformedLine) {
		t.Fatalf("Next err = %v, want ErrMalformedLine", err)
	}
	var syntaxErr *json.SyntaxError
	if !errors.As(err, &syntaxErr) {
		t.Fatalf("Next err = %v, want wrapped *json.SyntaxError", err)
	}
	if !strings.Contains(err.Error(), "at offset 0") {
		t.Fatalf("Next err = %v, want offset in message", err)
	}

	_, err = ReadAll(path)
	if !errors.Is(err, ErrMalformedLine) {
		t.Fatalf("ReadAll err = %v, want ErrMalformedLine", err)
	}
	var readAllSyntaxErr *json.SyntaxError
	if !errors.As(err, &readAllSyntaxErr) {
		t.Fatalf("ReadAll err = %v, want wrapped *json.SyntaxError", err)
	}
}

func TestReadRawReturnsOwnedCopyAcrossCompaction(t *testing.T) {
	first := `{"type":"world_state","note":"first-line"}`
	big := strings.Repeat("x", 200*1024)
	path := writeRollout(t, first+"\n"+big+"\n"+"tail\n")
	r, err := NewReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	line, offset, err := r.ReadRaw()
	if err != nil || offset != 0 {
		t.Fatalf("first ReadRaw offset=%d err=%v", offset, err)
	}
	if string(line) != first {
		t.Fatalf("first line = %q, want %q", string(line), first)
	}
	// Reading the large following line forces buffer compaction over the
	// bytes that backed the first line.
	if _, _, err := r.ReadRaw(); err != nil {
		t.Fatalf("big ReadRaw: %v", err)
	}
	if _, _, err := r.ReadRaw(); err != nil {
		t.Fatalf("tail ReadRaw: %v", err)
	}
	if string(line) != first {
		t.Fatalf("previously returned line mutated: got %q, want %q", string(line), first)
	}
}

func TestPartialLineReturnsOwnedCopyAcrossCompaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "live-partial.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("{}\n{\"hello\":1"); err != nil {
		t.Fatal(err)
	}
	r, err := NewReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := r.Next(); err != nil {
		t.Fatalf("first Next: %v", err)
	}
	if _, err := r.Next(); !errors.Is(err, ErrPartialLine) {
		t.Fatalf("want ErrPartialLine, got %v", err)
	}
	partial := r.PartialLine()
	if string(partial) != `{"hello":1` {
		t.Fatalf("PartialLine = %q, want %q", string(partial), `{"hello":1`)
	}
	if _, err := f.WriteString("}\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Next(); err != nil {
		t.Fatalf("completed Next: %v", err)
	}
	// Appending another line forces compaction and refill over the buffer
	// that backed the fragment captured above.
	if _, err := f.WriteString(`{"pad":"` + strings.Repeat("Z", 32) + `"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Next(); err != nil {
		t.Fatalf("next line: %v", err)
	}
	if string(partial) != `{"hello":1` {
		t.Fatalf("previously returned partial mutated: got %q, want %q", string(partial), `{"hello":1`)
	}
}

func TestDecodeTolerantTimestampRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var ts string
		if rapid.Bool().Draw(t, "valid") {
			sec := rapid.Int64Range(0, 4_102_444_800).Draw(t, "sec")
			nsec := rapid.IntRange(0, 999_999_999).Draw(t, "nsec")
			loc := rapid.SampledFrom([]*time.Location{
				time.UTC,
				time.FixedZone("offset", 8*3600),
				time.FixedZone("negative", -5*3600-1800),
			}).Draw(t, "loc")
			ts = time.Unix(sec, int64(nsec)).In(loc).Format(time.RFC3339Nano)
		} else {
			ts = rapid.String().Draw(t, "ts")
		}
		// Normalize the string exactly as JSON decoding delivers it.
		raw, err := json.Marshal(ts)
		if err != nil {
			t.Fatalf("marshal %q: %v", ts, err)
		}
		var decoded string
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		want, perr := time.Parse(time.RFC3339Nano, decoded)
		if perr != nil {
			want = time.Time{}
		}

		line := fmt.Sprintf(`{"timestamp":%s,"type":"session_meta","payload":{"id":"s1","timestamp":%s}}`, raw, raw)
		ev, err := Decode([]byte(line), 0)
		if err != nil {
			t.Fatalf("Decode(%s): %v", line, err)
		}
		if ev.Session == nil || ev.Session.ID != "s1" {
			t.Fatalf("session dropped for timestamp %q: %+v", decoded, ev)
		}
		if ev.Timestamp.IsZero() != want.IsZero() || !ev.Timestamp.Equal(want) {
			t.Fatalf("envelope timestamp for %q = %v, want %v", decoded, ev.Timestamp, want)
		}
		if ev.Session.Timestamp.IsZero() != want.IsZero() || !ev.Session.Timestamp.Equal(want) {
			t.Fatalf("session timestamp for %q = %v, want %v", decoded, ev.Session.Timestamp, want)
		}

		// Anything that is not a JSON object is rejected, never silently decoded.
		trimmed := bytes.TrimSpace([]byte(decoded))
		if len(trimmed) == 0 || trimmed[0] != '{' {
			if ev2, err := Decode([]byte(decoded), 0); err == nil {
				t.Fatalf("Decode(%q) = %+v, want non-object error", decoded, ev2)
			}
		}
	})
}
