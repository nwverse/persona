package todohandoff

import (
	"errors"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/entityref"
	"github.com/nwverse/persona/server/internal/modapi"
)

// DelegationScope records the one reference the caller may delegate. The host
// supplies it after checking access, independently of the source snapshot.
// An empty revision selects the current version under the source lock.
type DelegationScope struct {
	kind        assistantwire.TaskLinkKind
	externalRef modapi.PersonalTodoID
	revision    string
}

// NewDelegationScope binds the caller's permission to a source, optionally at a selected revision.
func NewDelegationScope(kind assistantwire.TaskLinkKind, ref modapi.PersonalTodoID, revision string) DelegationScope {
	return DelegationScope{kind: kind, externalRef: ref, revision: revision}
}

var ErrDelegationDenied = errors.New("delegation not authorized for this source")

// PersonalTodoRef binds a snapshot to the permitted source and version.
// Legacy IDs are opaque and case-sensitive. Reject noncanonical input instead
// of trimming it into a different item's authority or link key.
func (scope DelegationScope) PersonalTodoRef(id modapi.PersonalTodoID, revision string) (string, error) {
	ref := string(id)
	if ref == "" || ref != strings.TrimSpace(ref) || strings.ContainsFunc(ref, unicode.IsControl) {
		return "", modapi.ErrPersonalTodoInvalid
	}
	if scope.kind != db.PersonalTodoLinkKind || scope.externalRef != id {
		return "", ErrDelegationDenied
	}
	if scope.revision != "" && scope.revision != revision {
		return "", modapi.ErrPersonalTodoConflict
	}
	return ref, nil
}

// BuildStageHandoffPayload constructs a validated two-layer handoff payload from a stage or
// continuation summary and its structured dual-channel entity refs. It strips nested prior
// to-do handoff wrappers, internal reasoning tags (<think>/<thinking>/<reasoning>/<analysis>),
// system reminders, and inline base64 payloads from summary before validating the resulting
// human_summary and refs.
func BuildStageHandoffPayload(summary string, refs []entityref.Ref) (entityref.HandoffPayload, error) {
	cleaned := cleanEvidence(stripPriorTodoHandoff(summary))
	return entityref.NewHandoff(cleaned, refs)
}

// FormatTwoLayerHandoff projects a two-layer handoff payload for its consumer class:
//   - forHuman == true: renders human_summary plus display-first links for briefings, reports,
//     and outbound messages while omitting raw unnamed internal keys when displayable refs exist.
//   - forHuman == false: renders human_summary plus structured JSON refs so downstream worker
//     continuations and verification agents retain exact machine IDs and provenance.
func FormatTwoLayerHandoff(payload entityref.HandoffPayload, forHuman bool) string {
	if forHuman {
		return payload.FormatForHumanAggregator()
	}
	return payload.FormatForMachineConsumer()
}
