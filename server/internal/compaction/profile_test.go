package compaction

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCompactCheckpoint(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "room.jsonl")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	write := func(id, role, s string) {
		if err := json.NewEncoder(f).Encode(map[string]any{"sessionId": id, "type": role, "message": map[string]any{"content": s}}); err != nil {
			t.Fatal(err)
		}
	}
	write("other", "user", "must exclude")
	write("room", "user", "Which design?\nCorrection: must fit 20 MB.")
	write("room", "assistant", "docs/file.md:32 measured 18 MB\nRejected A because of cost\nVerify B?")
	write("room", "user", "unrelated fragment")
	f.Close()
	for p, want := range map[CompactionProfile]int{Delivery: 4096, Discussion: 10240} {
		if p.Budget() != want || !Capture(dir, "room", file, p) {
			t.Fatal(p)
		}
		raw := Load(dir, "room")
		block := Restore(raw, p)
		if !utf8.ValidString(block) || len(block) > want || strings.Contains(block, "fragment") || strings.Contains(block, "exclude") || Load(dir, "other") != "" {
			t.Fatal(block)
		}
		for _, s := range []string{"Which design", "Correction", "20 MB", "docs/file.md:32", "Rejected A", "Verify B"} {
			if !strings.Contains(block, s) {
				t.Fatal(s, block)
			}
		}
		if Capture(dir, "room", file+"missing", p) || Restore(strings.Repeat("界", want), p) != "" {
			t.Fatal("accepted invalid checkpoint")
		}
	}
}
func TestCompactLastSummary(t *testing.T) {
	jsonl := strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":"第一个问题"}}`,
		`{"type":"user","isCompactSummary":true,"message":{"role":"user","content":"旧的摘要"}}`,
		`{"type":"system","subtype":"compact_boundary"}`,
		`{"type":"user","isCompactSummary":true,"message":{"role":"user","content":[{"type":"text","text":"示例摘要"}]}}`,
		`{"type":"user","message":{"role":"user","content":"之后的问题"}}`,
	}, "\n")
	summary, at := LastSummary(strings.NewReader(jsonl))
	if summary != "示例摘要" || at != 4 {
		t.Fatalf("claude: %q at %d", summary, at)
	}
	if summary, at := LastSummary(strings.NewReader(`{"type":"compacted","payload":{"message":"Codex 的摘要"}}`)); summary != "Codex 的摘要" || at != 1 {
		t.Fatalf("codex: %q at %d", summary, at)
	}
	if summary, at := LastSummary(strings.NewReader(`{"type":"user","message":{"role":"user","content":"x"}}`)); summary != "" || at != 0 {
		t.Fatalf("never compacted: %q at %d", summary, at)
	}

}
