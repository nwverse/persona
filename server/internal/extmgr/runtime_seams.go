package extmgr

import "github.com/nwverse/persona/server/internal/extension/host"

// RuntimeSeams is the private local runtime a module's host package contributes
// (per-run sockets, credentials and revocation). The manager calls it at the
// same process timings for every extension id; the implementation decides
// whether it serves that id. The manager itself never names the module.
//
// Start returns the writer-lease admission gate for a migratable audio socket,
// when the module provides one.
type RuntimeSeams interface {
	Start() (audioAdmission func() (func(), bool))
	Close()
	BindRun(id string, spec *host.Spec)
	RevokeRun(id string)
	// RunCredential returns the live run credential for a process generation.
	RunCredential(id string, generation uint64) (runID, token string, ok bool)
	// RunBinding returns the installed storage key and the session generation.
	RunBinding(id string) (storageKey, generation string)
	// ChoiceChanged ends jobs whose transcription choice changed.
	ChoiceChanged()
}

// TranscriptionChoiceChanged is the external entry the assistant's
// exttranscribe capability calls; the module-owned runtime ends its jobs.
func (h *Manager) TranscriptionChoiceChanged() {
	if h != nil && h.opts.Runtime != nil {
		h.opts.Runtime.ChoiceChanged()
	}
}
