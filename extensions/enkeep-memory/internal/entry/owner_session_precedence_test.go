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
		speaker string
		hint    SessionQuoteHint
		managed bool
	}{
		"scheduled":          {hint: SessionQuoteHint{SessionClass: SessionScheduled}, managed: true},
		"dispatched program": {speaker: "Persona", hint: SessionQuoteHint{SessionClass: SessionDispatchedTask}, managed: true},
		"scheduled program":  {speaker: "助手", hint: SessionQuoteHint{SessionClass: SessionScheduled}, managed: true},
		"revoked dispatched": {speaker: "Persona", hint: SessionQuoteHint{SessionClass: SessionDispatchedTask, StickyBy: ReasonRevokedUnverifiedLegacy}, managed: true},
		"direct program":     {speaker: "Persona"},
		"revoked coding":     {hint: SessionQuoteHint{SessionClass: SessionCodingAgent, StickyBy: ReasonRevokedUnverifiedLegacy}},
	} {
		row := ev
		row.Speaker = tc.speaker
		p := ResolveEvidenceSessionProvenance(row, tc.hint)
		if p.Managed != tc.managed {
			t.Fatalf("%s provenance = %+v, want Managed=%v", name, p, tc.managed)
		}
		if got := IsAutomatedOwnerQuote(row, tc.hint, ProfileDefault); got != tc.managed {
			t.Fatalf("%s IsAutomatedOwnerQuote = %v, want %v", name, got, tc.managed)
		}
		if got := ClassifyOwnerQuote(row, tc.hint, ProfileStrict); got == OwnerQuoteDirect {
			t.Fatalf("%s owner class = direct", name)
		}
		if ch := ChannelOfWithHint(row, UnitMeta{}, tc.hint); ch != ChannelDerived {
			t.Fatalf("%s channel = %q, want derived", name, ch)
		}
		if scene := SceneTypeOfEvidenceWithHint(row, tc.hint); scene != "" {
			t.Fatalf("%s scene = %q, want empty", name, scene)
		}
		if !IsUntrustedAgentEvidenceWithHint(row, tc.hint) {
			t.Fatalf("%s must stay untrusted", name)
		}
	}
}

func TestDispatchedCodingAndInvalidOwnerRowsStayManaged(t *testing.T) {
	base := Evidence{
		Source: SrcAgent, Ref: "agents/host-a/ses-dev", Who: WhoSelf, Role: "user",
		Authority: AuthDirectSelfCorrection, SessionClass: SessionDirectHuman,
		Quote: "Run the requested repository task.",
	}
	for _, hintClass := range []SessionClass{SessionDispatchedTask, SessionMetaDev} {
		for name, mutate := range map[string]func(*Evidence){
			"coding row":        func(ev *Evidence) { ev.SessionClass = SessionCodingAgent },
			"assistant role":    func(ev *Evidence) { ev.Role = "assistant" },
			"reported by other": func(ev *Evidence) { ev.Authority = AuthReportedByOther },
			"invalid row class": func(ev *Evidence) { ev.SessionClass = SessionClass("unexpected-class") },
		} {
			ev := base
			mutate(&ev)
			hint := SessionQuoteHint{SessionClass: hintClass}
			p := ResolveEvidenceSessionProvenance(ev, hint)
			if !p.Managed || p.Class != hintClass {
				t.Fatalf("%s/%s provenance=%+v, want managed %s", hintClass, name, p, hintClass)
			}
			if !IsAutomatedOwnerQuote(ev, hint, ProfileDefault) {
				t.Fatalf("%s/%s must remain an automated owner-quote exclusion", hintClass, name)
			}
		}
	}
	unknown := base
	unknown.Authority = ""
	unknown.SessionClass = SessionClass("unexpected-class")
	for _, hint := range []SessionQuoteHint{{}, {SessionClass: SessionCodingAgent}} {
		p := ResolveEvidenceSessionProvenance(unknown, hint)
		if p.Class != "" || p.Managed {
			t.Fatalf("invalid class with hint=%+v provenance=%+v, want empty unmanaged class", hint, p)
		}
		if got := ClassifyOwnerQuote(unknown, hint, ProfileStrict); got == OwnerQuoteDirect {
			t.Fatalf("invalid class with hint=%+v classified as direct owner", hint)
		}
	}
}

func TestExplicitSessionOverrideBlocksDispatchOverride(t *testing.T) {
	ev := Evidence{
		Source: SrcAgent, Ref: "agents/host-a/ses-override", Who: WhoSelf, Role: "user",
		Authority: AuthDirectSelfCorrection, SessionClass: SessionDirectHuman,
		Quote: "A verified direct owner correction.",
	}
	for _, class := range []SessionClass{SessionDispatchedTask, SessionMetaDev} {
		for _, reason := range []string{"explicit_override", "explicit_override:manual"} {
			hint := SessionQuoteHint{SessionClass: class, StickyBy: reason}
			p := ResolveEvidenceSessionProvenance(ev, hint)
			if !p.Managed || p.Class != class {
				t.Fatalf("%s/%s provenance=%+v, want managed", class, reason, p)
			}
			if !IsAutomatedOwnerQuote(ev, hint, ProfileDefault) {
				t.Fatalf("%s/%s must remain automated after explicit override", class, reason)
			}
		}
	}
}
