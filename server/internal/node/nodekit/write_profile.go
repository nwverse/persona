package nodekit

// WriteBoundaryProfile is the verified write-boundary authority a Node injects into a runtime
// RPC. Active=false with a positive Generation is a verified-off policy; a zero Generation
// means the policy is not yet verified (seed/unfetched) and must not be treated as authority.
type WriteBoundaryProfile struct {
	Active     bool
	Generation int64
	Sandbox    []string
}

// ApplyWriteBoundaryProfile merges the profile into one runtime RPC params map. The generation is
// only sent to runtimes that advertise the write-profiles capability.
func ApplyWriteBoundaryProfile(params map[string]any, p WriteBoundaryProfile, profilesSupported bool) {
	params["assistant_write_boundary"] = p.Active
	if len(p.Sandbox) > 0 {
		params["assistant_sandbox"] = p.Sandbox
	}
	if profilesSupported && p.Generation > 0 {
		params["assistant_write_generation"] = p.Generation
	}
}
