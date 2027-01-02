// Package triage owns the Inbox's sorting pass: when open items are asked about, the model call and its verdict, and
// the subscription dry-run preview. The ledger, source desk, sorter and visibility boundary are the domain's existing
// concrete collaborators; the Host supplies only the assistant facts a model call and a background pass need.
//
//persona:layer application
package triage

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/access"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Concurrency is how many items one sorting or admission pass may ask the model about at once.
const Concurrency = 4

// Host is what the sorting pass asks of the assistant around it. Hello, logging and the request-independent language
// come from platform.Base; the remaining methods are the configuration, memory and model facts of one manager.
type Host interface {
	platform.Base

	// TriageSettings is the owner's added names, the Inbox's own sorting rules and the pacing settings.
	TriageSettings(ctx context.Context) (ownerAliases []string, rules string, pace triagepace.Settings)
	// ExtensionContext and MemoryContext assemble the model's background blocks.
	ExtensionContext(ctx context.Context) ([]prompts.ExtensionContext, []string)
	MemoryContext(ctx context.Context, query string) []prompts.ExtensionContext
	// ModelJSON asks the configured triage model for a JSON answer.
	ModelJSON(ctx context.Context, purpose, system, input string, maxTokens int, out any) error
	// FolderPass and HandInbox continue the background work after sorting.
	FolderPass(ctx context.Context)
	HandInbox(ctx context.Context)
	// PassContext carries one source batch through every item of one sorting pass.
	PassContext(ctx context.Context) context.Context
}

// Triage holds the one-pass lock. The sorter keeps its pacing state; the ledger and desk own the items.
type Triage struct {
	book   *ledger.Book
	desk   *source.Desk
	sorter *assist.Sorter
	access *access.Access
	host   Host

	pass *sync.Mutex // one pass at a time, allocated by the assembly and shared with its integration tests
}

// New binds sorting to the Inbox's existing ledger, source desk, sorter and visibility boundary. pass is the single
// one-pass mutex; the assembly owns its allocation so the Service's integration tests can hold the pass back.
func New(book *ledger.Book, desk *source.Desk, sorter *assist.Sorter, boundary *access.Access, pass *sync.Mutex, host Host) *Triage {
	return &Triage{book: book, desk: desk, sorter: sorter, access: boundary, pass: pass, host: host}
}

// Wait waits until a sorting pass started before the call has finished.
func (t *Triage) Wait() {
	t.pass.Lock()
	t.pass.Unlock() //nolint:staticcheck // waiting for the pass
}

// Pass sorts open items whose content changed since they were last looked at into "Needs you" / "FYI" / "Noise" with a
// one-line summary. One pass runs at a time; the pass outlives the caller.
func (t *Triage) Pass(ctx context.Context) {
	if !t.pass.TryLock() {
		return
	}
	aliases, rules, pace := t.host.TriageSettings(ctx)
	hello := t.host.Hello(ctx)
	todo, kept := t.sorter.Due(assist.NewCriteria(append([]string{hello.Owner}, aliases...), triagepace.Cooldown(pace),
		strings.TrimSpace(rules) != ""), triagepace.Now())
	t.book.SaveWrites(ctx, kept, "its triage by rule")
	if len(todo) == 0 {
		t.pass.Unlock()
		t.host.FolderPass(ctx)
		t.host.HandInbox(ctx)
		return
	}
	ctx = context.WithoutCancel(ctx)
	go func() {
		defer t.pass.Unlock()
		triageCtx := t.host.PassContext(ctx)
		sem := make(chan struct{}, Concurrency)
		var wg sync.WaitGroup
		for _, r := range todo {
			wg.Add(1)
			sem <- struct{}{}
			go func(r ledger.Ref) {
				defer wg.Done()
				defer func() { <-sem }()
				if w := t.One(triageCtx, r); w != nil {
					// Undone, the item is untriaged again: the next pass asks the model again.
					if failed := t.book.SaveWrites(ctx, []*ledger.Write{w}, "its triage"); !failed[r.ID()] {
						if t.desk.ReconcileExternalEntityState(ctx, r) {
							t.host.HandInbox(ctx)
						}
					}
				}
			}(r)
		}
		wg.Wait()
		t.host.FolderPass(ctx) // where the items go (inbox/organize/folders.go), in its own background pass
		t.host.HandInbox(ctx)
	}()
}

// One asks the model about an item in the list whose content changed and gives the answer to the sorter. It returns the
// change, settled; nil when the item was left as it was.
func (t *Triage) One(ctx context.Context, r ledger.Ref, onlyLast ...string) *ledger.Write {
	started := time.Now()
	last, v := t.Ask(ctx, r, 90*time.Second, onlyLast...)
	if ctx.Err() != nil || v.State() == assist.Excluded || (len(onlyLast) > 0 && last != onlyLast[0]) {
		return nil
	}
	t.book.SyncRuleVisibility(ctx)
	w := t.sorter.Sort(r, last, v, started)
	if w != nil && v.Err() != nil && v.State() != assist.Paused {
		t.host.Logf("inbox: triage %s: %v", r.ID(), v.Err())
	}
	return w
}

