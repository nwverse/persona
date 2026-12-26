package channelpace_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeOwnershipHost struct {
	canonical       map[string]string
	nodeSessions    map[[2]string]proto.Session
	nodeErr         map[[2]string]bool
	subagentLaunch  map[[2]string]bool
	custodyFound    map[[2]string]bool
	custodyResolved map[[2]string]bool
	custodyOrigin   map[[2]string]string
	originFound     map[string]bool
	originByStart   map[string]bool
	originVisitor   map[string]bool
	originMachine   map[string]string
	starting        map[[2]string]bool
	personaCardsOn  bool
	ledger          channelpace.Ledger
	reannounced     []proto.Interaction
}

func (f *fakeOwnershipHost) Canonical(m string) string {
	if c, ok := f.canonical[m]; ok {
		return c
	}
	return m
}

func (f *fakeOwnershipHost) SameMachine(a, b string) bool {
	return f.Canonical(a) == f.Canonical(b)
}

func (f *fakeOwnershipHost) ReadNodeSession(machine, session string) (startedByPersona, found, failed bool) {
	key := [2]string{f.Canonical(machine), session}
	if f.nodeErr[key] {
		return false, false, true
	}
	row, ok := f.nodeSessions[key]
	return row.StartedByPersona, ok, false
}

func (f *fakeOwnershipHost) HasSubagentLaunch(_ context.Context, machine, session string) bool {
	return f.subagentLaunch[[2]string{f.Canonical(machine), session}]
}

func (f *fakeOwnershipHost) ReadCustodyLaunch(_ context.Context, machine, session string) (found, hasResolvedLaunch bool, origin string) {
	key := [2]string{f.Canonical(machine), session}
	return f.custodyFound[key], f.custodyResolved[key], f.custodyOrigin[key]
}

func (f *fakeOwnershipHost) ReadStartOrigin(_ context.Context, machine, session string) (found, byStart, visitor, machineMatches bool) {
	if !f.originFound[session] {
		return false, false, false, false
	}
	om := f.originMachine[session]
	return true, f.originByStart[session], f.originVisitor[session], om == "" || f.SameMachine(machine, om)
}

func (f *fakeOwnershipHost) StartingAssistant(machine, session string) bool {
	return f.starting[[2]string{f.Canonical(machine), session}]
}

func (f *fakeOwnershipHost) NodeOwnedFallback(machine, session string) bool {
	return f.ledger.NodeOwned(f.Canonical(machine), session)
}

func (f *fakeOwnershipHost) PersonaCardsActive(_ context.Context) bool {
	return f.personaCardsOn
}

func (f *fakeOwnershipHost) ObserveSessionsOwned(machine string, sessions []proto.Session) []proto.Interaction {
	canon := f.Canonical(machine)
	f.ledger.UpdateNodeOwned(canon, sessions)
	return f.ledger.TakeOwnershipCandidatesForSessions(canon, sessions, f.SameMachine)
}

func (f *fakeOwnershipHost) TakeOwnershipSession(machine, session string) []proto.Interaction {
	return f.ledger.TakeOwnershipCandidatesForSession(f.Canonical(machine), session, f.SameMachine)
}

func (f *fakeOwnershipHost) ReannounceLark(ix proto.Interaction) {
	f.reannounced = append(f.reannounced, ix)
}

