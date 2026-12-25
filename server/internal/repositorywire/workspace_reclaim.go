package repositorywire

import (
	"strings"
	"time"
)

// WorkspaceMergeProof is one terminal observation from the repository that received
// the delivery. HeadOID is the source commit and ResultOID is the merge result.
type WorkspaceMergeProof struct {
	Repository Identity  `json:"repository"`
	PRURL      string    `json:"pr_url"`
	HeadOID    CommitOID `json:"head_oid"`
	ResultOID  CommitOID `json:"result_oid"`
	MergedAt   time.Time `json:"merged_at"`
}

type CommitOID string

func FullOID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	return strings.Trim(value, "0") != "" && strings.IndexFunc(value, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f')
	}) == -1
}

func (p WorkspaceMergeProof) Valid() bool {
	return p.Repository.Provider != "" && UnderRepository(p.Repository, p.PRURL) &&
		FullOID(string(p.HeadOID)) && FullOID(string(p.ResultOID)) && len(p.HeadOID) == len(p.ResultOID) && !p.MergedAt.IsZero()
}

// CanonicalDelivery restricts a terminal observation to an exact change link.
// Valid also accepts repository subpaths used by older reclaim records.
func (p WorkspaceMergeProof) CanonicalDelivery() bool {
	if !p.Valid() {
		return false
	}
	if IsCustomProvider(p.Repository.Provider) {
		return p.canonicalCustomDelivery()
	}
	link, err := NormalizeLink(p.Repository, LinkInput{URL: p.PRURL})
	return err == nil && link.Kind == "pull_request" && link.CanonicalURL == p.PRURL && LinkNumber(link.Number)
}

// canonicalCustomDelivery validates a node/extension provider link. Those
// providers own their URL layout, and providerLink only accepts a link the
// service resolved before the transaction. The merge observation carries no
// resolved object, so reconstruct it from the canonical change URL: its final
// plain segment is the provider's numeric change number. NormalizeLink still
// re-applies repository containment, number and identity checks.
func (p WorkspaceMergeProof) canonicalCustomDelivery() bool {
	number, ok := customProviderChangeNumber(p.Repository, p.PRURL)
	if !ok {
		return false
	}
	link, err := NormalizeLink(p.Repository, LinkInput{
		URL: p.PRURL,
		Resolved: &ResolvedLink{
			Source: SourceSnapshot{Identity: p.Repository},
			Link: TaskLink{
				Kind:         "pull_request",
				Number:       number,
				CanonicalURL: p.PRURL,
			},
		},
	})
	return err == nil && link.Kind == "pull_request" &&
		link.CanonicalURL == p.PRURL && LinkNumber(link.Number)
}

// customProviderChangeNumber extracts the numeric change id from a custom
// provider's canonical link: the last path segment must be a valid number and
// the URL must be strictly below the repository root (no trailing slash).
func customProviderChangeNumber(identity Identity, raw string) (string, bool) {
	if strings.HasSuffix(raw, "/") {
		return "", false
	}
	rest, ok := strings.CutPrefix(raw, identity.CanonicalURL+"/")
	if !ok {
		return "", false
	}
	segments := strings.Split(rest, "/")
	number := segments[len(segments)-1]
	if !LinkNumber(number) {
		return "", false
	}
	return number, true
}

// WorkspaceReclaimPriorState is the state a claimed workspace was in, and returns to when its Node does not finish
// the attempt: one of the states a reclaim may claim from.
type WorkspaceReclaimPriorState string

const (
	WorkspaceReclaimFromReady     WorkspaceReclaimPriorState = "ready"
	WorkspaceReclaimFromCancelled WorkspaceReclaimPriorState = "cancelled"
	WorkspaceReclaimFromFailed    WorkspaceReclaimPriorState = "failed"
	WorkspaceReclaimFromCleaning  WorkspaceReclaimPriorState = "cleaning"
	// WorkspaceReclaimFromRemoved is an explicit claim's only: one that names targets of a workspace already removed.
	WorkspaceReclaimFromRemoved WorkspaceReclaimPriorState = "removed"
)

// Valid reports whether s is a state a reclaim claims from.
func (s WorkspaceReclaimPriorState) Valid() bool {
	switch s {
	case WorkspaceReclaimFromReady, WorkspaceReclaimFromCancelled, WorkspaceReclaimFromFailed,
		WorkspaceReclaimFromCleaning, WorkspaceReclaimFromRemoved:
		return true
	}
	return false
}

// WorkspaceReclaimClaim fences a closed task until the Node acknowledges this attempt.
type WorkspaceReclaimClaim struct {
	Attempt    int64                      `json:"attempt"`
	PriorState WorkspaceReclaimPriorState `json:"prior_state"`
	// An explicit claim stores its attempt as a negative value. Older Nodes
	// reject it on the automatic method even if an old Manager discards Selected.
	Selected  []StorageTarget `json:"selected,omitempty"`
	StartedAt time.Time       `json:"started_at,omitzero"`
}

type WorkspaceReclaimRequest struct {
	// Only a closed task with no pending start may reconcile launch leases.
	ReconcileLaunches bool                  `json:"reconcile_launches,omitempty"`
	Attempt           int64                 `json:"attempt"`
	Abort             bool                  `json:"abort,omitempty"`
	Merges            []WorkspaceMergeProof `json:"delivery_merges,omitempty"`
	Targets           []StorageTarget       `json:"targets,omitempty"`
}
