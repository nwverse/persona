package permissionmodel

// validContentProvenance reports whether p is a closed content provenance value or the unspecified zero.
func validContentProvenance(p ContentProvenance) bool {
	switch p {
	case ProvenanceUnspecified, ProvenanceOwner, ProvenanceTrusted, ProvenanceUntrustedExternal:
		return true
	}
	return false
}

// ContentProvenanceFromSource maps a trigger source to the provenance it implies when a caller does not declare
// content provenance explicitly: direct owner requests carry owner content, automation rules carry trusted internal
// content, and external triggers carry untrusted external content.
func ContentProvenanceFromSource(source TriggerSource) ContentProvenance {
	switch source {
	case TriggerOwnerDirect:
		return ProvenanceOwner
	case TriggerAutomationRule:
		return ProvenanceTrusted
	case TriggerExternalUntrusted:
		return ProvenanceUntrustedExternal
	default:
		return ProvenanceUnspecified
	}
}

// EffectiveTriggerSource intersects the declared trigger source with content provenance. Untrusted external
// content always routes through the external trigger ceiling, and an external source is never loosened by owner or
// trusted provenance.
func EffectiveTriggerSource(trigger TriggerContext) TriggerSource {
	if trigger.Source == TriggerExternalUntrusted || trigger.Provenance == ProvenanceUntrustedExternal {
		return TriggerExternalUntrusted
	}
	if !validContentProvenance(trigger.Provenance) {
		return TriggerExternalUntrusted
	}
	return trigger.Source
}

// EffectiveContentProvenance resolves the provenance the trigger ceiling evaluates: explicit provenance wins, except
// that an external trigger source is always untrusted external; unspecified provenance derives from the source.
func EffectiveContentProvenance(trigger TriggerContext) ContentProvenance {
	if !validContentProvenance(trigger.Provenance) {
		return ProvenanceUntrustedExternal
	}
	if trigger.Source == TriggerExternalUntrusted {
		return ProvenanceUntrustedExternal
	}
	if trigger.Provenance == ProvenanceUnspecified {
		return ContentProvenanceFromSource(trigger.Source)
	}
	return trigger.Provenance
}
