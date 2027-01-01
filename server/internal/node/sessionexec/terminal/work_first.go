package terminal

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// FirstReport is optional evidence supplied by the driver of a work pane.
type FirstReport interface {
	Ineligible(context.Context, string) bool
	Rejected(string) bool
	Refused(after bool) string
	Reported(host.Agent) bool
	PrepareRetry(context.Context, string, string) string
}

type WorkFirst struct {
	input      Input
	driver     FirstReport
	announce   Announcer
	firstWait  *sync.WaitGroup
	parent     context.Context
	wait, poll time.Duration
}

func NewWorkFirst(input Input, driver FirstReport, announce Announcer, firstWait *sync.WaitGroup, parent context.Context, wait, poll time.Duration) WorkFirst {
	return WorkFirst{input, driver, announce, firstWait, parent, wait, poll}
}

const (
	workFirstUnseen = iota // provably idle at the deadline
	workFirstTaken
	workFirstUnsure
	workFirstGone
	workFirstIneligible
)

// workAgentFirst types the first message into the new agent of kind in pane and, in the background, checks that the
// agent takes it (confirmWorkFirst). The start answers as before; messages sent to the session meanwhile wait for the
// check (the typing lock, workAgentCalls), so one typed again cannot meet them. An error: the host refused the message.
func (n WorkFirst) Send(ctx context.Context, pane, id, kind, prompt string) error {
	unlock := n.input.directory.Writes().Take(id)
	// A slow eligibility check can finish between the readiness poll and this write.
	if n.driver != nil && n.driver.Ineligible(ctx, pane) {
		// The tab is already registered. Keep that session as the retry target.
		n.input.lost.Set(id, n.driver.Refused(false), time.Now())
		unlock()
		n.announce.NotifySessions()
		return nil
	}
	since := time.Now()
	if err := n.input.pane.HostPrompt(ctx, pane, prompt); err != nil {
		unlock()
		return err
	}
	parent := n.parent
	if parent == nil {
		parent = context.Background()
	}
	n.firstWait.Add(1)
	go func() {
		defer n.firstWait.Done()
		defer unlock()
		bctx, cancel := context.WithTimeout(parent, FirstPromptTries*(n.wait+15*time.Second))
		defer cancel()
		if why := n.Confirm(bctx, pane, kind, prompt); why != "" {
			log.Printf("start %s: %s", id, why)
			n.input.lost.Set(id, why, since)
			n.announce.NotifySessions()
		}
	}()
	return nil
}

// confirmWorkFirst waits for the agent in pane to take the first message, typing it again while it is provably gone:
// the agent stayed idle and the screen shows nothing of it. It returns "" once the agent took it or left the pane,
// else why it did not go in, for the user.
func (n WorkFirst) Confirm(ctx context.Context, pane, kind, prompt string) string {
	for try := 1; ; try++ {
		switch n.workFirstSeen(ctx, pane, kind) {
		case workFirstTaken:
			if try > 1 {
				log.Printf("start in pane %s: %s took its first message on try %d", pane, kind, try)
			}
			return ""
		case workFirstGone:
			log.Printf("start in pane %s: %s left the pane before taking its first message", pane, kind)
			return ""
		case workFirstIneligible:
			return n.driver.Refused(true)
		case workFirstUnsure:
			return LostTimeout
		}
		// agy keeps a message it did not submit in its input box, a long one as "[Pasted text #N +M lines]", and shows
		// one it took above the box: typing it again is safe only when none of that is on the screen.
		s, err := n.input.pane.view.ReadPane(ctx, pane, "visible", 80)
		if err == nil && n.driver != nil && n.driver.Rejected(s) {
			return n.driver.Refused(true)
		}
		if err != nil || PromptShown(s, prompt) {
			return LostTimeout
		}
		if try == FirstPromptTries {
			return fmt.Sprintf(LostTries, FirstPromptTries)
		}
		if n.driver != nil {
			if why := n.driver.PrepareRetry(ctx, pane, s); why != "" {
				return why
			}
		}
		log.Printf("start in pane %s: %s did not take its first message (try %d), typing it again", pane, kind, try)
		err = n.input.pane.HostPrompt(ctx, pane, prompt)
		if errors.Is(err, host.ErrAgentBlocked) || errors.Is(err, host.ErrDialogOpen) {
			// A blocked status is also a first-message acceptance signal (docs/lessons/agents.md): if the agent
			// already reported a conversation (which only happens after a submission), treat it as taken. Otherwise
			// stop retrying (a visible prompt could still be an unsubmitted draft) and ask the user to resolve the
			// dialog and check whether the first message started before resending.
			if a, aerr := n.input.pane.PaneAgent(ctx, pane); aerr == nil && a.Agent == kind && n.driver != nil && n.driver.Reported(*a) {
				return ""
			}
			return LostWorkDialog()
		}
		if err != nil {
			log.Printf("start in pane %s: type the first message again: %v", pane, err)
			return LostTimeout
		}
	}
}

