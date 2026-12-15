package nodekit

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

// Tunables of the judgement.
const (
	// hookStopGrace: how long after a Stop the transcript may still be written by the turn that Stop ended (the closing
	// lines are flushed around the hook); only a write later than this is a new turn the hooks did not announce.
	hookStopGrace = 5 * time.Second
	// hookQuietWaiting: an open turn whose transcript has been quiet this long while Claude's title shows its waiting
	// mark (✳) and the host says it is not working was interrupted: Esc fires no Stop.
	hookQuietWaiting = 8 * time.Second
)

// HookObservation is the runtime evidence for one working-state judgment.
type HookObservation struct {
	Open, Stopped, Spinner, Waiting, HasFile, TurnOpen, TurnClosed bool
	PromptAt, StopAt, FileMod, Now                                 time.Time
}

// HookVerdict is what the hooks make of the session.
type HookVerdict int

const (
	HookSilent  HookVerdict = iota // the hooks have no say: the heuristics decide
	HookWorking                    // a turn is running
	HookResting                    // no turn is running: the host's word stands, nothing upgrades it to working
)

// JudgeHookTurn decides from the hooks' counters, with the transcript and title only to catch what the hooks cannot
// say:
//
//   - prompts > Stops: a turn is open, so working, unless it ended without a Stop. Esc (and a local command that took
//     a prompt hook but never reaches Stop) fires none, so an open turn ends when the transcript says so (an interrupt
//     line after the prompt), or when it is quiet and nothing shows work: no spinner in the title and the host not
//     working. A title with Claude's waiting mark is proof enough after a few seconds; without one, a tool call can be
//     silent for a while, so it takes longer.
//   - prompts == Stops and a Stop seen: no turn, however a stale spinner in the title reads. Except a turn the hooks
//     did not announce (a background task or a /loop waking Claude, a Stop hook that sent it on): the transcript has an
//     open turn written after the Stop, then the heuristics of claudeStatus apply to it.
//   - nothing counted yet: silent.
func JudgeHookTurn(s HookObservation, fresh time.Duration) HookVerdict {
	if !s.Open && !s.Stopped {
		return HookSilent
	}
	if s.Open {
		if s.HasFile && s.TurnClosed && !s.FileMod.Before(s.PromptAt) {
			return HookResting // the turn closed in the transcript after the prompt: finished or interrupted
		}
		if s.Spinner {
			return HookWorking
		}
		last := s.PromptAt
		if s.HasFile && s.FileMod.After(last) {
			last = s.FileMod
		}
		limit := 2 * fresh
		if s.Waiting {
			limit = hookQuietWaiting
		}
		if s.Now.Sub(last) >= limit {
			return HookResting
		}
		return HookWorking
	}
	if !s.Stopped {
		return HookSilent
	}
	if s.HasFile && s.TurnOpen && s.FileMod.After(s.StopAt.Add(hookStopGrace)) &&
		(s.Spinner || s.Now.Sub(s.FileMod) < fresh) {
		return HookWorking
	}
	return HookResting
}

// StopSignature identifies the reply a Stop ended the turn with ("" for none): the hub does not push the same
// completion twice (hub/machine.go, stopSig). Only a hash leaves the hook handler for it; the text itself goes
// as the snippet it always did.
func StopSignature(reply string) string {
	reply = strings.TrimSpace(reply)
	if reply == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(reply))
	return hex.EncodeToString(sum[:8])
}
