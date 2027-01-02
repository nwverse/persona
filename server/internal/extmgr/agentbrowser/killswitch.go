package agentbrowser

// NewGlobalRevocation builds the leader-owned kill-switch revocation that claims every tracked
// agent task space across machines without requiring a session or machine scope.
func NewGlobalRevocation(reason string) (Revocation, error) {
	if reason == "" {
		reason = RevokeReasonKillSwitch
	}
	r := Revocation{reason: reason, global: true}
	if err := r.Validate(); err != nil {
		return Revocation{}, err
	}
	return r, nil
}
