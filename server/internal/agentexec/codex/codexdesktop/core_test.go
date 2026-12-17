package codexdesktop

import (
	"bufio"
	"bytes"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func boundaryLine(kind string) []byte {
	return []byte(`{"type":"event_msg","payload":{"type":"` + kind + `"}}` + "\n")
}

func TestTurnScanForwardTracksLatestBoundaryAndOffset(t *testing.T) {
	var buf bytes.Buffer
	buf.Write(boundaryLine("task_started"))
	buf.Write([]byte(`{"type":"other"}` + "\n"))
	buf.Write(boundaryLine("task_complete"))

	wantLen := int64(buf.Len())
	s := NewTurnScan(proto.StatusDone, 0, false)
	if err := s.Scan(bufio.NewReader(&buf), 1<<20); err != nil {
		t.Fatal(err)
	}
	if s.Status() != proto.StatusDone {
		t.Fatalf("status = %q, want done", s.Status())
	}
	if s.Offset() != wantLen {
		t.Fatalf("offset = %d, want %d", s.Offset(), wantLen)
	}
}

func TestBackwardTurnStatusFindsLatestBoundary(t *testing.T) {
	var buf bytes.Buffer
	buf.Write(boundaryLine("task_started"))
	buf.Write(boundaryLine("task_complete"))
	buf.Write([]byte(`{"type":"trailing"}`)) // unfinished last line, no newline

	status, off := BackwardTurnStatus(bytes.NewReader(buf.Bytes()), int64(buf.Len()), 1<<20, proto.StatusDone)
	if status != proto.StatusDone {
		t.Fatalf("status = %q, want done", status)
	}
	if off <= 0 || off >= int64(buf.Len()) {
		t.Fatalf("offset = %d out of range [0,%d)", off, buf.Len())
	}
}

func TestResolvePlacementIdleAndInterrupt(t *testing.T) {
	if p := ResolvePlacement(proto.StatusDone, false, true, false, false, true); p.Status() != proto.StatusIdle {
		t.Fatalf("unread done should be idle: %q", p.Status())
	}
	if p := ResolvePlacement(proto.StatusDone, true, true, true, false, true); p.Status() != proto.StatusIdle {
		t.Fatalf("subagent done should be idle: %q", p.Status())
	}
	p := ResolvePlacement(proto.StatusWorking, false, true, true, false, true)
	if p.Status() != proto.StatusWorking || !p.EnableInterrupt() {
		t.Fatalf("working sendable should keep working + interrupt, got %q %v", p.Status(), p.EnableInterrupt())
	}
	if p := ResolvePlacement(proto.StatusWorking, true, true, true, false, true); p.EnableInterrupt() {
		t.Fatal("subagent must not expose interrupt")
	}
	if p := ResolvePlacement(proto.StatusWorking, false, true, true, false, false); p.EnableInterrupt() {
		t.Fatal("session without send capability must not expose interrupt")
	}
}

func TestChatFactsEligibility(t *testing.T) {
	// A desktop vscode thread corroborated by a matching DB row is a chat.
	f := ChatFacts{desktop: true, originVSCode: true, listed: true,
		dbFound: true, dbSource: "vscode", dbOriginator: "Codex Desktop"}
	if !f.Eligible() {
		t.Fatal("corroborated desktop vscode thread should be eligible")
	}
	// An exec origin is never a chat even when desktop-shaped.
	f = ChatFacts{exec: true, desktop: true, originVSCode: true, listed: true,
		dbFound: true, dbSource: "vscode", dbOriginator: "Codex Desktop"}
	if f.Eligible() {
		t.Fatal("exec origin must be ineligible")
	}
	// A gone rollout is eligible only when a DB row exists and is not a subagent.
	if (ChatFacts{pathGone: true, goneFound: true}).Eligible() != true {
		t.Fatal("gone non-subagent DB thread should be eligible")
	}
	if (ChatFacts{pathGone: true, goneFound: true, goneSub: true}).Eligible() {
		t.Fatal("gone subagent DB thread must be ineligible")
	}
}
