package proto

import "testing"

func TestPersonaControlStatusClosedSets(t *testing.T) {
	for _, backend := range []PersonaDisplayBackend{
		"",
		PersonaDisplayBackendWaylandPortal,
		PersonaDisplayBackendX11,
		PersonaDisplayBackendWindowsUIA,
		PersonaDisplayBackendUnavailable,
	} {
		if !backend.Valid() {
			t.Errorf("PersonaDisplayBackend(%q).Valid() = false", backend)
		}
	}
	if PersonaDisplayBackend("unknown").Valid() {
		t.Error("unknown display backend reported valid")
	}
	for _, consent := range []PersonaConsentState{
		"",
		PersonaConsentRequired,
		PersonaConsentGranted,
		PersonaConsentDenied,
		PersonaConsentUnavailable,
		PersonaConsentNotRequired,
	} {
		if !consent.Valid() {
			t.Errorf("PersonaConsentState(%q).Valid() = false", consent)
		}
	}
	if PersonaConsentState("unknown").Valid() {
		t.Error("unknown consent state reported valid")
	}
	status := PersonaControlStatus{
		Available:      true,
		DisplayBackend: PersonaDisplayBackendWaylandPortal,
		Consent:        PersonaConsentRequired,
	}
	if !status.DisplayBackend.Valid() || !status.Consent.Valid() {
		t.Fatalf("status closed sets invalid: %+v", status)
	}
}
