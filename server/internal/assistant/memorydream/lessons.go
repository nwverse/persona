package memorydream

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	LessonTextMax  = 200
	lessonsPerTask = 3
)

type lessonAnswer struct {
	Kind      string                                `json:"kind"`
	Text      string                                `json:"text"`
	SameAs    string                                `json:"same_as"`
	Procedure *assistantwire.MemoryReflectProcedure `json:"procedure,omitempty"`
	Criterion string                                `json:"criterion,omitempty"`
	Evidence  string                                `json:"evidence,omitempty"`
}

// LessonReply receives the model's typed lesson response. Found validates the content and attaches a procedure
// only when its evidence matches a committed review supplied by the task owner.
type LessonReply struct{ lessons []lessonAnswer }

func (r *LessonReply) UnmarshalJSON(data []byte) error {
	var reply struct {
		Lessons []lessonAnswer `json:"lessons"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return err
	}
	r.lessons = reply.Lessons
	return nil
}

// Found keeps at most three distinct, known lessons and rejects credentials. A procedure must provide exact
// evidence from a positively checked acceptance.
func (r LessonReply) Found(todoID string, reviewedAt time.Time, checks []assistantwire.ReviewCheck) []kb.FoundLesson {
	var out []kb.FoundLesson
	seen := map[string]bool{}
	for _, l := range r.lessons {
		kind, text := strings.TrimSpace(l.Kind), textfmt.Clip(textfmt.OneLine(l.Text), LessonTextMax)
		key := kb.LessonKey(text)
		if !kb.ValidLessonKind(kind) || key == "" || seen[key] || lessonHasSecret(text) {
			continue
		}
		seen[key] = true
		found := kb.NewFoundLesson(kind, text, strings.TrimSpace(l.SameAs))
		if kind == kb.LessonImprovement && !reviewedAt.IsZero() && todoID != "" && l.Procedure != nil && ValidProcedure(*l.Procedure) {
			for _, check := range checks {
				if ReviewEvidenceSafe(check) && check.Criterion == l.Criterion && check.Evidence == l.Evidence {
					found = found.WithSOP(assistantwire.MemoryReflectSOP{Procedure: *l.Procedure, Cases: []assistantwire.MemoryReflectCase{{
						TodoID: wireids.TodoID(todoID), ReviewedAt: reviewedAt.UTC().Format(time.RFC3339Nano), Criterion: l.Criterion, Evidence: l.Evidence,
					}}})
					break
				}
			}
		}
		out = append(out, found)
		if len(out) == lessonsPerTask {
			break
		}
	}
	return out
}

// ReviewEvidenceSafe selects bounded, positive, nonsecret evidence that may enter the model input and a case.
func ReviewEvidenceSafe(check assistantwire.ReviewCheck) bool {
	return check.Met && strings.TrimSpace(check.Criterion) != "" && strings.TrimSpace(check.Evidence) != "" &&
		len(check.Evidence) <= 2000 && len(check.Criterion) <= 500 && !lessonHasSecret(check.Evidence) && !lessonHasSecret(check.Criterion)
}

func lessonHasSecret(text string) bool {
	clean, err := transcript.SanitizeShareText(text)
	return err != nil || strings.Contains(clean, "[REDACTED")
}
