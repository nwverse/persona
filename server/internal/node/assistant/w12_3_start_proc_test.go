package assistant

import (
	"strings"
	"testing"
	"time"
)

// startFailureProc implements only the StartProc surface StartFailure reads;
// the embedded interface supplies the remaining methods and fails if a
// future change reaches one of them on this path.
type startFailureProc struct {
	StartProc

	exited     chan struct{}
	stderrDone chan struct{}
	lines      []string
	id         string
	launcher   string
	born       time.Time

	redactCalls int
	redactInput string
	redactOut   string
}

func newStartFailureProc(id string, lines []string) *startFailureProc {
	exited := make(chan struct{})
	close(exited)
	stderrDone := make(chan struct{})
	close(stderrDone)
	return &startFailureProc{
		exited:     exited,
		stderrDone: stderrDone,
		lines:      lines,
		id:         id,
		launcher:   "mycc",
		born:       time.Now(),
	}
}

func (p *startFailureProc) Exited() <-chan struct{}     { return p.exited }
func (p *startFailureProc) StderrDone() <-chan struct{} { return p.stderrDone }
func (p *startFailureProc) StderrTail() []string        { return p.lines }
func (p *startFailureProc) Launcher() string            { return p.launcher }
func (p *startFailureProc) ID() string                  { return p.id }
func (p *startFailureProc) Born() time.Time             { return p.born }
func (p *startFailureProc) RedactSecrets(s string) string {
	p.redactCalls++
	p.redactInput = s
	// Mirror the node redactor for the synthetic token in the fixture.
	p.redactOut = strings.ReplaceAll(s, startFailureToken, "<redacted>")
	return p.redactOut
}

const startFailureToken = "sk-synthetic-4406-000111222333444555666777888999"

func TestStartFailureRedactsSecretsAndRestoresConversationID(t *testing.T) {
	const id = "a4406000-0000-4000-8000-000000000016"
	proc := newStartFailureProc(id, []string{
		"+ export ANTHROPIC_AUTH_TOKEN=" + startFailureToken,
		"session " + id + " gone",
	})

	err := StartFailure(proc)
	if err == nil {
		t.Fatal("StartFailure returned nil error")
	}
	msg := err.Error()

	if strings.Contains(msg, startFailureToken) {
		t.Fatalf("start failure leaks the secret: %q", msg)
	}
	if !strings.Contains(msg, "ANTHROPIC_AUTH_TOKEN=<redacted>") {
		t.Fatalf("redacted secret line missing from error: %q", msg)
	}
	// The conversation id is protected from the masker via the NUL placeholder
	// while redaction runs, then restored verbatim into the client error.
	if proc.redactCalls != 1 {
		t.Fatalf("RedactSecrets calls = %d, want 1", proc.redactCalls)
	}
	if strings.Contains(proc.redactInput, id) {
		t.Fatalf("conversation id reached the redactor unprotected: %q", proc.redactInput)
	}
	if !strings.Contains(proc.redactInput, "\x00") {
		t.Fatalf("redactor input missing the id placeholder: %q", proc.redactInput)
	}
	if !strings.Contains(msg, id) {
		t.Fatalf("conversation id was not restored into the error: %q", msg)
	}
}

func TestStartFailureRedactsWithoutConversationID(t *testing.T) {
	proc := newStartFailureProc("", []string{
		"export ANTHROPIC_AUTH_TOKEN=" + startFailureToken,
	})

	err := StartFailure(proc)
	if err == nil {
		t.Fatal("StartFailure returned nil error")
	}
	if strings.Contains(err.Error(), startFailureToken) {
		t.Fatalf("start failure leaks the secret: %q", err.Error())
	}
	if proc.redactCalls != 1 {
		t.Fatalf("RedactSecrets calls = %d, want 1", proc.redactCalls)
	}
	// With no id the placeholder is the id itself, so nothing is substituted;
	// the redactor still receives and masks the raw tail.
	if !strings.Contains(proc.redactInput, startFailureToken) {
		t.Fatalf("redactor should receive the raw tail for masking: %q", proc.redactInput)
	}
}
