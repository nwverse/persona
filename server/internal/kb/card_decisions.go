package kb

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

const KindCardAnswer = "card_answers"
const agentDecisionPrefix = "Agent or supervisor decision (no user authorization): "

// Keep the author in the material the writer extracts from. Verification
// records acceptance of an outcome, not who made the decision.
func decisionMaterialText(r ProjectMemoryRecord) string {
	if r.Origin == OriginHuman {
		return fmt.Sprintf("User decision at %s. Item: %s. Question: %s. User chose: %s. %s", r.RecordedAt, r.TodoID, r.Question, r.Decision, r.Reason)
	}
	return agentDecisionPrefix + strings.TrimSpace(r.Question+" "+r.Decision+" "+r.Reason)
}

// Pre-attribution receipts pinned the original body. A retry must preserve
// those bytes and the event ID. Supply the actor in the source context in
// that case, and only accept an exact digest match for the same record.
func legacyAgentMaterial(m kbwire.RetainMaterial) (kbwire.RetainMaterial, bool) {
	body, ok := strings.CutPrefix(m.Content, agentDecisionPrefix)
	if !ok {
		return m, false
	}
	m.Content, m.Context = body, agentDecisionPrefix+m.Context
	m.Ref.Digest = sourceDigest([]byte(body))
	return m, true
}

func (s *Store) decisionPublished(m kbwire.RetainMaterial) (bool, error) {
	known, err := s.hasSourceRef(m.Ref)
	if known || err != nil {
		return known, err
	}
	if old, ok := legacyAgentMaterial(m); ok {
		return s.hasSourceRef(old.Ref)
	}
	return false, nil
}

// PublishCardDecision resumes at the journal if the ledger append already
// committed. Retired records never pass visitDecisionsLocked again.
func (e *Engine) PublishCardDecision(slug string, r ProjectMemoryRecord) error {
	s := e.Store
	if !s.recordEvents() {
		return nil
	}
	ok, err := s.privateSummaryProjects([]string{slug})
	if err != nil || !ok {
		return err
	}
	if err := e.AppendProjectMemory(slug, r); err != nil {
		return err
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	return s.visitDecisionsLocked(slug, func(id string, m kbwire.RetainMaterial) error {
		if id != r.ID {
			return nil
		}
		return s.publishSummaryRef(m.Ref)
	})
}

// Private answers stay in the original answer store. Rebuild this read
// index from a complete snapshot after restart, before settling any pending
// private receipt. A missing snapshot is a retry, never a withdrawal.
func (s *Store) RefreshPrivateAnswers(rows []ProjectMemoryRecord) error {
	next := make(map[string]kbwire.RetainMaterial, len(rows))
	for _, r := range rows {
		stamp, err := time.Parse(time.RFC3339Nano, r.RecordedAt)
		if err != nil {
			return err
		}
		source := "answer:" + r.ID
		ref := kbwire.DurableSourceRef{Kind: kbwire.SourceSummary, SourceID: kbwire.SourceID(source), SourceEpoch: "summary", ChatID: kbwire.ArchiveChatID("kb-summary-" + sourceDigest([]byte(source))), ObservedAt: stamp.UTC()}
		next[r.ID] = summaryRevision(kbwire.RetainMaterial{ArchiveSource: kbwire.SourceSummary, Context: "Private user decision"}, ref, []byte(decisionMaterialText(r)))
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	if !s.recordEvents() {
		return nil
	}
	old := s.privateAnswers
	s.privateAnswers = next
	for _, r := range rows {
		m := next[r.ID]
		if prev, ok := old[r.ID]; ok && prev.Ref.Equal(m.Ref) {
			continue
		}
		if err := s.publishSummaryRef(m.Ref); err != nil {
			s.privateAnswers = nil
			return err
		}
	}
	return nil
}

func (s *Store) privateAnswerLocked(id string) (kbwire.RetainMaterial, error) {
	if s.privateAnswers == nil {
		return kbwire.RetainMaterial{}, errors.New("answer index not ready")
	}
	return s.privateAnswers[id], nil
}

func (s *Store) PrivateAnswerCurrent(id string) bool {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	m, ok := s.privateAnswers[id]
	if !ok {
		return false
	}
	known, err := s.hasSourceRef(m.Ref)
	return known && err == nil
}
