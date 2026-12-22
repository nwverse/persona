package nodekit

import "testing"

func TestPreboundMCPResolve(t *testing.T) {
	var p PreboundMCP
	p.Note("agy-rt-1", "prebound-u1", true)
	p.Note("disabled-1", "prebound-u2", false)
	p.Note("same-id", "same-id", true)

	if got := p.Resolve("agy-rt-1", "::"); got != "prebound-u1" {
		t.Fatalf("Resolve(agy-rt-1) = %q, want prebound-u1", got)
	}
	if got := p.Resolve("agy-rt-1::child", "::"); got != "prebound-u1" {
		t.Fatalf("Resolve(subagent) = %q, want prebound-u1", got)
	}
	if got := p.Resolve("same-id", "::"); got != "same-id" {
		t.Fatalf("Resolve(same-id) = %q, want same-id", got)
	}
	if got := p.Resolve("other", "::"); got != "other" {
		t.Fatalf("Resolve(other) = %q, want other", got)
	}
}
