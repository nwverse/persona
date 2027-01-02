package agentnaming

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/titleguard"
	"github.com/nwverse/persona/server/internal/assistant/titlelang"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Budgets for the detached start-naming job (#15674). Unlike the synchronous agents.tab_name and
// autoname callers, this goroutine blocks no start, so its model budget can cover a cold CLI
// launcher plus the first reasoning turn, which regularly passes tabName's eight-second cap. Both
// stay finite so a stuck model cannot leak the goroutine; tests compress these vars.
var (
	// tabNameSyncTimeout is the agent.title budget on the paths that still answer a caller: the
	// agents.tab_name bus method and the autonameTabs batch. It stays at the original eight seconds;
	// only the detached start-naming job uses the longer agentTitleAsyncTimeout. Tests compress it.
	tabNameSyncTimeout = 8 * time.Second
	// agentTitleAsyncTimeout bounds only the agent.title model call.
	agentTitleAsyncTimeout = 30 * time.Second
	// agentTabLaterTimeout bounds the whole job: the model call, delayed tab identity resolution and
	// the guarded rename, leaving headroom after a model answer that spends the model budget.
	agentTabLaterTimeout = 45 * time.Second
)

// TabNameSynchronously names one prompt with the short budget used by request-answering callers.
func (c *Component) TabNameSynchronously(ctx context.Context, prompt string) string {
	return c.TabName(ctx, prompt, tabNameSyncTimeout)
}

// TabName asks agent.title for a short localized Agent title using the given model budget.
// "" when there is no message or the model fails: the session keeps its placeholder.
func (c *Component) TabName(ctx context.Context, prompt string, timeout time.Duration) string {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return ""
	}
	if r := []rune(prompt); len(r) > 1500 {
		prompt = string(r[:1500])
	}
	m := c.models()
	if m == nil {
		return ""
	}
	lang := titlelang.Hint(prompt)
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	r, err := m.PurposeModel("agent.title").Chat(cctx, ai.Request{
		System:          prompts.RenderTabName(),
		Messages:        []ai.Message{{Role: ai.RoleUser, Content: prompts.RenderTabNameInput(prompts.TabNameInput{Prompt: prompt, Language: lang})}},
		MaxTokens:       200,
		DisableThinking: true,
	})
	if err != nil {
		if !ai.IsPaused(err) {
			c.host.Logf("tab name: %v", err)
		}
		return ""
	}
	cleaned := titleguard.StripThinking(r.Text)
	if titleguard.ReplyIsThinkingLeak(cleaned) {
		c.host.Logf("tab name: dropped thinking leakage %q", textfmt.Clip(textfmt.OneLine(r.Text), 80))
		return ""
	}
	name := FinalizeTitle(r.Text, prompt, lang, true)
	if name == "" {
		c.host.Logf("tab name: nothing usable in %q", textfmt.Clip(textfmt.OneLine(r.Text), 80))
	}
	return name
}

// NameAgentTabLater finishes a start's model naming off its caller's path. A start with no usable session/tab identity
// is left to the ordinary background naming pass rather than guessing which session or user-chosen label to replace.
func (c *Component) NameAgentTabLater(p assistantwire.AgentTabNameStart) {
	if string(p.SessionID) == "" || p.ExpectedTabName == "" || strings.TrimSpace(p.NameFrom) == "" {
		return
	}
	c.Go(func() {
		ctx, cancel := context.WithTimeout(c.host.RunCtx(), agentTabLaterTimeout)
		defer cancel()
		name := c.TabName(ctx, p.NameFrom, agentTitleAsyncTimeout)
		if name == "" || name == p.ExpectedTabName {
			return
		}
		p, ok := c.startedTabIdentity(ctx, p)
		if !ok {
			return
		}
		// The node compares both identities again immediately before renaming, so a manual rename while the model was
		// running always wins. Never replace this with an unguarded session.rename.
		if err := c.host.Call(ctx, string(p.MachineID), assistantwire.DeviceSessionRenameTabIfCurrent, map[string]any{
			"session_id": string(p.SessionID), "tab_id": string(p.TabID), "expected_tab_name": p.ExpectedTabName, "tab_name": name,
		}, nil); err != nil {
			if ctx.Err() == nil {
				c.host.Logf("tab name %s: %v", string(p.SessionID), err)
			}
			return
		}
		// PutInitialTitle records the local placeholder for display. Advance it only after the guarded rename lands.
		if err := c.PutInitialTitle(ctx, string(p.MachineID), string(p.SessionID), name); err != nil {
			c.host.Logf("tab name %s: save session title: %v", string(p.SessionID), err)
			return
		}
		c.host.PublishSessions(string(p.MachineID))
	})
}

// startedTabIdentity waits off the start path when an async node's first answer had no tab yet. A different observed
// label ends the attempt rather than guessing that it was a host suffix: it may be the owner's rename.
func (c *Component) startedTabIdentity(ctx context.Context, p assistantwire.AgentTabNameStart) (assistantwire.AgentTabNameStart, bool) {
	if p.TabID != "" {
		return p, true
	}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		current, found := c.RawSession(ctx, string(p.MachineID), string(p.SessionID))
		if found {
			label := current.RenamableTabName()
			if label != "" && label != p.ExpectedTabName {
				return p, false
			}
			if id := cmp.Or(current.SlotID, current.TabID); label == p.ExpectedTabName && id != "" {
				p.TabID = assistantwire.AgentTabID(id)
				return p, true
			}
		}
		select {
		case <-ctx.Done():
			return p, false
		case <-tick.C:
		}
	}
}
