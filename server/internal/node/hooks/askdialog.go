package hooks

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Replaced reports that hooks of session id wait, and none of them on the question dialog d asks: d was answered and
// another took its place, though the screen d was read from does not show that (#45688). Only a shell command and an
// AskUserQuestion of one question can be compared whole. Of several questions the hook does not say which one the
// terminal is at, so they count as another question, like any other ask (an edit, a plan, an MCP tool): the ask's own
// card takes the answer. False while nothing waits: the node then has the screen alone to go by.
func (a *ActiveAsks) Replaced(id string, d *dialogwire.Dialog) bool {
	if d == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	replaced := false
	for _, w := range a.waiting[id] {
		// An app-server's approval (codex) is on no terminal: it says nothing of the dialog there.
		if w.ctx.Err() != nil || w.ix.Agent == "codex" {
			continue
		}
		if asks(d, w.ix) {
			return false
		}
		replaced = true
	}
	return replaced
}

// asks reports that dialog d asks what ix does.
func asks(d *dialogwire.Dialog, ix proto.Interaction) bool {
	if len(ix.Questions) == 0 {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(ix.ToolInput, &fields)
		return ix.ToolName == "Bash" && d.Command != "" && squash(d.Command) == squash(stringField(fields, "command"))
	}
	q := ix.Questions[0]
	if d.Review { // the page before the answers go in lists the question
		return len(ix.Questions) == 1 && strings.Contains(squash(d.Detail), squash(q.Question))
	}
	return len(ix.Questions) == 1 && asksQuestion(d, q)
}

// asksQuestion reports that d shows q and its choices. A narrow terminal wraps the question onto rows of which d keeps
// the last apart, and an option's label onto its detail.
func asksQuestion(d *dialogwire.Dialog, q proto.Question) bool {
	asked, shown := squash(q.Question), 0
	for _, row := range strings.Split(d.Question+"\n"+d.Detail, "\n") {
		row = squash(row)
		if !strings.Contains(asked, row) {
			return false
		}
		shown += len(row)
	}
	if shown != len(asked) || len(d.Options) < len(q.Options) {
		return false
	}
	for i, o := range q.Options {
		if d.Options[i].Kind != "" || !strings.HasPrefix(squash(d.Options[i].Label+d.Options[i].Detail), squash(o.Label)) {
			return false
		}
	}
	return len(d.Options) == len(q.Options) || d.Options[len(q.Options)].Kind != ""
}

// squash is s without its white space, which wrapping changes.
func squash(s string) string { return strings.Join(strings.Fields(s), "") }
