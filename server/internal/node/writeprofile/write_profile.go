// Package writeprofile carries the Node's current write-boundary authority and maps it onto the
// runtime RPC params a companion understands. It holds no policy state.
//
//persona:layer library
package writeprofile

// Profile is the verified write-boundary authority for one main Assistant conversation. Its
// fields stay private: the node shell constructs it and Apply is the only wire mapping.
type Profile struct {
	active     bool
	verified   bool
	generation int64
	sandbox    []string
}

// New builds a profile. verified=false (seed/unfetched/invalidated) drops the generation so the
// companion never treats a stale snapshot as fresh authority.
func New(active, verified bool, generation int64, sandbox []string) Profile {
	if !verified {
		generation = 0
	}
	return Profile{active: active, verified: verified, generation: generation, sandbox: sandbox}
}

// Apply merges the profile into one runtime RPC params map. A positive generation is sent only to
// runtimes advertising the write-profiles capability. The sandbox is sent whenever present (the
// active path proved the older boundary capability).
func Apply(params map[string]any, p Profile, profilesSupported bool) {
	params["assistant_write_boundary"] = p.active
	if len(p.sandbox) > 0 {
		params["assistant_sandbox"] = p.sandbox
	}
	if profilesSupported && p.generation > 0 {
		params["assistant_write_generation"] = p.generation
	}
}
