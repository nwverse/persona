package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/echomatch"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// firstPromptWait is how long the transcript has to show the first message after it was typed; firstPromptRecover how
// long Claude then has to show its input box again before the message is typed once more. Tests doctor.Shorten both.
var firstPromptWait, firstPromptRecover = 15 * time.Second, 30 * time.Second

// firstAfterDialogWait is how long a first message held back by a dialog waits for it to be answered;
// firstAfterDialogPoll how often the pane is looked at meanwhile. Tests doctor.Shorten both.
var firstAfterDialogWait, firstAfterDialogPoll = 30 * time.Minute, time.Second

// boxFreeAfterDialog: Claude in pane is past its dialog, its input box on screen and empty (ready); gone when claude
// is no longer in the pane.
func (n *Node) BoxFreeAfterDialog(ctx context.Context, pane string) (ready, gone bool) {
	a, err := n.paneIO().PaneAgent(ctx, pane)
	if errors.Is(err, host.ErrNoAgent) || err == nil && a.Agent != "" && a.Agent != "claude" {
		return false, claude.ReadyShellInFront(ctx, pane, readyPanePort{n})
	}
	if err != nil || a.AgentStatus == proto.StatusBlocked || a.AgentStatus == proto.StatusWorking {
		return false, false
	}
	// A host without colors (host.PlainScreen) refuses every colored read, which kept the message held for good after
	// the dialog was answered. Its plain screen decides then: any text in the box but the new-session tip is a draft.
	read := n.ReadPaneANSI
	if n.plainScreen(pane) {
		read = n.readPane
	}
	s, err := read(ctx, pane, "visible", 60)
	if err != nil {
		return false, false
	}
	code, in := screen.CheckClaude(s)
	return code == "" && in.Box, false
}

// firstPromptTaken waits for the transcript to show a message from since on, for firstPromptWait after it was typed.
// While the owned draft remains (including image/long-paste placeholders), retry only Enter, with claudeTiming.Grace
// between attempts: image decoding can swallow an early Enter. Never press keys on a dialog or another draft.
// entered records any attempted Enter, even a failed RPC: its delivery is ambiguous, so the caller must not re-paste.
// At the deadline, working also counts as taken: typing it again would run it twice.
func (attempt *claudeAttempt) Observe(ctx context.Context, typedAt time.Time) (taken, entered bool) {
	n, pane, id, prompt, draft := attempt.cli.n, attempt.pane, attempt.id, attempt.prompt, attempt.draft
	deadline := typedAt.Add(firstPromptWait)
	nextEnter := typedAt.Add(n.claudeTiming.Grace)
	for {
		select {
		case <-ctx.Done():
			return false, entered
		case <-time.After(firstPromptPoll):
		}
		if attempt.Taken() {
			return true, entered
		}
		if time.Now().After(deadline) {
			break
		}
		if s, err := n.ReadPaneANSI(ctx, pane, "visible", 60); err == nil {
			if code, in := screen.CheckClaude(s); code == screen.InputDraft && draft.matches(in.Text, prompt) && !time.Now().Before(nextEnter) {
				// The transcript may have appeared during the screen read. Do not send another Enter then.
				if attempt.Taken() {
					return true, entered
				}
				entered = true
				n.logf("start %s: first prompt still in the input box, pressing enter", id)
				_ = n.paneIO().SendKeys(ctx, pane, "enter")
				nextEnter = time.Now().Add(n.claudeTiming.Grace)
			}
		}
	}
	a, err := n.paneIO().PaneAgent(ctx, pane)
	return err == nil && a.AgentStatus == proto.StatusWorking, entered
}

// firstWatchTaken attaches lazily if Claude has not created the file before typing. Unlike quick metadata's
// bounded head/tail, promptWatch reads complete image-bearing lines, and filters older matching rows on late attach.
func (a *claudeAttempt) Taken() bool {
	watch, n, id := a.promptWatch, a.cli.n, a.id
	if watch.path == "" {
		watch.path = n.TranscriptPath(id)
	}
	return watch.took()
}

// firstDraft pins the first observed paste placeholder before any recovery key. Claude increments its chip IDs
// for later pastes: the input lock serializes Persona sends, but cannot prevent a person replacing the terminal draft.
// A changed placeholder or appended text must not receive our next Enter, even when the original prompt was long.
type firstDraft struct {
	placeholder   string
	expectedPaste int // a fresh session assigns image chips first, then the text chip
}

