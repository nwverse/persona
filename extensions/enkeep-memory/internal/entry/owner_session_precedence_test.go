package entry

import "testing"

func TestOwnerSessionHintPrecedence(t *testing.T) {
	ev := Evidence{SessionClass: SessionDirectHuman}
	hint := SessionQuoteHint{SessionClass: SessionCodingAgent}
	if got := OwnerSessionHint(ev, hint).SessionClass; got != SessionDirectHuman {
		t.Fatalf("own class = %q, want direct_human", got)
	}
	ev.SessionClass = ""
	if got := OwnerSessionHint(ev, hint).SessionClass; got != SessionCodingAgent {
		t.Fatalf("empty own class = %q, want hint coding_agent", got)
	}
	ev.SessionClass = SessionDispatchedTask
	if got := OwnerSessionHint(ev, hint).SessionClass; got != SessionDispatchedTask {
		t.Fatalf("own dispatched class = %q, want dispatched_task", got)
	}
	if !hint.ByPersona && OwnerSessionHint(ev, SessionQuoteHint{ByPersona: true}).ByPersona != true {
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
	if !verified(base, SessionQuoteHint{SessionClass: SessionCodingAgent}) {
		t.Fatal("own direct-human class must survive a coding whole-session hint")
	}
	if !verified(base, SessionQuoteHint{SessionClass: SessionDispatchedTask}) {
		t.Fatal("own direct-human class must survive a plain dispatched class hint in read-side owner classification")
	}
	if verified(base, SessionQuoteHint{SessionClass: SessionDispatchedTask, ByPersona: true}) {
		t.Fatal("persona-dispatched prompt must remain excluded")
	}
	if verified(base, SessionQuoteHint{StickyBy: ReasonRevokedUnverifiedLegacy}) {
		t.Fatal("revoked-unverified session hint must remain decisive over the row class")
	}
	emptyOwn := base
	emptyOwn.SessionClass = ""
	if verified(emptyOwn, SessionQuoteHint{SessionClass: SessionCodingAgent}) {
		t.Fatal("empty own class must still fall back to the untrusted hint")
	}
	for name, mutate := range map[string]func(*Evidence){
		"automated authority": func(ev *Evidence) { ev.Authority = AuthAutomatedDispatch },
		"reported":            func(ev *Evidence) { ev.Reported = true },
		"unresolved speaker":  func(ev *Evidence) { ev.Speaker = "来源待核" },
		"non-owner speaker":   func(ev *Evidence) { ev.Speaker = "assistant" },
	} {
		ev := base
		mutate(&ev)
		if verified(ev, SessionQuoteHint{SessionClass: SessionCodingAgent}) {
			t.Fatalf("%s must remain a decisive veto", name)
		}
	}
}