// Ask asks the model about one item, under the item's own rules when its source sent some (they replace inbox.rules; the
// default criteria stay underneath). last is the Last it asked about. A new item of a round is not in the Inbox yet, so
// its visibility is read from the item itself.
func (t *Triage) Ask(ctx context.Context, r ledger.Ref, timeout time.Duration, onlyLast ...string) (last string, v assist.Verdict) {
	last = t.book.CopyOf(r).Last
	allowed, err := t.access.RefAllowed(ctx, r)
	if err != nil {
		return last, assist.NoVerdict(assist.Failed, i18n.T(t.host.Lang(ctx), "assistant-inbox_triage.failed"), err)
	}
	if !allowed {
		return last, assist.NoVerdict(assist.Excluded, "", nil)
	}
	hello := t.host.Hello(ctx)
	now := t.book.CopyOf(r)
	if len(onlyLast) > 0 && now.Last != onlyLast[0] {
		return now.Last, v
	}
	input := prompts.RenderInboxItem(t.sorter.TriagePromptItem(&now, answerlang.Of(hello.Locale)))
	return now.Last, t.ModelIn(ctx, input, strings.TrimSpace(now.Rules), timeout, hello).Shown(triagepace.Saw(now.Context, now.Lark))
}

// ModelIn asks the triage model about one item's prompt input under rules (its source's; "" the Inbox's), with the same
// owner and language snapshot as the input.
func (t *Triage) ModelIn(ctx context.Context, input, rules string, timeout time.Duration, hello assistantwire.Hello) assist.Verdict {
	aliases, configuredRules, _ := t.host.TriageSettings(ctx)
	if rules == "" {
		rules = configuredRules
	}
	extContext, _ := t.host.ExtensionContext(ctx)
	extContext = append(extContext, t.host.MemoryContext(ctx, input)...)
	system := prompts.RenderInboxTriage(prompts.InboxTriage{Owner: hello.Owner, Aliases: aliases, Rules: rules,
		Language: answerlang.Of(hello.Locale), Context: extContext})
	var out struct {
		Tier         string `json:"tier"`
		ResponseTier string `json:"response_tier"`
		Summary      string `json:"summary"`
		Reason       string `json:"reason"`
		Urgent       bool   `json:"urgent"`
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	err := t.host.ModelJSON(cctx, assistantwire.PurposeInboxTriageItem, system, input, 0, &out)
	slow := errors.Is(cctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	cancel()
	paused, quota := models.ModelPaused(err)
	state, why, tier, summary, reason, urgent := inboxcontext.TriageOutcome(t.host.Lang(ctx), paused, quota,
		ai.IsNotConfigured(err), slow, out.Tier, out.Summary, out.Reason, out.Urgent,
		func(s string, n int) string { return textfmt.Clip(textfmt.OneLine(s), n) })
	if state != "" {
		return assist.NoVerdict(state, why, err).Called(models.IsPurposeDisabled(err))
	}
	var response assistantwire.InboxResponseTier
	if tier == record.TierAction {
		response = inboxautoagent.NormalizeResponseTier(out.ResponseTier)
	}
	return assist.NewVerdict(tier, summary, reason, urgent, response).Called(false)
}

const (
	previewMost = 3
	previewWait = 45 * time.Second
)

// Preview is inbox.triage_preview: one verdict a thing, in order. Nothing is kept: no item, no triage state, no log of
// what it says.
func (t *Triage) Preview(ctx context.Context, p assistantwire.InboxTriagePreview) []assistantwire.InboxTriageVerdict {
	things := p.Things
	if len(things) > previewMost {
		things = things[:previewMost]
	}
	from := p.Source
	if from == "" {
		from = "-preview" // no source has it: its kinds come with the request
	}
	hello := t.host.Hello(ctx)
	language := answerlang.Of(hello.Locale)
	out := make([]assistantwire.InboxTriageVerdict, len(things))
	var wg sync.WaitGroup
	for i, thing := range things {
		it := &record.InboxItem{ID: "preview", Source: from}
		source.FillConnector(it, thing)
		allowed, err := t.access.ItemAllowed(ctx, it)
		if err != nil || !allowed {
			why := "This chat is excluded from AI reads."
			if err != nil {
				why = "Chat visibility could not be verified."
			}
			out[i] = assistantwire.InboxTriageVerdict{State: "error", Why: why}
			continue
		}
		item := t.sorter.TriagePromptItem(it, language)
		if item.Described == "" {
			item.Described = p.Kinds[it.Kind]
		}
		input := prompts.RenderInboxItem(item)
		wg.Go(func() {
			v := t.ModelIn(ctx, input, it.Rules, previewWait, hello)
			out[i] = assistantwire.InboxTriageVerdict{Tier: v.Tier(), Summary: v.Summary(), Reason: v.Reason(), Urgent: v.Urgent(),
				State: v.State(), Why: v.Why()}
		})
	}
	wg.Wait()
	return out
}
