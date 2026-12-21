package assistantwire

import "time"

// PurgeID identifies one owner-authorized deletion, including every retry.
type PurgeID string

// PolicyEpoch is the revision of the manager's memory-use policy.
type PolicyEpoch uint64

type PurgePhase string

const (
	PurgeAccepted      PurgePhase = "accepted"
	PurgeFenced        PurgePhase = "fenced"
	PurgeLocalDone     PurgePhase = "local_done"
	PurgeEnginePending PurgePhase = "engine_pending"
	PurgeComplete      PurgePhase = "complete"
	PurgeFailed        PurgePhase = "failed"
)

// PurgeTarget identifies the storage installation and dataset, independently
// of the current extension name, enable switch or process generation.
type PurgeTarget struct {
	Installation string `json:"installation_id"`
	Dataset      string `json:"dataset_id"`
}

// PurgeSelector describes the connector's archive ownership. Aliases come
// from the manager's registry, never from the public deletion request.
type PurgeSelector struct {
	Source         string         `json:"source"`
	ArchiveSources []string       `json:"archive_sources,omitempty"`
	IncludeInbox   bool           `json:"include_inbox,omitempty"`
	Artifact       *PurgeArtifact `json:"artifact,omitempty"`
}

// PurgeArtifact locates an owner-forgotten memory file. Its scope includes
// the original target's CWD hash, preventing deletion of another space.
type PurgeArtifact struct {
	ID      ProvenanceArtifactID `json:"id"`
	Machine string               `json:"machine_id"`
	Scope   string               `json:"scope"`
	Name    string               `json:"name"`
}

// PurgeTombstone is retained after completion. It contains identifiers and a
// revision, with no source content, model input, or provider error text.
type PurgeTombstone struct {
	ID       PurgeID       `json:"purge_id"`
	Selector PurgeSelector `json:"selector"`
	Epoch    PolicyEpoch   `json:"policy_epoch"`
}

// PurgeReceipt is the result of an installation's idempotent cleanup.
// Verified is set by the coordinator only after independent readback.
type PurgeReceipt struct {
	Target      PurgeTarget `json:"target"`
	ID          PurgeID     `json:"purge_id"`
	Epoch       PolicyEpoch `json:"policy_epoch"`
	Matched     int         `json:"matched"`
	Removed     int         `json:"removed"`
	Recomputed  int         `json:"recomputed"`
	Pending     int         `json:"pending"`
	Operation   string      `json:"operation_ref,omitempty"`
	Verified    bool        `json:"verified"`
	Checkpoint  PolicyEpoch `json:"checkpoint,omitempty"`
	CompletedAt time.Time   `json:"completed_at,omitempty"`
}

// PurgeReadback is a fresh inspection of the affected dataset after cleanup.
type PurgeReadback struct {
	Target     PurgeTarget `json:"target"`
	ID         PurgeID     `json:"purge_id"`
	Epoch      PolicyEpoch `json:"policy_epoch"`
	Checkpoint PolicyEpoch `json:"checkpoint"`
	Remaining  int         `json:"remaining"`
}

// PurgeIntent tracks the local and per-installation deletion obligations.
type PurgeIntent struct {
	Tombstone    PurgeTombstone `json:"tombstone"`
	Phase        PurgePhase     `json:"phase"`
	ArchiveDone  bool           `json:"archive_done"`
	ArtifactDone bool           `json:"artifact_done,omitempty"`
	InboxDone    bool           `json:"inbox_done"`
	Archive      KBForgotten    `json:"archive_counts"`
	Inbox        int            `json:"inbox_count"`
	Receipts     []PurgeReceipt `json:"receipts"`
}

// PurgeLedger resides in the manager database. Installations are retained
// even if their contribution is disabled or their package is uninstalled.
type PurgeLedger struct {
	Epoch         PolicyEpoch             `json:"policy_epoch"`
	Installations []PurgeTarget           `json:"installations"`
	Intents       map[PurgeID]PurgeIntent `json:"intents"`
}
