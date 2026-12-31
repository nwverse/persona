package transcripttail

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/transcript"
)

func BenchmarkLineTime(b *testing.B) {
	pad := strings.Repeat("a", 4096)
	cases := []struct {
		name string
		line []byte
	}{
		{
			name: "compact",
			line: []byte(`{"type":"user","message":{"content":"` + pad + `"},"timestamp":"2026-05-01T12:34:56.789Z"}`),
		},
		{
			name: "spaced",
			line: []byte(`{"type": "user", "message": {"content": "` + pad + `"}, "timestamp": "2026-05-01T12:34:56.789Z"}`),
		},
		{
			name: "escaped_in_body",
			line: []byte(`{"timestamp":"2026-05-01T12:34:56.789Z","message":{"content":"` + pad + ` \"timestamp\":\"2020-01-01T00:00:00Z\""}}`),
		},
		{
			name: "no_timestamp",
			line: []byte(`{"type":"progress","message":{"content":"` + pad + `"}}`),
		},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(tc.line)))
			b.ReportAllocs()
			for b.Loop() {
				_ = LineTime(tc.line)
			}
		})
	}
}

func BenchmarkLineLargeUserClassification(b *testing.B) {
	ts := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	pad64K := strings.Repeat("x", 64<<10)
	pad16K := strings.Repeat("y", 16<<10)

	cases := []struct {
		name string
		line []byte
	}{
		{
			name: "pure_tool_result_64KiB",
			line: []byte(fmt.Sprintf(`{"type":"user","uuid":"r1","sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"%s"}]}}`, ts, pad64K)),
		},
		{
			name: "pure_tool_result_64KiB_quoting_markers",
			line: []byte(fmt.Sprintf(`{"type":"user","uuid":"r2","sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"docs mention [Request interrupted by user] and <bash-stdout> %s"}]}}`, ts, pad64K)),
		},
		{
			name: "large_plain_prompt_64KiB",
			line: []byte(fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":"please inspect this log: %s"}}`, ts, pad64K)),
		},
		{
			name: "large_interrupt_16KiB",
			line: []byte(fmt.Sprintf(`{"type":"user","uuid":"i1","sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":"<persona-context>%s</persona-context>\n[Request interrupted by user]"}}`, ts, pad16K)),
		},
		{
			name: "large_local_command_stdout_16KiB_escaped",
			line: []byte(fmt.Sprintf(`{"type":"user","uuid":"lo1","sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":"\u003clocal-command-stdout\u003e%s\u003c/local-command-stdout\u003e"}}`, ts, pad16K)),
		},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(tc.line)))
			b.ReportAllocs()
			for b.Loop() {
				var tm transcript.Meta
				Line(tc.line, &tm, nil)
			}
		})
	}
}

func BenchmarkLastWordsBeforeLargeToolResults(b *testing.B) {
	t0 := time.Date(2026, 12, 26, 13, 0, 0, 0, time.UTC)
	lines := []string{
		fmt.Sprintf(`{"type":"user","uuid":"u1","timestamp":%q,"permissionMode":"default","message":{"role":"user","content":"ask"}}`, t0.Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","timestamp":%q,"message":{"id":"m1","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Final answer."}]}}`, t0.Add(time.Second).Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","timestamp":%q,"durationMs":1000}`, t0.Add(2*time.Second).Format(time.RFC3339)),
	}
	pad48K := strings.Repeat("z", 48<<10)
	for i := range 6 {
		ts := t0.Add(time.Duration(i+3) * time.Second).Format(time.RFC3339)
		lines = append(lines,
			fmt.Sprintf(`{"type":"user","uuid":"r%d","sessionId":"s1","entrypoint":"sdk-cli","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t%d","content":"%s"}]}}`, i, ts, i, pad48K),
		)
	}
	path := filepath.Join(b.TempDir(), "words.jsonl")
	raw := []byte(strings.Join(lines, "\n") + "\n")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		b.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		b.Fatal(err)
	}
	defer f.Close()

	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		text, ok := LastWordsBefore(f, int64(len(raw)))
		if text != "Final answer." || !ok {
			b.Fatalf("LastWordsBefore = (%q, %v)", text, ok)
		}
	}
}
