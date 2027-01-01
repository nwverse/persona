package post

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/notifylog"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	postKind = "assistant_post"
	// Window is how long a conversation's post updates the existing row.
	Window = 30 * time.Minute
	// A post's fields are cut like the Inbox's own: a title and a line for the list, a summary for the detail. The body
	// is the whole text of a long briefing, cut only past a few screens.
	titleMax, reasonMax, bodyMax = 80, 120, 6000
	// SummaryMax is the maximum summary length a posted row keeps.
	SummaryMax = 600
)

// Host is what posting asks of the assistant around it. Schedule returns the shared schedule component; the other
// methods are the conversation, privacy and link facts the write needs.
type Host interface {
	InboxPostSetting(ctx context.Context) *bool
	ScheduledInboxTask(ctx context.Context, machine, session string) (schedule.Task, bool)
	LockedSchedule(ctx context.Context) (*schedule.Schedule, error)
	Ready(ctx context.Context) error
	ConversationAvailable(ctx context.Context, machine, session string) error
	HoldConversationRead() func()
	JustMeNow(machine, session string) bool
	SelfPolicy(ctx context.Context, self string) (redacts, hidesFromExtensions bool)
	WebBase(ctx context.Context) string
	ConversationLink(web, machine, session string) string
	Session(ctx context.Context, machine, session string) (proto.Session, bool)
	LastTurn(ctx context.Context, machine, session string) string
	Logf(format string, args ...any)
}

// Posts writes the assistant's own rows through the source desk.
type Posts struct {
	book *ledger.Book
	desk *source.Desk
	host Host
}

// New binds posting to the ledger, the source desk and the assistant's facilities.
func New(book *ledger.Book, desk *source.Desk, host Host) *Posts {
	return &Posts{book: book, desk: desk, host: host}
}

// Args are one post's title, summary, tier, reason and optional source label. Use NewArgs; the schedule destination
// is applied when the post comes from a scheduled task.
type Args struct {
	title, summary, tier, reason, sourceLabel string
	folder                                    string
}

// NewArgs names the fields of a post.
func NewArgs(title, summary, tier, reason, sourceLabel string) Args {
	return Args{title: title, summary: summary, tier: tier, reason: reason, sourceLabel: sourceLabel}
}

func (a *Args) applyTaskDestination(task schedule.Task) {
	if a.sourceLabel == "" {
		a.sourceLabel = task.InboxSource
		if a.sourceLabel == "" {
			a.sourceLabel = i18n.InboxScheduledSourceLabel
		}
	}
	a.folder = task.InboxFolder
}

// On says whether the assistant may put rows into the Inbox (the Inbox Sources page's switch; on unless turned off).
func (p *Posts) On(ctx context.Context) bool {
	on := p.host.InboxPostSetting(ctx)
	return on == nil || *on
}

