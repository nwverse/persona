package projection

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Class is what a client files a to-do's row under: its phase, section and reason, its asks by id and the card
// each is answered by (interaction: a card that lands after the run came to ask changes how its row answers it), its
// marks (Inactive, Can wait, seen) and its steps' count. Comparable: two rows filed alike are ==.
type Class struct {
	view       revisionView
	laterUntil int64
	pipeline   assistantwire.RolePipelineEffectiveState
}

// ClassOf is the classification of view v.
func ClassOf(v assistantwire.TodoSummary) Class {
	c := revisionView{Phase: v.Phase, Section: v.Section, Reason: v.Reason, CanWait: v.CanWait, Seen: v.Seen}
	if !v.Inactive.IsZero() {
		c.Inactive = v.Inactive.UnixNano()
	}
	if v.Steps != nil {
		c.Steps = *v.Steps
	}
	if len(v.Asks) > 0 {
		ids := make([]string, len(v.Asks))
		for i, a := range v.Asks {
			ids[i] = a.ID + " " + string(a.Interaction)
		}
		c.Asks = strings.Join(ids, "\n")
	}
	return Class{view: c}
}

// ForPush includes changes that prompt a refresh without changing the list validator.
func (c Class) ForPush(later time.Time, pipeline *assistantwire.RolePipelineSummary) Class {
	if !later.IsZero() {
		c.laterUntil = later.UnixNano()
	}
	if pipeline != nil {
		c.pipeline = pipeline.EffectiveState
	}
	return c
}

// revisionView is the comparable part of a row's view, with its id, in a JSON-encodable form.
type revisionView struct {
	History  string                        `json:"history,omitempty"`
	ID       string                        `json:"id"`
	Phase    assistantwire.TodoPhase       `json:"phase"`
	Section  assistantwire.TodoListSection `json:"section"`
	Reason   assistantwire.TodoReason      `json:"reason"`
	Asks     string                        `json:"asks,omitempty"`
	Inactive int64                         `json:"inactive,omitempty"`
	CanWait  bool                          `json:"can_wait,omitempty"`
	Seen     bool                          `json:"seen,omitempty"`
	Steps    assistantwire.TodoStepCount   `json:"steps"`
}

// RevisionViews holds the stable row fields used to compute list validators.
type RevisionViews []revisionView

func (views *RevisionViews) Add(id string, c Class) {
	c.view.ID = id
	*views = append(*views, c.view)
}

func (views RevisionViews) Sort() {
	slices.SortFunc(views, func(a, b revisionView) int { return strings.Compare(a.ID, b.ID) })
}

// HistoryClass represents a set of immutable closed rows with one digest.
// The empty key is reserved for this internal validator, never a task ID.
func (views RevisionViews) HistoryClass() Class {
	views.Sort()
	raw, _ := json.Marshal(views)
	digest := sha256.Sum256(raw)
	return Class{view: revisionView{History: hex.EncodeToString(digest[:])}}
}

// SnapshotClasses uses the same history boundary as the push tracker.
func SnapshotClasses(facts []Facts, views []assistantwire.TodoSummary, historical func(int) bool) RevisionViews {
	var active, cold RevisionViews
	for i, f := range facts {
		if historical(i) {
			cold.Add(f.ID, ClassOf(views[i]))
		} else {
			active.Add(f.ID, ClassOf(views[i]))
		}
	}
	if len(cold) > 0 {
		active.Add("", cold.HistoryClass())
	}
	return active
}