func TestPersonaStartedFailClosedAndLaunchSources(t *testing.T) {
	base := func() *fakeOwnershipHost {
		return &fakeOwnershipHost{
			nodeSessions:    map[[2]string]proto.Session{},
			nodeErr:         map[[2]string]bool{},
			subagentLaunch:  map[[2]string]bool{},
			custodyFound:    map[[2]string]bool{},
			custodyResolved: map[[2]string]bool{},
			custodyOrigin:   map[[2]string]string{},
			originFound:     map[string]bool{},
			originByStart:   map[string]bool{},
			originVisitor:   map[string]bool{},
			originMachine:   map[string]string{},
			starting:        map[[2]string]bool{},
		}
	}

	ix := proto.Interaction{ID: "ix_1", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission}

	t.Run("missing session or machine fails closed", func(t *testing.T) {
		h := base()
		if channelpace.PersonaStarted(context.Background(), h, proto.Interaction{ID: "ix_0", MachineID: "mac"}) {
			t.Fatal("empty session_id must fail closed")
		}
		if channelpace.PersonaStarted(context.Background(), h, proto.Interaction{ID: "ix_0", SessionID: "s1"}) {
			t.Fatal("empty machine_id must fail closed")
		}
	})

	t.Run("unverified session stays out of scope", func(t *testing.T) {
		h := base()
		if channelpace.PersonaStarted(context.Background(), h, ix) {
			t.Fatal("unverified session must fail closed")
		}
	})

	t.Run("independent desktop session on same machine excluded", func(t *testing.T) {
		h := base()
		h.nodeSessions[[2]string{"mac", "s_persona"}] = proto.Session{SessionID: "s_persona", StartedByPersona: true}
		h.nodeSessions[[2]string{"mac", "s1"}] = proto.Session{SessionID: "s1", StartedByPersona: false}
		if !channelpace.PersonaStarted(context.Background(), h, proto.Interaction{ID: "ix_p", MachineID: "mac", SessionID: "s_persona"}) {
			t.Fatal("node StartedByPersona=true should be admitted")
		}
		if channelpace.PersonaStarted(context.Background(), h, ix) {
			t.Fatal("independent desktop session with StartedByPersona=false must be excluded")
		}
	})

	t.Run("manual todo custody without resolved launch stays excluded", func(t *testing.T) {
		h := base()
		h.nodeSessions[[2]string{"mac", "s1"}] = proto.Session{SessionID: "s1", StartedByPersona: false}
		h.custodyFound[[2]string{"mac", "s1"}] = true
		h.custodyOrigin[[2]string{"mac", "s1"}] = "todo"
		if channelpace.PersonaStarted(context.Background(), h, ix) {
			t.Fatal("todo-only custody without resolved launch must not admit a manually linked desktop session")
		}
	})

	t.Run("manager subagent launch record admits before node list catches up", func(t *testing.T) {
		h := base()
		h.subagentLaunch[[2]string{"mac", "s1"}] = true
		if !channelpace.PersonaStarted(context.Background(), h, ix) {
			t.Fatal("manager subagent launch record must admit Persona-started agent")
		}
	})

	t.Run("durable custody with resolved launch or launch origin admits", func(t *testing.T) {
		h := base()
		h.custodyFound[[2]string{"mac", "s1"}] = true
		h.custodyResolved[[2]string{"mac", "s1"}] = true
		h.custodyOrigin[[2]string{"mac", "s1"}] = "todo"
		if !channelpace.PersonaStarted(context.Background(), h, ix) {
			t.Fatal("durable custody with ResolvedLaunch must admit")
		}
		h2 := base()
		h2.custodyFound[[2]string{"mac", "s1"}] = true
		h2.custodyOrigin[[2]string{"mac", "s1"}] = "dispatch"
		if !channelpace.PersonaStarted(context.Background(), h2, ix) {
			t.Fatal("durable custody with launch origin must admit")
		}
	})

	t.Run("start origin admits owner assistant chat but rejects backfill and visitor", func(t *testing.T) {
		h := base()
		h.originFound["s1"] = true
		h.originByStart["s1"] = true
		h.originMachine["s1"] = "mac"
		if !channelpace.PersonaStarted(context.Background(), h, ix) {
			t.Fatal("originByStart owner conversation must admit")
		}

		hBackfill := base()
		hBackfill.originFound["s1"] = true
		hBackfill.originByStart["s1"] = false
		hBackfill.originMachine["s1"] = "mac"
		if channelpace.PersonaStarted(context.Background(), hBackfill, ix) {
			t.Fatal("backfill origin must fail closed")
		}

		hVisitor := base()
		hVisitor.originFound["s1"] = true
		hVisitor.originByStart["s1"] = true
		hVisitor.originVisitor["s1"] = true
		hVisitor.originMachine["s1"] = "mac"
		if channelpace.PersonaStarted(context.Background(), hVisitor, ix) {
			t.Fatal("visitor conversation must not enter owner Persona-started scope")
		}
	})

	t.Run("node lookup failure fails closed without stale fallback", func(t *testing.T) {
		h := base()
		h.ledger.UpdateNodeOwned("mac", []proto.Session{{SessionID: "s1", StartedByPersona: true}})
		h.nodeErr[[2]string{"mac", "s1"}] = true
		if channelpace.PersonaStarted(context.Background(), h, ix) {
			t.Fatal("node lookup error without manager launch record must fail closed")
		}
	})
}