func (n *Node) firstDraftFor(id, prompt string) *firstDraft {
	d := &firstDraft{}
	if p := n.TranscriptPath(id); p != "" {
		if st, err := os.Stat(p); err == nil && (st.Size() >= 256*1024 || !n.metadata().Read(p, st).Tail().LastPromptAt.IsZero()) {
			return d // resumed sessions may already have paste IDs; pin their first observed draft instead
		}
	}
	d.expectedPaste = 1 + strings.Count(attachedNote.FindString(prompt), "\n"+imagePathLine)
	return d
}

func (d *firstDraft) matches(box, prompt string) bool {
	if !claude.PendingPrompt(box, prompt) {
		return false
	}
	if pastePlaceholder.MatchString(box) {
		if d.expectedPaste > 0 {
			_, number, _ := strings.Cut(box, "[Pasted text #")
			expected := fmt.Sprint(d.expectedPaste)
			if !strings.HasPrefix(number, expected+" ") && !strings.HasPrefix(number, expected+"]") {
				return false // another paste arrived before our first screen read
			}
		}
		key := strings.Join(strings.Fields(box), "") // ignore wrapping, not chip IDs or added text
		if d.placeholder == "" {
			d.placeholder = key
		}
		return d.placeholder == key
	}
	return d.placeholder == ""
}

// firstPromptPoll is how often firstPromptTaken looks at the transcript.
var firstPromptPoll = 500 * time.Millisecond

// readyForFirstPrompt waits for Claude's input box to show again (accepting a trust dialog on the way) and checks the
// box is empty: "" when the message can be typed again, else why not.
func (attempt *claudeAttempt) Ready(ctx context.Context) string {
	n, pane, prompt, draft := attempt.cli.n, attempt.pane, attempt.prompt, attempt.draft
	rctx, cancel := context.WithTimeout(ctx, firstPromptRecover)
	defer cancel()
	a, err := n.waitReady(rctx, pane, nil)
	switch {
	case ctx.Err() != nil:
		return termflow.LostTimeout
	case err != nil:
		return lostNoBox
	case a.AgentStatus == proto.StatusBlocked:
		return termflow.LostDialog
	}
	s, err := n.ReadPaneANSI(ctx, pane, "visible", 60)
	if err != nil {
		return lostNoBox
	}
	switch code, in := screen.CheckClaude(s); {
	case code == screen.DialogOpen:
		return termflow.LostDialog
	case code == screen.InputDraft && draft.matches(in.Text, prompt):
		return lostDraft
	case code == screen.InputDraft:
		return lostOther
	}
	return ""
}

// promptedSince: the session's transcript has a message to the agent from since on (a second earlier, for the
// transcript's own clock rounding), as written now: a held first message that just went in counts (metaNow).
func (n *Node) PromptedSince(id string, since time.Time) bool {
	p := n.TranscriptPath(id)
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	if err != nil {
		return false
	}
	at := n.metadata().Fresh(p, st).Tail().LastPromptAt
	return !at.IsZero() && !at.Before(since.Add(-time.Second))
}

type claudeAttempt struct {
	cli              claudeCLI
	pane, id, prompt string
	*promptWatch
	draft *firstDraft
}

func (*Node) FirstText(prompt string) string {
	text := inertControls(keepImagePaths(prompt))
	return claude.EscapeMessageText(text)
}

func (n *Node) WatchFirst(pane, id, prompt string, since time.Time) termflow.Attempt {
	watch := n.watchPrompt(id, prompt)
	if watch == nil {
		watch = &promptWatch{want: echomatch.Words(prompt)}
	}
	watch.after = since
	return &claudeAttempt{claudeCLI{plainCLI{n}}, pane, id, prompt, watch, n.firstDraftFor(id, prompt)}
}

func (a *claudeAttempt) Next() { a.draft = &firstDraft{} }

var goalVerdictWait = 5 * time.Second

func (n *Node) opening() termflow.First {
	input := n.terminalInput()
	return termflow.NewFirst(input, n.cli("claude"), claude.GoalOutcome, goalVerdictWait, n, n.state, switchConnection{n}, &n.firstWait, &n.dialogWait, n.firstPromptParent, firstPromptWait, firstPromptRecover, firstAfterDialogWait, firstAfterDialogPoll)
}

const lostDraft = "首条消息停在输入框里没有发出去，Agent 还没开始：在电脑上按回车，或者清空输入框后在这里重发。"

const lostOther = "输入框里有别的内容，首条消息没有再送，Agent 还没开始：看看电脑上的终端，再在这里把任务重发一遍。"

const lostNoBox = "Claude 没有回到可以输入的状态，首条消息没有送进去，Agent 还没开始：看看电脑上的终端，再在这里把任务重发一遍。"

const lostUltracode = "ultracode 的开关命令可能还停在电脑上的输入框里，首条消息没有送进去，Agent 还没开始：看看电脑上的终端，再在这里把任务重发一遍。"
