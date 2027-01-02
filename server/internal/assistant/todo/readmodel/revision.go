package readmodel

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/revision"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The pushed web read first asks for this cheap validator (#13804). It hashes the write revision, stable view classes
// and list settings and labels. Formatting every row, its brief, lineage and runs just to answer 304 was the costly
// part of #9590's full-list ETag. The old GET /todos response is unchanged.
//
// A full read emits a token for its projection inputs when its write revision and stable classes still agree.
// A concurrent change can cost a later full read. The per-process instance prevents a restarted manager from
// reusing a token. The state and its publication lock live in task/revision, which hands out value snapshots: every
// hash here is worked out with no lock held.

// Prefs are the effective settings that affect the list projection. They are comparable: two reads under equal Prefs
// are shaped alike. Their JSON is hashed into every revision, so its field names and order stay.
type Prefs = prefs

type prefs struct {
	V2                      bool // retained in the settings fingerprint
	FoldChildren            bool
	PendingReview           int
	CanWait                 int
	Timezone                string
	AutoSeen                string
	QuietHours              string
	DigestMinutes           int
	RestartResume           bool
	PrioritizeOwnerRequests bool
	RuleSuggestions         bool
	DirectionDecisionsWait  bool `json:",omitempty"`
}

// Apply gives f the settings its view is worked out with.
func (p prefs) Apply(f *projection.Facts) {
	f.ApplySLA(p.PrioritizeOwnerRequests, p.PendingReview, p.CanWait)
}

// Metadata is what a read tells its client of the settings and the contract it was made under.
func (p prefs) Metadata() assistantwire.TodoReadMetadata {
	raw, _ := json.Marshal(p)
	sum := sha256.Sum256(raw)
	return assistantwire.TodoReadMetadata{
		SettingsRevision: hex.EncodeToString(sum[:16]),
		TodoContract: &assistantwire.TodoReadCapabilities{
			Version: 1, CanonicalStates: true, ProjectGroups: true, PrimaryWait: true, PendingDecisions: true, WriteCounts: true,
		},
	}
}

// CountRevision names the board totals counts as read at writes under p.
func (r *Reader) CountRevision(writes uint64, p Prefs, counts assistantwire.TodoBoardCounts) string {
	return todolist.CountRevision(r.writes.Instance(), writes, p.Metadata().SettingsRevision, counts)
}

func (r *Reader) revisionOf(rev revision.Revision, views projection.RevisionViews, known bool, p Prefs, labels map[string]string) string {
	views.Sort()
	// JSON sorts map keys, so the fingerprint is stable across reads of the same direction labels.
	raw, _ := json.Marshal(struct {
		Instance   string                   `json:"instance"`
		Writes     uint64                   `json:"writes"`
		Categories uint64                   `json:"categories,omitempty"`
		Known      bool                     `json:"known"`
		Views      projection.RevisionViews `json:"views"`
		Prefs      Prefs                    `json:"prefs"`
		Labels     map[string]string        `json:"labels"`
	}{Instance: r.writes.Instance(), Writes: rev.Rows(), Categories: rev.Categories(), Known: known, Views: views, Prefs: p, Labels: labels})
	sum := sha256.Sum256(raw)
	return `W/"tr1-` + hex.EncodeToString(sum[:16]) + `"`
}

// CurrentRevision reads stable classes, and with them p and labels, the small set of settings and direction labels
// that can change a list independently of its rows. It never loads, formats or projects the to-do list.
func (r *Reader) CurrentRevision(p Prefs, labels map[string]string) string {
	views, known := r.views.Views()
	return r.revisionOf(r.writes.ListRevision(), views, known, p, labels)
}

// RevisionOf is the token of a full read begun at rev whose rows read projects. There is one only when the writes and
// stable view classes agree with the full answer; both hashes use the settings and labels that produced the answer.
func (r *Reader) RevisionOf(rev revision.Revision, read TodoProjection, p Prefs, labels map[string]string) (string, bool) {
	if rev != r.writes.ListRevision() {
		return "", false
	}
	tag := r.revisionOf(rev, taskview.SnapshotClasses(read.Facts, read.Views, read.Historical), true, p, labels)
	current, known := r.views.Views()
	return tag, tag == r.revisionOf(rev, current, known, p, labels) && rev == r.writes.ListRevision()
}

// RevisionMatches says whether one of the If-None-Match header's lines names tag.
func RevisionMatches(lines []string, tag string) bool {
	for _, line := range lines {
		for _, candidate := range strings.Split(line, ",") {
			candidate = strings.TrimSpace(candidate)
			if candidate == "*" || candidate == tag {
				return true
			}
		}
	}
	return false
}