func TestDelayedOwnershipUpdateReannouncesOnceAndRespectsEndedAndToggle(t *testing.T) {
	t0 := time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC)
	h := &fakeOwnershipHost{personaCardsOn: true}
	ixPersona := proto.Interaction{ID: "ix_p", MachineID: "mac", SessionID: "s_persona", Kind: proto.IxQuestion, CreatedAt: t0}
	ixDesktop := proto.Interaction{ID: "ix_d", MachineID: "mac", SessionID: "s_desktop", Kind: proto.IxPermission, CreatedAt: t0}
	ixEnded := proto.Interaction{ID: "ix_e", MachineID: "mac", SessionID: "s_ended", Kind: proto.IxPlan, CreatedAt: t0}
	ixPrivate := proto.Interaction{ID: "ix_priv", MachineID: "mac", SessionID: "s_persona", Kind: proto.IxQuestion, Private: true, CreatedAt: t0}

	for _, ix := range []proto.Interaction{ixPersona, ixDesktop, ixEnded, ixPrivate} {
		if !h.ledger.AcceptAnnouncement(ix) {
			t.Fatalf("expected accept for %s", ix.ID)
		}
	}
	h.ledger.ApplyEnded(ixEnded, t0.Add(time.Second))

	// First update reports desktop and persona sessions before ownership is verified -> nothing reannounced.
	channelpace.RecheckOwnershipSessions(context.Background(), h, "mac", []proto.Session{
		{SessionID: "s_persona", StartedByPersona: false},
		{SessionID: "s_desktop", StartedByPersona: false},
		{SessionID: "s_ended", StartedByPersona: true},
	})
	if len(h.reannounced) != 0 {
		t.Fatalf("unverified or ended interactions must not reannounce: %+v", h.reannounced)
	}

	// Delayed ownership update marks s_persona as StartedByPersona=true -> ix_p reannounced once; private and desktop stay excluded.
	channelpace.RecheckOwnershipSessions(context.Background(), h, "mac", []proto.Session{
		{SessionID: "s_persona", StartedByPersona: true},
		{SessionID: "s_desktop", StartedByPersona: false},
	})
	if len(h.reannounced) != 1 || h.reannounced[0].ID != "ix_p" {
		t.Fatalf("reannounced = %+v, want only ix_p", h.reannounced)
	}

	// Repeated ownership updates must never duplicate the card.
	channelpace.RecheckOwnershipSessions(context.Background(), h, "mac", []proto.Session{
		{SessionID: "s_persona", StartedByPersona: true},
		{SessionID: "s_desktop", StartedByPersona: false},
	})
	if len(h.reannounced) != 1 {
		t.Fatalf("repeated ownership update duplicated card: %+v", h.reannounced)
	}

	// Turning persona_cards off prevents reannouncement of newly announced interactions on delayed updates.
	h.personaCardsOn = false
	ixLater := proto.Interaction{ID: "ix_later", MachineID: "mac", SessionID: "s_later", Kind: proto.IxPermission, CreatedAt: t0.Add(2 * time.Second)}
	if !h.ledger.AcceptAnnouncement(ixLater) {
		t.Fatal("expected accept for ix_later")
	}
	channelpace.RecheckOwnershipSessions(context.Background(), h, "mac", []proto.Session{
		{SessionID: "s_later", StartedByPersona: true},
	})
	if len(h.reannounced) != 1 {
		t.Fatalf("reannounced while persona_cards disabled: %+v", h.reannounced)
	}
}
