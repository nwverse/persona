package tuisubmit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s.jsonl")
	var b []byte
	for _, l := range lines {
		b = append(b, l...)
		b = append(b, '\n')
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTranscriptSeesPlainUserPrompt(t *testing.T) {
	p := writeTranscript(t, `{"type":"user","message":{"role":"user","content":"please fix the login flow now"}}`)
	tr := newTranscript(p, 0, "please fix the login flow now")
	if !tr.seen() {
		t.Fatal("plain user prompt not seen")
	}
}

func TestTranscriptSeesLongPasteWrapped(t *testing.T) {
	body := "line one of the incident report\nline two with enough words to identify it uniquely"
	content, _ := json.Marshal("<pasted_content id=\"123\">\n" + body + "\n</pasted_content id=\"123\">")
	line, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": json.RawMessage(content)}})
	p := writeTranscript(t, string(line))
	tr := newTranscript(p, 0, body)
	if !tr.seen() {
		t.Fatal("wrapped long paste not seen")
	}
}

func TestTranscriptIgnoresOldBytesBeforeOffset(t *testing.T) {
	old := `{"type":"user","message":{"content":"an older unrelated message that was already there"}}`
	p := writeTranscript(t, old)
	st, _ := os.Stat(p)
	tr := newTranscript(p, st.Size(), "new prompt after restart")
	if tr.seen() {
		t.Fatal("old transcript bytes counted as the new prompt")
	}
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString(`{"type":"user","message":{"content":"new prompt after restart"}}` + "\n")
	_ = f.Close()
	if !tr.seen() {
		t.Fatal("new prompt after offset not seen")
	}
}

func TestTranscriptQueueEnqueueCounts(t *testing.T) {
	line := `{"type":"queue-operation","operation":"enqueue","content":"queued words that identify this prompt"}`
	p := writeTranscript(t, line)
	tr := newTranscript(p, 0, "queued words that identify this prompt")
	if !tr.seen() {
		t.Fatal("queued enqueue prompt not seen")
	}
}

func TestNormalizedPrefixStable(t *testing.T) {
	a := normalizedPrefix("hello   world\nagain")
	b := normalizedPrefix("hello world again")
	if string(a) != string(b) {
		t.Fatalf("normalization differs: %q vs %q", a, b)
	}
}
