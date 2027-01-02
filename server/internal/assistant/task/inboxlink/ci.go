package inboxlink

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// filedCI says the PR status claim filed the item for a CI failure it saw.
func filedCI(it *record.InboxItem) bool {
	return it.Kind == "ci_failed" && strings.HasPrefix(it.Last, "pr-ci:")
}

// FilesCI reports whether Inbox can file the failures of the review at url. Any other link keeps the direct route.
func FilesCI(url string) bool {
	_, link, err := repository.ParseTaskLink(url)
	return err == nil && link.Kind == "pull_request"
}

// ReceivesPRCI reports whether a task already owns the PR CI failure and is not waiting for the owner.
func ReceivesPRCI(t todobook.Todo, prURL string, forward, direct, needsUser bool) bool {
	if t.DoneAt != nil || t.Cancelled() || t.StartError != "" || t.Phase == assistantwire.TaskPhaseReviewing {
		return false
	}
	if needsUser || (t.WaitState != nil && t.WaitState.WaitingOn == assistantwire.WaitUser) {
		return false
	}
	parked := t.WaitingKind == string(assistantwire.WaitExternal) ||
		(t.WaitState != nil && t.WaitState.WaitingOn == assistantwire.WaitExternal)
	if t.WaitingKind != "" && !parked {
		return false
	}
	return t.CIGoesToAgent(prURL, forward, parked, direct)
}

// CI is an item about a CI failure, empty for any other.
type CI struct {
	url         string
	at          time.Time
	filed, told bool
}

func (c CI) URL() string { return c.url }
func (c CI) Filed() bool { return c.filed } // by the PR status claim

// lookWait bounds how long a CI notification waits for the pull request's next look, which comes within minutes.
const lookWait = 30 * time.Minute

// ToldElsewhere reports whether the Inbox stays silent about the item, given the pull request as last looked at: own, at
// looked. reaches: the PR status itself tells the task's Agent or supervisor. A notification waits for the next look,
// which says whose failure it is. Where only the Inbox tells, it does so once for the filed item and what joins it.
func (c CI) ToldElsewhere(own bool, looked, now time.Time, reaches bool) bool {
	if c.filed {
		return reaches
	}
	return looked.Before(c.at) && now.Sub(c.at) < lookWait || own && (reaches || c.told)
}

// ToldCI reports whether the Inbox told the supervisor of todo of the item the PR status claim filed with cursor row.
func (l *Linker) ToldCI(todo, row string) (told bool) {
	l.book.Step(func(b *ledger.Step) {
		for _, it := range b.Rows() {
			if it.Kind == "ci_failed" && it.Agent != nil && it.Agent.TodoID == todo {
				_, last := it.Agent.Signaled()
				told = told || last == "pr-ci:"+row
			}
		}
	})
	return told
}

// CIOf reads the item as a CI failure on one pull request.
func (l *Linker) CIOf(r ledger.Ref) (c CI) {
	l.book.Step(func(b *ledger.Step) {
		it := b.Of(r)
		if it == nil {
			return
		}
		if prs, _ := PRs(it); it.Kind == "ci_failed" && len(prs) == 1 {
			c = CI{url: prs[0], at: it.UpdatedAt, filed: filedCI(it)}
			if it.Agent != nil {
				count, _ := it.Agent.Signaled()
				c.told = count > 0
			}
		}
	})
	return c
}
