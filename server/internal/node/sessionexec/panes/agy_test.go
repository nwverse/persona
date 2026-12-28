package panes

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

const (
	agyConvA = "aaaaaaaa-1111-4222-8333-444444444444"
	agyConvB = "bbbbbbbb-1111-4222-8333-444444444444"
	agyConvC = "cccccccc-1111-4222-8333-444444444444"
)

func agyPaneRow(pane, conversation string) host.Agent {
	a := host.Agent{Agent: agyAgent, PaneID: pane}
	if conversation != "" {
		a.AgentSession = &host.AgentSession{Source: agyHerdrSource, Agent: agyAgent, Kind: "id", Value: conversation}
	}
	return a
}

// agyBooks has each pane listed once, live under "row-<pane>", with the conversation the host names for it.
func agyBooks(rows map[string]string) (*PaneBook, *HostBook) {
	b, hosts, listed := &PaneBook{agents: map[string]host.Agent{}}, &HostBook{}, []host.Agent{}
	for pane, conversation := range rows {
		a := agyPaneRow(pane, conversation)
		b.agents["row-"+pane] = a
		listed = append(listed, a)
	}
	hosts.AcceptAnswer(host.Herdr, 1, listed, nil)
	return b, hosts
}

func TestAgyConversationTakesOnlyKnownReporters(t *testing.T) {
	good := agyPaneRow("w1:p1", agyConvA)
	presence := agyPaneRow("w1:p1", agyConvA)
	presence.AgentSession.Source = AgyPresenceSource
	if AgyConversation(good) != agyConvA || AgyConversation(presence) != agyConvA {
		t.Fatal("a known reporter was not taken")
	}
	for name, change := range map[string]func(*host.Agent){
		"another source": func(a *host.Agent) { a.AgentSession.Source = "custom:persona" },
		"another agent":  func(a *host.Agent) { a.Agent = "claude" },
		"another kind":   func(a *host.Agent) { a.AgentSession.Kind = "path" },
		"upper case":     func(a *host.Agent) { a.AgentSession.Value = "AAAAAAAA-1111-4222-8333-444444444444" },
		"no session":     func(a *host.Agent) { a.AgentSession = nil },
	} {
		a := agyPaneRow("w1:p1", agyConvA)
		change(&a)
		if got := AgyConversation(a); got != "" {
			t.Errorf("%s: taken as %q", name, got)
		}
	}
}