// Tool puts the conversation the call comes from into the user's Inbox (prompts/mcp/inbox/inbox_post.md).
func (p *Posts) Tool(ctx context.Context, machine, self string, raw json.RawMessage) (string, error) {
	var in struct {
		Title       string `json:"title"`
		Summary     string `json:"summary"`
		Tier        string `json:"tier"`
		Reason      string `json:"reason"`
		SourceLabel string `json:"source_label"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", fmt.Errorf("arguments: %v", err)
	}
	a := NewArgs(in.Title, in.Summary, in.Tier, in.Reason, in.SourceLabel)
	if strings.TrimSpace(a.title) == "" || strings.TrimSpace(a.summary) == "" {
		return "", errors.New("title and summary are required")
	}
	if strings.TrimSpace(a.reason) == "" {
		return "", errors.New("reason is required: say which request of the user's (or which task setting) makes this post")
	}
	switch a.tier {
	case "", record.TierFYI, record.TierAction:
	default:
		return "", fmt.Errorf("tier %q: use \"action\" (needs the user) or \"fyi\" (worth knowing)", a.tier)
	}
	redacts, hides := p.host.SelfPolicy(ctx, self)
	if p.host.JustMeNow(machine, self) || redacts || hides {
		// Like notify_user: a meeting's side turn and a conversation of a private space put nothing where the lists
		// (and the extensions that read them) can show it.
		return "", errors.New("this conversation can't be put into the Inbox")
	}
	if !p.On(ctx) {
		return "The user turned off \"Put assistant results in the Inbox\" (Inbox Sources), so nothing was added. If it matters, say so in this conversation.", nil
	}
	a.sourceLabel = strings.TrimSpace(a.sourceLabel)
	if err := assistantwire.CheckInboxSourceLabel(a.sourceLabel); err != nil {
		return "", err
	}
	if task, ok := p.host.ScheduledInboxTask(ctx, machine, self); ok {
		a.applyTaskDestination(task)
	}
	_, updated, err := p.Post(ctx, machine, self, a, time.Now())
	if err != nil {
		return "", err
	}
	if updated {
		return "The Inbox row for this conversation was updated.", nil
	}
	return "Added to the user's Inbox: it opens this conversation.", nil
}

// Post puts machine's conversation session into the Inbox. Under the hood it is a generic connector row of the
// source "assistant", thread = the conversation. A post within Window of the conversation's row updates that
// row, reopened when it was handled; any other makes a new one. The user's own policy for the source still applies.
func (p *Posts) Post(ctx context.Context, machine, session string, a Args, now time.Time) (id string, updated bool, err error) {
	// A delayed tool call or scheduled completion must not copy a deleted
	// transcript into a new or existing Inbox row. Keep the check and save
	// together with respect to deletion, while preserving already saved rows.
	defer p.host.HoldConversationRead()()
	if err := p.host.ConversationAvailable(ctx, machine, session); err != nil {
		return "", false, err
	}
	if err := p.host.Ready(ctx); err != nil {
		return "", false, err
	}
	title := textfmt.Clip(textfmt.OneLine(strings.TrimSpace(a.title)), titleMax)
	body, summary := text(a.summary)
	tier := a.tier
	if tier == "" {
		tier = record.TierFYI
	}
	l := p.book.UserLang()
	label := i18n.T(l, "assistant-inbox_post.label")
	link := ""
	if web := p.host.WebBase(ctx); web != "" { // an older app opens the row's url in its link card; without an address it has none
		link = p.host.ConversationLink(web, machine, session)
	}
	thread := machine + "/" + session
	sum := sha1.Sum([]byte(thread + "\n" + now.UTC().Format(time.RFC3339Nano)))
	thing := connector.InboxThing{Thread: thread, Kind: postKind, Label: label, Title: title,
		Preview: textfmt.Clip(summary, 120), Context: title + "\n" + body, At: now, Last: hex.EncodeToString(sum[:8]), URL: link,
		Tier: connector.Tier(tier), Why: textfmt.Clip(textfmt.OneLine(strings.TrimSpace(a.reason)), reasonMax)}
	p.book.SyncRuleVisibility(ctx)
	return p.desk.Post(ctx, source.NewPost(machine, session, label, thing).WithText(body, summary).Filed(a.sourceLabel, a.folder), Window)
}

// text is a post's text as the row keeps it: body, the Markdown as written (cut past bodyMax), and summary, its words
// without the marks on one line (cut to SummaryMax). Text that is all marks keeps them.
func text(value string) (body, summary string) {
	body = textfmt.Clip(strings.TrimSpace(value), bodyMax)
	summary = textfmt.OneLine(textfmt.PlainMarkdown(body))
	if summary == "" {
		summary = textfmt.OneLine(body)
	}
	return body, textfmt.Clip(summary, SummaryMax)
}

// Every ends a run of a task set to "every": its conversation (machine, session) just finished a turn, and the row
// says what the run answered: its whole last reply, read from the conversation, as written (the session list's
// last_text is a line cut at 200 characters, kept only when the reply cannot be read). A run that failed or answered
// nothing puts nothing there (the failure is told as ever).
func (p *Posts) Every(ctx context.Context, machine, session string) {
	sc, err := p.host.LockedSchedule(ctx)
	if err != nil {
		return
	}
	var task schedule.Task
	for i := range sc.Tasks {
		t := sc.Tasks[i]
		if t.InboxEvery() && ((t.RunMachineID == "" || t.RunMachineID == machine) && t.RunSessionID == session ||
			(t.MachineID == "" || t.MachineID == machine) && t.SessionID == session) {
			task = t
			break
		}
	}
	if task.InboxEvery() {
		// Several one-off tasks can run in one chat. Its most recent run owns the result.
		for i := len(sc.Runs) - 1; i >= 0; i-- {
			run := sc.Runs[i]
			if !notifylog.RunEligible(run) || !notifylog.RunMatchesSession(run, machine, session) {
				continue
			}
			task = schedule.Task{}
			if index := sc.IndexLocked(run.RefID); index >= 0 {
				task = sc.Tasks[index]
			}
			break
		}
	}
	sc.Mu.Unlock()
	if !task.InboxEvery() || !p.On(ctx) {
		return
	}
	sess, ok := p.host.Session(ctx, machine, session)
	if !ok || sess.Status == proto.StatusWorking || strings.TrimSpace(sess.TurnError) != "" || strings.TrimSpace(sess.LastText) == "" {
		return
	}
	reply := sess.LastText
	if answer := p.host.LastTurn(ctx, machine, session); answer != "" {
		reply = wire.AssistantCardText(answer) // a view block as the words it falls back to, as last_text has it
	}
	reason := i18n.T(p.book.UserLang(), "assistant-inbox_post.every_reason")
	a := NewArgs(task.LabelIn(p.book.UserLang()), reply, record.TierFYI, reason, "")
	a.applyTaskDestination(task)
	if _, _, err := p.Post(ctx, machine, session, a, time.Now()); err != nil {
		p.host.Logf("task %s: Inbox row: %v", task.ID, err)
	}
}
