package book

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/identity"
)

// KnownRow reports whether id exists.
func KnownRow(rows map[string]*Todo, id string) bool {
	return rows[id] != nil
}

// ActiveSessionID returns the active todo binding for a session.
func ActiveSessionID(active map[[2]string]string, machine, session string) string {
	return active[[2]string{machine, session}]
}

// SpaceHolder returns the todo holding a space key.
func SpaceHolder(spaces map[string]string, key string) string {
	return spaces[key]
}

// SpaceLinkSessions returns agent session ids linked through a space key.
func SpaceLinkSessions(rows map[string]*Todo, id, machine, key string) []string {
	row := rows[id]
	if row == nil {
		return nil
	}
	out := make([]string, 0)
	for _, agent := range row.Agents {
		if agent.Source == "space" && agent.Via == key && agent.MachineID == machine && identity.InSpace(agent.Cwd) {
			out = append(out, agent.SessionID)
		}
	}
	return out
}

// BlockerPRFact is the local PR observation used by blocker reconciliation.
type BlockerPRFact struct {
	URL       string    `json:"url"`
	State     string    `json:"state"`
	Merged    bool      `json:"merged,omitempty"`
	CheckedAt time.Time `json:"checked_at,omitzero"`
}

// BlockerKey normalizes a PR reference for fact de-duplication.
func BlockerKey(ref string) string {
	return strings.ToLower(gates.NormalizePRRef(ref))
}

func blockerPRFact(status stages.TodoPRStatus) BlockerPRFact {
	return BlockerPRFact{
		URL: status.URL, State: status.State,
		Merged: strings.EqualFold(status.State, "merged"), CheckedAt: status.CheckedAt,
	}
}

func PreferBlockerPRFact(fact, previous BlockerPRFact) bool {
	if fact.IsMerged() != previous.IsMerged() {
		return fact.IsMerged()
	}
	if previous.URL == "" || fact.CheckedAt.After(previous.CheckedAt) {
		return true
	}
	return fact.CheckedAt.Equal(previous.CheckedAt) &&
		strings.EqualFold(previous.State, "closed") && !strings.EqualFold(fact.State, "closed")
}

func (f BlockerPRFact) IsMerged() bool {
	return f.Merged || strings.EqualFold(strings.TrimSpace(f.State), "merged")
}

// LocalBlockerFacts returns the preferred local PR observation per normalized key.
func LocalBlockerFacts(rows map[string]*Todo) map[string]BlockerPRFact {
	out := map[string]BlockerPRFact{}
	for _, row := range rows {
		if row == nil {
			continue
		}
		keep := func(status stages.TodoPRStatus) {
			key := BlockerKey(status.URL)
			if key == "" {
				return
			}
			fact := blockerPRFact(status)
			if PreferBlockerPRFact(fact, out[key]) {
				out[key] = fact
			}
		}
		if row.PRStatus != nil {
			keep(*row.PRStatus)
		}
		for _, status := range row.OtherPRs {
			keep(status)
		}
	}
	return out
}

// PieceRefs collects current/request/child/after references for an edit.
func PieceRefs(rows map[string]*Todo, id string, partOf *string, after *[]string) []string {
	refs := make([]string, 0)
	add := func(ref string) {
		if ref != "" && ref != id && !containsString(refs, ref) {
			refs = append(refs, ref)
		}
	}
	currentPart := ""
	if row := rows[id]; row != nil {
		currentPart = row.PartOf
	}
	resolvedPart := currentPart
	if partOf != nil {
		resolvedPart = strings.TrimSpace(*partOf)
	}
	if partOf != nil && resolvedPart != "" {
		add(resolvedPart)
		if root := rows[resolvedPart]; root != nil && root.PartOf != "" {
			add(root.PartOf)
		}
		if id != "" {
			for _, row := range rows {
				if row != nil && row.PartOf == id {
					add(row.ID)
				}
			}
		}
	}
	if after != nil {
		for _, ref := range cleanIDs(*after) {
			add(ref)
		}
	}
	return refs
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// EvidenceSteps returns part-of steps for evidence traversal.
func EvidenceSteps(rows map[string]*Todo, gone map[string]Todo) map[string][]string {
	return fleetinventory.Steps(rows, gone, func(row *Todo) string { return row.PartOf },
		func(row Todo) string { return row.PartOf })
}

// Evidence runs the shared evidence graph while the caller holds the book lock.
func Evidence[T, L any](ids []string, rows map[string]*Todo, extra, copied map[string]Todo,
	steps map[string][]string, of map[string]string, on map[string]map[string]L, refs map[string][]string,
	evidence func(*Todo) *T, merge func(*T, *Todo), include func(*T, []string)) (map[string]*T, func(string, func(string))) {
	return records.Evidence(ids, rows, extra, copied, steps, of, on, refs, evidence, merge, include)
}

// MembershipIndex is a todo id membership index.
type MembershipIndex map[string]map[string]struct{}

// SupersededRelatedGroups returns each failed-start candidate followed by its related rows.
func SupersededRelatedGroups(rows map[string]*Todo, byWork, closedBy map[string]map[string]struct{}, candidates []Todo) [][]Todo {
	out := make([][]Todo, 0)
	for _, candidate := range candidates {
		if candidate.StartError == "" || candidate.Cancelled() {
			continue
		}
		group := []Todo{CopyTodo(&candidate)}
		added := map[string]bool{candidate.ID: true}
		visit := func(row *Todo) {
			if row != nil {
				group = append(group, CopyTodo(row))
			}
		}
		live := rows[candidate.ID]
		if live != nil {
			keysOf := func(row *Todo) []string {
				return projection.WorkIdentityKeys(projection.Facts{Title: row.Title, PRURL: row.PRURL})
			}
			records.Related(rows, byWork, candidate.ID, &candidate, keysOf, added, visit)
			if candidate.DoneAt != nil {
				relatedKeys := func(row *Todo) []string {
					return projection.RelatedKeys(projection.Facts{Title: row.Title, PlanID: row.PlanID, PRURL: row.PRURL})
				}
				records.Related(rows, closedBy, candidate.ID, &candidate, relatedKeys, added, visit)
			}
		}
		out = append(out, group)
	}
	return out
}
