// Wave 12-3 Codex rewind target matching: the transcript grouping and
// occurrence selection that locate the message a rewind/edit targets. It is
// node-free; the root package owns the rewind RPC error type and the W11
// codexRewindTurn wire shape, adapting both through narrow ports/projections.
package assistant

import (
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Rewind error codes mirrored from the node rewind package; the root adapter
// rebuilds the typed rpc.Error so callers and white-box tests see identical
// errors.
const (
	RewindCodeBusy        = "rewind_busy"
	RewindCodeUnsupported = "rewind_unsupported"
	RewindCodeMismatch    = "rewind_mismatch"
)

// RewindTargetDeps builds the root rewind error for a coded refusal.
type RewindTargetDeps interface {
	Fail(code, format string, args ...any) error
}

// CodexRewindRequest is the target a rewind selects: prompt text, 1-based
// occurrence counting from the end and an optional prompts-after count.
type CodexRewindRequest struct {
	prompt       string
	occurrence   int
	promptsAfter *int
}

// NewCodexRewindRequest builds a rewind target request projection.
func NewCodexRewindRequest(prompt string, occurrence int, promptsAfter *int) CodexRewindRequest {
	return CodexRewindRequest{prompt: prompt, occurrence: occurrence, promptsAfter: promptsAfter}
}

// Prompt returns the requested prompt text.
func (r CodexRewindRequest) Prompt() string { return r.prompt }

// Occurrence returns the 1-based occurrence from the end.
func (r CodexRewindRequest) Occurrence() int { return r.occurrence }

// PromptsAfter returns the optional number of prompts after the target.
func (r CodexRewindRequest) PromptsAfter() (*int, bool) {
	return r.promptsAfter, r.promptsAfter != nil
}

// CodexRewindPart is one content part of a Codex turn item.
type CodexRewindPart struct {
	typ  string
	text string
}

// NewCodexRewindPart builds a content-part projection.
func NewCodexRewindPart(typ, text string) CodexRewindPart {
	return CodexRewindPart{typ: typ, text: text}
}

// Type returns the part type.
func (p CodexRewindPart) Type() string { return p.typ }

// Text returns the part text.
func (p CodexRewindPart) Text() string { return p.text }

// CodexRewindItem is one Codex turn item.
type CodexRewindItem struct {
	typ     string
	content []CodexRewindPart
}

// NewCodexRewindItem builds an item projection.
func NewCodexRewindItem(typ string, content []CodexRewindPart) CodexRewindItem {
	return CodexRewindItem{typ: typ, content: content}
}

// Type returns the item type.
func (i CodexRewindItem) Type() string { return i.typ }

// Content returns the item content parts.
func (i CodexRewindItem) Content() []CodexRewindPart { return i.content }

// CodexRewindTurn is one Codex turn and its items.
type CodexRewindTurn struct {
	status string
	items  []CodexRewindItem
}

// NewCodexRewindTurn builds a turn projection.
func NewCodexRewindTurn(status string, items []CodexRewindItem) CodexRewindTurn {
	return CodexRewindTurn{status: status, items: items}
}

// Status returns the turn status.
func (t CodexRewindTurn) Status() string { return t.status }

// Items returns the turn items.
func (t CodexRewindTurn) Items() []CodexRewindItem { return t.items }

type codexLineGroup struct {
	prefix  string
	firstID string
	seq     int
	items   []proto.Item
}

type codexInput struct {
	prefix    string
	firstID   string
	seq       int
	raw       string
	matchText bool
}

// ResolveCodexTargetItem groups transcript items by their line prefix and
// returns the canonical prompt text, occurrence and prompts-after counts for
// targetItemID, plus its canonical first item id.
func ResolveCodexTargetItem(d RewindTargetDeps, f *transcript.File, targetItemID string) (prompt string, occurrence, promptsAfter int, canonicalID string, err error) {
	items, _, _ := f.Page(0, 1<<20)
	if len(items) == 0 {
		return "", 0, 0, "", d.Fail(RewindCodeMismatch, "The selected message was not found in the active conversation.")
	}
	compactSeq := f.LatestCompactSeq()
	linePrefix := func(id string) string {
		if i := strings.LastIndexByte(id, '#'); i > 0 {
			return id[:i]
		}
		return id
	}
	wantPrefix := linePrefix(targetItemID)

	var groups []codexLineGroup
	byPrefix := map[string]int{}
	for _, it := range items {
		pref := linePrefix(it.ID)
		if idx, ok := byPrefix[pref]; ok {
			groups[idx].items = append(groups[idx].items, it)
			continue
		}
		byPrefix[pref] = len(groups)
		groups = append(groups, codexLineGroup{prefix: pref, firstID: it.ID, seq: it.Seq, items: []proto.Item{it}})
	}

	authoredText := func(list []proto.Item) (string, bool) {
		var parts []string
		hasContent := false
		for _, it := range list {
			if it.Role != "user" || it.Queued || it.Wake || it.From != "" || it.Injected != nil || it.Source != nil {
				return "", false
			}
			switch it.Kind {
			case proto.KindText:
				if prompts.IsSuperviseRound(it.Text) {
					return "", false
				}
				if it.ClientMsgID == "" && prompts.ParseInjected(it.Text) != nil {
					return "", false
				}
				parts = append(parts, it.Text)
				hasContent = true
			case proto.KindImage:
				if it.ToolUseID != "" {
					return "", false
				}
				hasContent = true
			default:
				return "", false
			}
		}
		if !hasContent {
			return "", false
		}
		return strings.Join(parts, "\n"), true
	}
	// codexInputGroup matches every transcript group produced from a Codex UserMessage item (including mid-turn
	// steers, heartbeats, peer relays, wake notices, supervision rounds, and injected prompts) so occurrence and
	// promptsAfter stay aligned with Codex app-server's turn items in SelectCodexRewindTurn / codexRewindTarget.
	codexInputGroup := func(list []proto.Item) (string, bool, bool) {
		hasUserItem := false
		for _, it := range list {
			if it.Role == "user" && (it.Kind == proto.KindText || (it.Kind == proto.KindImage && it.ToolUseID == "")) {
				hasUserItem = true
				break
			}
		}
		var parts []string
		hasContent := false
		matchText := true
		for _, it := range list {
			switch {
			case it.Role == "user" && it.Kind == proto.KindText:
				if it.From != "" || it.Source != nil {
					// Transcript parsing strips peer-relay and heartbeat envelopes that raw Codex turn items retain.
					matchText = false
				}
				parts = append(parts, it.Text)
				hasContent = true
			case it.Role == "user" && it.Kind == proto.KindImage && it.ToolUseID == "":
				hasContent = true
			case it.Role == "system" && it.Kind == proto.KindNotice && (it.Wake || hasUserItem):
				matchText = false
				hasContent = true
			default:
				return "", false, false
			}
		}
		if !hasContent {
			return "", false, false
		}
		return strings.Join(parts, "\n"), matchText, true
	}

	targetIdx, ok := byPrefix[wantPrefix]
	if !ok {
		return "", 0, 0, "", d.Fail(RewindCodeMismatch, "The selected message was not found in the active conversation.")
	}
	if _, authored := authoredText(groups[targetIdx].items); !authored {
		return "", 0, 0, "", d.Fail(RewindCodeUnsupported, "Only your own messages can be edited or rewound.")
	}
	if compactSeq > 0 && groups[targetIdx].seq < compactSeq {
		return "", 0, 0, "", d.Fail(proto.CodeRewindBeforeCompact, "Messages before a context compaction cannot be rewound. You can branch to a new chat from there instead.")
	}

	var inputs []codexInput
	chosenPos := -1
	for i := range groups {
		raw, matchText, isInput := codexInputGroup(groups[i].items)
		if !isInput {
			continue
		}
		if i == targetIdx {
			chosenPos = len(inputs)
		}
		inputs = append(inputs, codexInput{
			prefix:    groups[i].prefix,
			firstID:   groups[i].firstID,
			seq:       groups[i].seq,
			raw:       raw,
			matchText: matchText,
		})
	}
	if chosenPos < 0 {
		return "", 0, 0, "", d.Fail(RewindCodeMismatch, "The selected message was not found in the active conversation.")
	}
	squash := func(s string) string { return strings.Join(strings.Fields(s), "") }
	clean := func(s string) string {
		if stripped := strings.TrimSpace(transcript.StripInjected(s)); stripped != "" {
			return stripped
		}
		return strings.TrimSpace(s)
	}
	targetPrompt := clean(inputs[chosenPos].raw)
	wantSquashed := squash(targetPrompt)
	occ := 0
	for i := len(inputs) - 1; i >= chosenPos; i-- {
		if inputs[i].matchText && squash(clean(inputs[i].raw)) == wantSquashed {
			occ++
		}
	}
	return targetPrompt, occ, len(inputs) - 1 - chosenPos, inputs[chosenPos].firstID, nil
}

// SelectCodexRewindTurn matches a Codex assistant turn while stripping
// injected Persona context blocks that deliver() prepends alongside the user
// message. It returns the turn index and the cleaned prompt.
func SelectCodexRewindTurn(d RewindTargetDeps, turns []CodexRewindTurn, o CodexRewindRequest) (turnIndex int, prompt string, err error) {
	type input struct {
		turn, inTurn int
		raw, clean   string
	}
	var inputs []input
	for ti, turn := range turns {
		if turn.Status() == "inProgress" {
			return 0, "", d.Fail(RewindCodeBusy, "Codex has an unfinished turn.")
		}
		inTurn := 0
		for _, item := range turn.Items() {
			if item.Type() != "userMessage" {
				continue
			}
			var parts []string
			for _, part := range item.Content() {
				if part.Type() == "text" {
					parts = append(parts, part.Text())
				}
			}
			raw := strings.Join(parts, "\n")
			clean := strings.TrimSpace(transcript.StripInjected(raw))
			if clean == "" {
				clean = strings.TrimSpace(raw)
			}
			inputs = append(inputs, input{turn: ti, inTurn: inTurn, raw: raw, clean: clean})
			inTurn++
		}
	}
	squash := func(s string) string { return strings.Join(strings.Fields(s), "") }
	wantRaw := squash(o.Prompt())
	wantClean := squash(transcript.StripInjected(o.Prompt()))
	if wantClean == "" {
		wantClean = wantRaw
	}
	promptsAfter, hasAfter := o.PromptsAfter()
	occurrence := 0
	for i := len(inputs) - 1; i >= 0; i-- {
		p := inputs[i]
		if squash(p.raw) != wantRaw && squash(p.clean) != wantClean && squash(p.clean) != wantRaw {
			continue
		}
		occurrence++
		if occurrence != o.Occurrence() {
			continue
		}
		if hasAfter && len(inputs)-1-i != *promptsAfter {
			break
		}
		if p.inTurn != 0 {
			return 0, "", d.Fail(RewindCodeUnsupported, "Codex can rewind to the first message of a turn. Select that message to rewind this turn.")
		}
		return p.turn, p.clean, nil
	}
	return 0, "", d.Fail(RewindCodeMismatch, "The selected message moved. Reload the conversation before rewinding.")
}