func TestAgyReportAfterAnother(t *testing.T) {
	t0, t1 := time.Unix(100, 0), time.Unix(200, 0)
	running := AgyReport{conversation: agyConvA, path: "a", event: "PreInvocation", at: t0, promptDigest: "turn", invocationSteps: 7, toolReports: 2, loopbackAddr: "addr", pid: 42}
	report := func(conversation, event string) AgyReport { return NewAgyReport(conversation, "new", event, t1) }
	for name, tc := range map[string]struct {
		in, want AgyReport
		shows    bool
	}{
		"a tool lands": {report(agyConvA, agyToolLanded).WithTurn("tool", 99, true),
			AgyReport{conversation: agyConvA, path: "a", event: "PreInvocation", at: t1, promptDigest: "turn", invocationSteps: 7, toolReports: 3, loopbackAddr: "addr", pid: 42}, true},
		"the turn stops": {report(agyConvA, "Stop").WithTurn("turn", 0, true),
			AgyReport{conversation: agyConvA, path: "new", event: "Stop", at: t1, promptDigest: "turn", invocationSteps: 7, settled: true, toolReports: 2, loopbackAddr: "addr", pid: 42}, true},
		"another prompt stops": {report(agyConvA, "Stop").WithTurn("other", 5, true),
			AgyReport{conversation: agyConvA, path: "new", event: "Stop", at: t1, promptDigest: "other", loopbackAddr: "addr", pid: 42}, true},
		"the next step": {report(agyConvA, "PreInvocation").WithTurn("turn", 8, true).WithProcess("addr2", 43),
			AgyReport{conversation: agyConvA, path: "new", event: "PreInvocation", at: t1, promptDigest: "turn", invocationSteps: 8, loopbackAddr: "addr2", pid: 43}, true},
		"another conversation": {report(agyConvB, agyToolLanded).WithTurn("", 99, true),
			AgyReport{conversation: agyConvB, path: "new", event: agyToolLanded, at: t1}, true},
	} {
		if got := tc.in.after(running); got != tc.want || running.shows(got) != tc.shows {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
	quiet := running
	quiet.path, quiet.at, quiet.loopbackAddr, quiet.pid = "b", t1, "addr2", 43
	if running.shows(quiet) {
		t.Error("the endpoint and the time alone made a new list")
	}
}

// A clear between a hook's judgement and its report ends the judgement, although no report was there before or after.
func TestAgyReportIsJudgedAgainAfterAClear(t *testing.T) {
	b, hosts := agyBooks(map[string]string{"w1:p1": ""})
	judged := NewAgyJudged(b.AgyReport("w1:p1").Conversation(), b.AgyClearedSet("w1:p1"))
	b.ClearAgyPane(hosts, "w1:p1", agyConvA)
	late := NewAgyReport(agyConvA, "", "Stop", time.Unix(1, 0))
	if _, ok := b.NoteAgyReport("w1:p1", judged, late); ok {
		t.Error("the report of a conversation left behind meanwhile was taken")
	}
	if b.SeedAgyParent("w1:p1", judged, agyConvA, late) {
		t.Error("a conversation left behind meanwhile came back through its subagent")
	}
	if got := b.AgyReport("w1:p1"); got != (AgyReport{}) {
		t.Errorf("the pane reports %+v", got)
	}
	judged = NewAgyJudged("", b.AgyClearedSet("w1:p1"))
	if _, ok := b.NoteAgyReport("w1:p1", judged, NewAgyReport(agyConvB, "", "Stop", time.Unix(1, 0))); !ok {
		t.Error("the fresh conversation was refused")
	}
	if _, ok := b.NoteAgyReport("w1:p1", judged, NewAgyReport(agyConvC, "", "Stop", time.Unix(1, 0))); ok {
		t.Error("a report judged against an older one was taken")
	}
}

// What a look led to is taken only while the look holds.
func TestAgySettleAfterTheLook(t *testing.T) {
	const pane, id = "w1:p1", "row-w1:p1"
	for name, tc := range map[string]struct {
		meanwhile func(b *PaneBook, hosts *HostBook)
		want      AgySettled
	}{
		"nothing": {func(*PaneBook, *HostBook) {}, AgyTaken},
		"another report": {func(b *PaneBook, _ *HostBook) {
			b.NoteAgyReport(pane, NewAgyJudged("", nil), NewAgyReport(agyConvC, "", "Stop", time.Unix(1, 0)))
		}, AgyStale},
		"left behind":         {func(b *PaneBook, _ *HostBook) { b.clearAgy(pane, agyConvB) }, AgyLeft},
		"another left behind": {func(b *PaneBook, _ *HostBook) { b.clearAgy(pane, agyConvC) }, AgyStale},
		"another pane's": {func(_ *PaneBook, hosts *HostBook) {
			hosts.AcceptAnswer(host.Orca, 1, []host.Agent{agyPaneRow("orca:t:l", agyConvB)}, nil)
		}, AgyContested},
	} {
		b, hosts := agyBooks(map[string]string{pane: agyConvA})
		b.agyBound = map[string]AgyBinding{pane: NewAgyBinding(agyConvC, false, AgyPair{})}
		look, known, ok := b.LookAgy(hosts, id, pane)
		if !ok || known != "" {
			t.Fatalf("%s: look known %q ok %v", name, known, ok)
		}
		tc.meanwhile(b, hosts)
		next := NewAgyBinding(agyConvB, true, look.Pair()) // the reported conversation is a subagent of this one
		if got := b.SettleAgy(hosts, id, pane, look, next); got != tc.want {
			t.Errorf("%s: settled as %v, want %v", name, got, tc.want)
		}
		want := AgyBinding{}
		switch tc.want {
		case AgyTaken:
			want = next
		case AgyStale:
			want = NewAgyBinding(agyConvC, false, AgyPair{})
		}
		if got := b.AgyBound(pane); got != want {
			t.Errorf("%s: bound to %+v, want %+v", name, got, want)
		}
	}
}

func TestAgyLookEndsABindingNothingSpeaksFor(t *testing.T) {
	const pane = "w1:p1"
	b, hosts := agyBooks(map[string]string{pane: agyConvA})
	bound := NewAgyBinding(agyConvA, true, NewAgyPair(agyConvA, ""))
	b.agyBound = map[string]AgyBinding{pane: bound}
	if _, known, ok := b.LookAgy(hosts, "row-"+pane, pane); !ok || known != agyConvA {
		t.Fatalf("a binding for these very reports was looked up again: %q %v", known, ok)
	}
	if _, _, ok := b.LookAgy(hosts, "", pane); ok || b.AgyBound(pane) != (AgyBinding{}) {
		t.Error("the binding of a pane no row speaks for stayed")
	}
}

func TestSweepAgy(t *testing.T) {
	const pane = "w1:p1"
	now := time.Unix(1000, 0)
	own := map[string]bool{pane: true}
	idle := map[string]bool{pane: false}
	for name, tc := range map[string]struct {
		rows                   map[string]host.Agent
		scan                   AgyScan
		hosts                  string // what the host still names raw
		bound, report, cleared bool
		boundTo, reported      string
		reportAge              time.Duration
	}{
		"the fresh conversation is known": {rows: map[string]host.Agent{"r": agyPaneRow(pane, agyConvB)}, scan: NewAgyScan(own, nil, idle, now),
			boundTo: agyConvB, reported: agyConvB, bound: true, report: true},
		"the host still names the old one": {rows: map[string]host.Agent{"r": agyPaneRow(pane, agyConvB)}, scan: NewAgyScan(own, nil, idle, now),
			hosts: agyConvA, boundTo: agyConvB, reported: agyConvB, bound: true, report: true, cleared: true},
		"the fresh conversation is not known": {rows: map[string]host.Agent{"r": agyPaneRow(pane, "")}, scan: NewAgyScan(own, nil, idle, now),
			reported: agyConvB, report: true, cleared: true},
		"another agent": {rows: map[string]host.Agent{"r": {Agent: "claude", PaneID: pane}}, scan: NewAgyScan(nil, nil, idle, now),
			boundTo: agyConvB, reported: agyConvB},
		"gone":                                {scan: NewAgyScan(nil, nil, idle, now), boundTo: agyConvB, reported: agyConvB, reportAge: AgyReportGrace + 1},
		"gone, just reported":                 {scan: NewAgyScan(nil, nil, idle, now), boundTo: agyConvB, reported: agyConvB, reportAge: AgyReportGrace, report: true},
		"gone, restarting":                    {scan: NewAgyScan(nil, nil, own, now), reported: agyConvB, report: true, cleared: true},
		"gone, cleared since the scan looked": {scan: NewAgyScan(nil, nil, nil, now), reported: agyConvB, report: true, cleared: true},
		"its host did not answer":             {scan: NewAgyScan(nil, map[string]bool{host.Orca: true}, idle, now), reported: agyConvB, report: true, cleared: true},
	} {
		b, hosts := &PaneBook{}, &HostBook{}
		b.clearAgy(pane, agyConvA)
		b.agyReports = map[string]AgyReport{pane: NewAgyReport(tc.reported, "", "Stop", now.Add(-tc.reportAge))}
		if tc.boundTo != "" {
			b.agyBound = map[string]AgyBinding{pane: NewAgyBinding(tc.boundTo, true, AgyPair{})}
		}
		if tc.hosts != "" {
			hosts.AcceptAnswer(host.Herdr, 1, nil, map[string]string{pane: tc.hosts})
		}
		b.CommitScan(&rowGrants{}, hosts, NewScanPlan(tc.rows, nil, tc.scan))
		bound, report, cleared := b.AgyBound(pane) != (AgyBinding{}), b.AgyReport(pane) != (AgyReport{}), b.AgyCleared(pane, agyConvA)
		if bound != tc.bound || report != tc.report || cleared != tc.cleared {
			t.Errorf("%s: bound %v report %v cleared %v, want %v %v %v", name, bound, report, cleared, tc.bound, tc.report, tc.cleared)
		}
	}
}