// LostWorkDialog is set when a background first-message retry is blocked by an open dialog on a work agent: the
// earlier attempt may have triggered that dialog, so the user must resolve it and check before resending.
func LostWorkDialog() string {
	return i18n.T(i18n.Default, "hub-transcript_text.work_agent_first_dialog")
}

// workFirstSeen looks at the agent in pane every n.poll for n.wait, until it is seen taking the message.
func (n WorkFirst) workFirstSeen(ctx context.Context, pane, kind string) int {
	deadline := time.Now().Add(n.wait)
	for {
		select {
		case <-ctx.Done():
			return workFirstUnsure
		case <-time.After(n.poll):
		}
		idle := false
		a, err := n.input.pane.PaneAgent(ctx, pane)
		switch {
		case errors.Is(err, host.ErrNoAgent):
			return workFirstGone
		case err != nil:
			// not read: no proof either way
		case a.Agent != kind:
			return workFirstGone
		case a.AgentStatus == proto.StatusWorking || a.AgentStatus == proto.StatusBlocked ||
			a.AgentStatus == proto.StatusDone || n.driver != nil && n.driver.Reported(*a):
			return workFirstTaken
		default:
			if n.driver != nil && n.driver.Ineligible(ctx, pane) {
				return workFirstIneligible
			}
			idle = a.AgentStatus == proto.StatusIdle
		}
		if time.Now().After(deadline) {
			if idle {
				return workFirstUnseen
			}
			return workFirstUnsure
		}
	}
}

// workShownRunes is how many characters of the message in a row count as it being on the screen.
const workShownRunes = 12

// pasteChip is how agy (and Claude Code, Codex) draw a long paste in their input box, anywhere on the screen.
var pasteChip = lazyre.New(`(?i)\[pasted (text|content)`)

// PromptShown: the screen shows a paste placeholder, or workShownRunes characters of prompt in a row anywhere (the
// whole prompt when it is shorter). Spaces and box drawing are left out of both, so wrapping, borders and indentation
// do not matter; the runs overlap, so a part the agent renders differently (Markdown) does not hide the rest.
func PromptShown(screen, prompt string) bool {
	if pasteChip.MatchString(screen) {
		return true
	}
	s, p := shownText(screen), []rune(shownText(prompt))
	if len(p) == 0 {
		return false
	}
	if len(p) <= workShownRunes {
		return strings.Contains(s, string(p))
	}
	for i := 0; ; i += workShownRunes / 2 {
		if i+workShownRunes >= len(p) {
			return strings.Contains(s, string(p[len(p)-workShownRunes:]))
		}
		if strings.Contains(s, string(p[i:i+workShownRunes])) {
			return true
		}
	}
}

// shownText is s without spaces, control characters and box drawing (U+2500 to U+259F).
func shownText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r >= 0x2500 && r <= 0x259F {
			return -1
		}
		return r
	}, s)
}
