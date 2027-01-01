package runtimeowner

import (
	"crypto/rand"
	"crypto/subtle"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
)

const InputPrefix = proto.CommandInputPrefix + "rt_"

// Only the peer selected for a node-directed start receives the random proof.
type InputBinding struct {
	runtime, proof string
	confirmed      bool
	seen           time.Time
	// Keep delivery decisions for as long as this binding can authorize the same wait.
	claims map[inputOccurrence]inputClaim
}

func (b *InputBinding) Proof() string {
	if b == nil {
		return ""
	}
	return b.proof
}

func (b *InputBinding) Runtime() string {
	if b == nil {
		return ""
	}
	return b.runtime
}

type inputOccurrence struct {
	task, wait string
}

type inputClaim struct {
	inFlight bool
	retryOn  int // ambiguous delivery: only a deliberate retry on the same connection
}

// InputWait represents a claimed waiting command prompt on a runtime connection.
type InputWait struct {
	source     *InputBinding
	occurrence inputOccurrence
	display    proto.CommandInput
	card       proto.Interaction
}

func (w *InputWait) Card() proto.Interaction { return w.card }
func (w *InputWait) Task() string            { return w.occurrence.task }
func (w *InputWait) Wait() string            { return w.occurrence.wait }

func (b *Directory) BeginInputStart(h *Conn, session string) *InputBinding {
	b.mu.Lock()
	defer b.mu.Unlock()
	if h == nil || !b.memberLocked(h) || b.owner[session] != nil || b.known[session].Runtime != "" || b.inputBindings[session] != nil {
		return nil
	}
	if b.inputBindings == nil {
		b.inputBindings = make(map[string]*InputBinding)
	}
	grant := &InputBinding{runtime: h.ID(), proof: rand.Text(), seen: b.Clock()}
	b.inputBindings[session] = grant
	return grant
}

func (b *Directory) FinishInputStart(session string, grant *InputBinding) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if grant != nil && !grant.confirmed && b.inputBindings[session] == grant {
		delete(b.inputBindings, session)
	}
}

func (h *Conn) ReportsInput() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Input && h.daemon == ""
}

func (w InputReport) Valid() bool {
	return ValidID(w.input.Task) && ValidID(w.waitID) &&
		strings.TrimSpace(w.input.Prompt) != "" && utf8.RuneCountInString(w.input.Prompt) <= proto.CommandInputMaxPrompt &&
		proto.CommandInputLineProblem(w.input.Prompt) == "" && (w.input.Command == "" || proto.CommandInputLineProblem(w.input.Command) == "") &&
		len(w.input.Output) <= proto.CommandInputMaxOutput && !strings.ContainsFunc(w.input.Output, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' })
}

// Keep the same card on repeated snapshots, including a prompt the owner has
// declined. Replacement, disappearance or reconnection invalidates old answers.
func (b *Directory) reconcileInputs(h *Conn, rows []proto.Session, reports map[runtimewire.InputKey]InputReport) map[runtimewire.InputKey]*InputWait {
	if len(reports) == 0 {
		return nil
	}
	live := make(map[string]*proto.Session, len(rows))
	for i := range rows {
		s := &rows[i]
		if !s.Archived && s.Status != proto.StatusOffline && s.Status != proto.StatusInterrupted {
			live[s.SessionID] = s
		}
	}
	next := make(map[runtimewire.InputKey]*InputWait, len(reports))
	now := b.Clock()
	for key, w := range reports {
		s, ok := live[key.Session]
		if !ok || w.waitID == "" {
			continue
		}
		source := b.inputBindings[key.Session]
		if source == nil || source.runtime != h.hello.Runtime || subtle.ConstantTimeCompare([]byte(source.proof), []byte(w.binding)) != 1 {
			continue
		}
		source.seen = now
		occurrence := inputOccurrence{task: key.Task, wait: w.waitID}
		if prev := h.inputWaits[key]; prev != nil && prev.source == source && prev.occurrence == occurrence && prev.display == w.input && prev.card.Cwd == s.Cwd {
			next[key] = prev
			continue
		}
		next[key] = &InputWait{source: source, occurrence: occurrence, display: w.input, card: newCommandInputCard(InputPrefix+rand.Text(), s.SessionID, s.Title, s.Cwd, s.Agent, s.AgentLabel, now, w.input)}
	}
	return next
}

func (b *Directory) InputCards() []proto.Interaction {
	return b.InputCardsAt(b.Clock())
}

func (b *Directory) InputCardsAt(now time.Time) []proto.Interaction {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for session, source := range b.inputBindings {
		if h := b.owner[session]; h != nil && !h.superseded && h.ID() == source.runtime {
			source.seen = now
		}
		if now.Sub(source.seen) > agyInputMaxAge {
			delete(b.inputBindings, session)
		}
	}
	var cards []proto.Interaction
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		for k, w := range h.inputWaits {
			if b.owner[k.Session] != h || !b.authorizesInput(k.Session, w) {
				continue
			}
			if claim, ok := w.source.claims[w.occurrence]; ok && !claim.inFlight && claim.retryOn != h.serial {
				continue
			}
			if !now.Before(w.card.ExpiresAt) {
				continue
			}
			cards = append(cards, w.card)
		}
	}
	return cards
}

func (b *Directory) authorizesInput(session string, w *InputWait) bool {
	source := w.source
	return source.confirmed && b.inputBindings[session] == source
}

// ClaimInput claims the exact wait under the registry lock.
func (b *Directory) ClaimInput(session, id string) (*Conn, *InputWait, error) {
	if b != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		if h := b.owner[session]; h != nil && !h.superseded {
			for _, w := range h.inputWaits {
				if w.card.SessionID != session || w.card.ID != id || !b.authorizesInput(session, w) || !b.Clock().Before(w.card.ExpiresAt) {
					continue
				}
				if claim, claimed := w.source.claims[w.occurrence]; claimed {
					if claim.inFlight {
						return nil, nil, sessionexec.Refusal(codeCommandInputRefused, i18n.T(i18n.Default, "command-input.refused_plain"), nil)
					}
					if claim.retryOn != h.serial {
						return nil, nil, termflow.ChangedInputPrompt()
					}
				}
				if w.source.claims == nil {
					w.source.claims = make(map[inputOccurrence]inputClaim)
				}
				w.source.claims[w.occurrence] = inputClaim{inFlight: true, retryOn: w.source.claims[w.occurrence].retryOn}
				return h, w, nil
			}
		}
	}
	return nil, nil, termflow.ChangedInputPrompt()
}
