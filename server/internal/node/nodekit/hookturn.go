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
	open, stopped, spinner, waiting, hasFile, turnOpen, turnClosed bool
	promptAt, stopAt, fileMod, now                                 time.Time
}

// ObserveHookTurn gathers the hook, terminal and transcript observations of a turn.
func ObserveHookTurn(open, stopped bool, promptAt, stopAt time.Time, spinner, waiting, hasFile bool,
	fileMod time.Time, turnOpen, turnClosed bool, now time.Time) HookObservation {
	return HookObservation{open: open, stopped: stopped, promptAt: promptAt, stopAt: stopAt, spinner: spinner,
		waiting: waiting, hasFile: hasFile, fileMod: fileMod, turnOpen: turnOpen, turnClosed: turnClosed, now: now}
}

// HookVerdict can confirm that the turn is working or require the host's resting status.
// Its zero value leaves the status to the normal heuristics.
type HookVerdict struct{ working, resting bool }

func (v HookVerdict) Working() bool { return v.working }
func (v HookVerdict) Resting() bool { return v.resting }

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
	if !s.open && !s.stopped {
		return HookVerdict{}
	}
	if s.open {
		if s.hasFile && s.turnClosed && !s.fileMod.Before(s.promptAt) {
			return HookVerdict{resting: true} // the turn closed in the transcript after the prompt: finished or interrupted
		}
		if s.spinner {
			return HookVerdict{working: true}
		}
		last := s.promptAt
		if s.hasFile && s.fileMod.After(last) {
			last = s.fileMod
		}
		limit := 2 * fresh
		if s.waiting {
			limit = hookQuietWaiting
		}
		if s.now.Sub(last) >= limit {
			return HookVerdict{resting: true}
		}
		return HookVerdict{working: true}
	}
	if !s.stopped {
		return HookVerdict{}
	}
	if s.hasFile && s.turnOpen && s.fileMod.After(s.stopAt.Add(hookStopGrace)) &&
		(s.spinner || s.now.Sub(s.fileMod) < fresh) {
		return HookVerdict{working: true}
	}
	return HookVerdict{resting: true}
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
