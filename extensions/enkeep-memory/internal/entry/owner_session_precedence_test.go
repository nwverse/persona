package entry

import "testing"

func TestEvidenceSessionClassPrecedence(t *testing.T) {
	ev := Evidence{Who: WhoSelf, Role: "user", SessionClass: SessionDirectHuman}
	hint := SessionQuoteHint{SessionClass: SessionCodingAgent}
	if p := ResolveEvidenceSessionProvenance(ev, hint); p.Class != SessionDirectHuman || p.Managed {
		t.Fatalf("own class = %+v, want direct_human", p)
	}
	ev.SessionClass = ""
	if p := ResolveEvidenceSessionProvenance(ev, hint); p.Class != "" || p.Managed {
		t.Fatalf("empty own class = %+v, want no hint promotion", p)
	}
	ev.SessionClass = SessionDispatchedTask
	if p := ResolveEvidenceSessionProvenance(ev, hint); p.Class != SessionDispatchedTask || !p.Managed {
		t.Fatalf("own dispatched class = %+v, want managed dispatched_task", p)
	}
	if p := ResolveEvidenceSessionProvenance(ev, SessionQuoteHint{ByPersona: true}); !p.Managed {
		t.Fatal("persona dispatch marker must survive class normalization")
	}
}

func TestVerifiedOwnerEvidenceOwnClassPrecedenceAndVetoes(t *testing.T) {
	base := Evidence{
		Source: SrcAgent, Ref: "agents/host-a/ses-owner", Day: "2026-12-03", N: 1,
		Who: WhoSelf, Role: "user", Authority: AuthDirectSelfCorrection,
		SessionClass: SessionDirectHuman, Quote: "Check the primary source instead of guessing.",
	}
	verified := func(ev Evidence, hint SessionQuoteHint) bool {
		return IsVerifiedOwnerEvidenceResolved(ev, hint, ev.Quote, true)
	}
	for _, class := range []SessionClass{SessionCodingAgent, SessionDispatchedTask, SessionMetaDev} {
		if !verified(base, SessionQuoteHint{SessionClass: class}) {
			t.Fatalf("own direct-human class must survive %s hint", class)
		}
	}
	for name, hint := range map[string]SessionQuoteHint{
		"persona dispatch": {SessionClass: SessionDispatchedTask, ByPersona: true},
		"notice":           {SessionClass: SessionDispatchedTask, FirstMsgOrigin: "notice"},
		"relay":            {SessionClass: SessionDispatchedTask, FirstMsgRelay: "persona_strong"},
		"scheduled hint":   {SessionClass: SessionScheduled},
		"revoked":          {SessionClass: SessionCodingAgent, StickyBy: ReasonRevokedUnverifiedLegacy},
	} {
		if verified(base, hint) {
			t.Fatalf("%s must remain a decisive veto", name)
		}
	}
	for name, mutate := range map[string]func(*Evidence){
		"automated authority": func(ev *Evidence) { ev.Authority = AuthAutomatedDispatch },
		"reported":            func(ev *Evidence) { ev.Reported = true },
		"AI inferred":         func(ev *Evidence) { ev.Authority = AuthAIInferred },
		"missing sender":      func(ev *Evidence) { ev.Who = "" },
		"scheduled row":       func(ev *Evidence) { ev.SessionClass = SessionScheduled },
		"dispatched row":      func(ev *Evidence) { ev.SessionClass = SessionDispatchedTask },
		"unresolved speaker":  func(ev *Evidence) { ev.Speaker = "来源待核" },
		"program speaker":     func(ev *Evidence) { ev.Speaker = "Persona" },
		"assistant speaker":   func(ev *Evidence) { ev.Speaker = "助手" },
	} {
		ev := base
		mutate(&ev)
		if verified(ev, SessionQuoteHint{SessionClass: SessionCodingAgent}) {
			t.Fatalf("%s must remain a decisive veto", name)
		}
	}
}

func TestScheduledAndProgramSpeakerShareEveryReadersVeto(t *testing.T) {
	ev := Evidence{
		Source: SrcAgent, Ref: "agents/host-a/ses-owner", Who: WhoSelf, Role: "user",
		Authority: AuthDirectSelfCorrection, SessionClass: SessionDirectHuman, Quote: "Verify the primary source.",
	}
	for name, tc := range map[string]struct {
		ev   Evidence
		hint SessionQuoteHint
	}{
		"scheduled": {ev: ev, hint: SessionQuoteHint{SessionClass: SessionScheduled}},
		"persona":   {ev: func() Evidence { e := ev; e.Speaker = "Persona"; return e }()},
		"relay":     {ev: func() Evidence { e := ev; e.Speaker = "转达待核"; return e }()},
	} {
		p := ResolveEvidenceSessionProvenance(tc.ev, tc.hint)
		if !p.Managed && !p.Unverified {
			t.Fatalf("%s did not veto: %+v", name, p)
		}
		if got := ClassifyOwnerQuote(tc.ev, tc.hint, ProfileStrict); got == OwnerQuoteDirect {
			t.Fatalf("%s owner class = direct", name)
		}
		if ch := ChannelOfWithHint(tc.ev, UnitMeta{}, tc.hint); ch != ChannelDerived {
			t.Fatalf("%s channel = %q, want derived", name, ch)
		}
		if scene := SceneTypeOfEvidenceWithHint(tc.ev, tc.hint); scene != "" {
			t.Fatalf("%s scene = %q, want empty", name, scene)
		}
		if !IsUntrustedAgentEvidenceWithHint(tc.ev, tc.hint) {
			t.Fatalf("%s must stay untrusted", name)
		}
	}
}
