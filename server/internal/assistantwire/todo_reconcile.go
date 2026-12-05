package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// ReconcileProposalID is the durable, evidence-derived proposal identifier accepted by the owner confirm/dismiss routes.
type ReconcileProposalID string

type ReconcileEvidenceGrade string

const (
	ReconcileEvidenceGradeA ReconcileEvidenceGrade = "A"
	ReconcileEvidenceGradeB ReconcileEvidenceGrade = "B"
	ReconcileEvidenceGradeC ReconcileEvidenceGrade = "C"
)

func (g ReconcileEvidenceGrade) Valid() bool {
	return g == ReconcileEvidenceGradeA || g == ReconcileEvidenceGradeB || g == ReconcileEvidenceGradeC
}

type ReconcileEvidenceKind string

const (
	ReconcileEvidencePRMerged         ReconcileEvidenceKind = "pr_merged"
	ReconcileEvidenceBlockerResolved  ReconcileEvidenceKind = "blocker_resolved"
	ReconcileEvidenceMachineOnline    ReconcileEvidenceKind = "machine_online"
	ReconcileEvidenceExternalComplete ReconcileEvidenceKind = "external_completed"
	ReconcileEvidenceRecipientInvalid ReconcileEvidenceKind = "recipient_invalid"
)

func (k ReconcileEvidenceKind) Valid() bool {
	switch k {
	case ReconcileEvidencePRMerged, ReconcileEvidenceBlockerResolved, ReconcileEvidenceMachineOnline,
		ReconcileEvidenceExternalComplete, ReconcileEvidenceRecipientInvalid:
		return true
	}
	return false
}

// ReconcileEvidence is the immutable external fact carried by a proposal. Observation time is not part of its identity.
type ReconcileEvidence struct {
	Grade       ReconcileEvidenceGrade `json:"grade"`
	Kind        ReconcileEvidenceKind  `json:"kind"`
	Source      string                 `json:"source"`
	ExternalRef string                 `json:"external_ref"`
	ProofURL    string                 `json:"proof_url,omitempty"`
	Summary     string                 `json:"summary"`
	ObservedAt  time.Time              `json:"observed_at"`
}

// ReconcileAttestation is the generic internal-server entry payload for an explicitly bound external completion.
type ReconcileAttestation struct {
	TodoID      wireids.TodoID         `json:"todo_id"`
	Source      string                 `json:"source"`
	ExternalRef string                 `json:"external_ref"`
	ProofURL    string                 `json:"proof_url"`
	Grade       ReconcileEvidenceGrade `json:"grade"`
	Kind        ReconcileEvidenceKind  `json:"kind"`
	Summary     string                 `json:"summary"`
	ObservedAt  time.Time              `json:"observed_at"`
}

// ReconcileProtection carries existing owner-risk hints into the close policy; either hard bit prevents auto-close.
type ReconcileProtection struct {
	Protected bool   `json:"protected"`
	WhyOwner  string `json:"why_owner,omitempty"`
}

type ReconcileProposalState string

const (
	ReconcileProposalProposed  ReconcileProposalState = "proposed"
	ReconcileProposalDismissed ReconcileProposalState = "dismissed"
	ReconcileProposalConfirmed ReconcileProposalState = "confirmed"
)

func (s ReconcileProposalState) Valid() bool {
	return s == ReconcileProposalProposed || s == ReconcileProposalDismissed || s == ReconcileProposalConfirmed
}

// ReconcileProposal is the read-only todo-detail projection. Dismissed and confirmed evidence is not projected as an
// open proposal. DeepLink opens the existing todo page where the full-credential owner confirms or dismisses it.
type ReconcileProposal struct {
	ID                  ReconcileProposalID    `json:"id"`
	TodoID              wireids.TodoID         `json:"todo_id"`
	EvidenceGrade       ReconcileEvidenceGrade `json:"evidence_grade"`
	EvidenceKind        ReconcileEvidenceKind  `json:"evidence_kind"`
	Source              string                 `json:"source,omitempty"`
	ExternalRef         string                 `json:"external_ref,omitempty"`
	Summary             string                 `json:"summary"`
	ProofRef            string                 `json:"proof_ref"`
	DeepLink            string                 `json:"deep_link"`
	ObservedAt          time.Time              `json:"observed_at"`
	CreatedAt           time.Time              `json:"created_at"`
	State               ReconcileProposalState `json:"state"`
	DecidedAt           time.Time              `json:"decided_at,omitzero"`
	EvidenceFingerprint string                 `json:"-"`
	Evidence            ReconcileEvidence      `json:"-"`
}

// TodoJourneyDetail adds owner-only reconciliation proposals to the existing generated conversation/result detail.
type TodoJourneyDetail struct {
	TodoItemDetail
	ReconcileProposals []ReconcileProposal `json:"reconcile_proposals,omitempty"`
}
