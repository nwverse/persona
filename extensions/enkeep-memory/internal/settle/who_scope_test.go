package settle

import (
	"reflect"
	"testing"
)

func whoTestReading() ClaimsReading {
	return ClaimsReading{Groups: []ClaimGroupReading{
		{App: Applicability{Actor: ActorApplicability{Value: TriUnstated}}},
		{App: Applicability{Actor: ActorApplicability{Value: TriUnstated}}},
	}}
}

func supervisorActorCorrection(id string, typ ApplicabilityCorrectionType, role ActorRole, revokes string) ClaimsCorrection {
	return ClaimsCorrection{Reading: true, Supervisor: true, Event: ApplicabilityCorrection{
		ID: id, Type: typ, Dimension: CorrectionDimensionActor, Actor: role, Revokes: revokes,
	}}
}

func TestSupervisorWhoAfterGroupFoldOnlyNarrows(t *testing.T) {
	corrs := []ClaimsCorrection{
		supervisorActorCorrection("sup-w", ApplicabilityNotHere, ActorWorker, ""),
		supervisorActorCorrection("sup-b", ApplicabilityNotHere, ActorBackground, ""),
	}
	w := WireApplicability{}
	foldWho(&w, whoTestReading(), corrs)
	if w.Who.Mode != WireModeLimited || !reflect.DeepEqual(w.Who.Executors, []string{"leader", "main"}) {
		t.Fatalf("who=%+v no_send=%v", w.Who, w.NoSend)
	}
	for _, role := range []string{"main", "leader"} {
		if !whoContainsString(w.Who.Executors, role) {
			t.Fatalf("%s should be allowed", role)
		}
	}
	for _, role := range []string{"worker", "background", ""} {
		if whoContainsString(w.Who.Executors, role) {
			t.Fatalf("%s should not be allowed", role)
		}
	}

	unrelated := WireApplicability{}
	foldWho(&unrelated, whoTestReading(), nil)
	if unrelated.Who.Mode != WireModeUnstated || len(unrelated.Who.Executors) != 0 {
		t.Fatalf("unrelated who changed: %+v", unrelated.Who)
	}
}

func TestSupervisorWhoPreservesUserProtectionAndRevokes(t *testing.T) {
	corrs := []ClaimsCorrection{
		supervisorActorCorrection("sup-w", ApplicabilityNotHere, ActorWorker, ""),
		supervisorActorCorrection("sup-b", ApplicabilityNotHere, ActorBackground, ""),
		{Reading: false, Event: ApplicabilityCorrection{ID: "user-main", Type: ApplicabilityNotHere, Dimension: CorrectionDimensionActor, Actor: ActorMain}},
	}
	w := WireApplicability{}
	foldWho(&w, whoTestReading(), corrs)
	if w.NoSend || !reflect.DeepEqual(w.Who.Executors, []string{"leader"}) {
		t.Fatalf("user exclusion was widened: no_send=%v who=%+v", w.NoSend, w.Who)
	}
	if blocked, reason := ReadingHasUserPartialExclusion(whoTestReading(), corrs, "2026-12-29"); !blocked || reason != UserPartialExclusionWho {
		t.Fatalf("whole-entry user protection blocked=%v reason=%q", blocked, reason)
	}

	revoked := []ClaimsCorrection{
		supervisorActorCorrection("sup-w", ApplicabilityNotHere, ActorWorker, ""),
		supervisorActorCorrection("sup-b", ApplicabilityNotHere, ActorBackground, ""),
		supervisorActorCorrection("rev-w", ApplicabilityRevoke, "", "sup-w"),
		supervisorActorCorrection("rev-b", ApplicabilityRevoke, "", "sup-b"),
	}
	restored := WireApplicability{}
	foldWho(&restored, whoTestReading(), revoked)
	if restored.Who.Mode != WireModeUnstated || restored.NoSend {
		t.Fatalf("revoke did not restore base who: %+v no_send=%v", restored.Who, restored.NoSend)
	}
}

func whoContainsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
