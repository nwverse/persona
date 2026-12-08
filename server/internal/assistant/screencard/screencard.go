// Package screencard is the dialog on an Agent's terminal as its screen card shows it: read off a session.screen read,
// with the revision the node checks the answer against, the countdown's end by the hub's clock, and, for a command whose
// start is above the read, the card's words for that (#23309). The assistant's root package calls it when it makes a
// screen card (fleet_ix_screen.go).
//
//persona:layer application
package screencard

import (
	"cmp"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Dialog is the dialog on a screen read (text) as its card shows it, nil when there is none. Its revision is nodeRev,
// the node's own (dialog_rev), so a hub and a node of different builds, whose parsing may differ, still agree (#5538);
// a node from before it sends none and checks the old formula (LegacyRev). The countdown's end is dated for the apps to
// count down to (it is not in Rev: the card stays answerable while it runs).
//
// A command whose start is above the read shows only its last rows. Detail then leads with Claude Code's warning, which
// only a command card shows on its own and which matters most here, and says the command is cut right above its rows,
// so the card never passes them for the whole command. Detail is not in Rev.
func Dialog(text, nodeRev string, l i18n.Lang) *screen.Dialog {
	d := screen.ParseDialog(text)
	if d == nil {
		return nil
	}
	d.Rev = cmp.Or(nodeRev, d.LegacyRev)
	if d.DeadlineIn > 0 {
		d.DeadlineAt = time.Now().Add(time.Duration(d.DeadlineIn) * time.Second).UTC().Truncate(time.Second)
	}
	if d.CommandCut {
		d.Detail = strings.TrimLeft(d.Warning+"\n"+i18n.T(l, "assistant-screen_cards.command_cut")+"\n"+d.Detail, "\n")
	}
	return d
}

// Interaction makes a screen card. A dialog revision is part of its identity so
// a new dialog cannot receive an answer chosen on the preceding one.
func Interaction(machine string, sess proto.Session, text string, d *screen.Dialog, now time.Time) proto.Interaction {
	id := "scr_" + machine + "_" + sess.SessionID
	if d != nil {
		id += "_" + d.Rev
	}
	return proto.Interaction{
		ID: id, MachineID: machine, SessionID: sess.SessionID, SessionTitle: sess.Title, Cwd: sess.Cwd, Kind: proto.IxScreen,
		CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour), Screen: Trim(text), Dialog: d, Secret: screen.SecretPrompt(text),
		TerminalOnly: sess.Agent == "codex" && screen.CodexHooksReview(text),
	}
}

// NativePermission identifies the shared app-server's permission cards. Other
// Codex interactions, including rollout questions, have their own pickup rules.
func NativePermission(ix proto.Interaction) bool {
	return ix.Agent == "codex" && ix.Kind == proto.IxPermission && strings.HasPrefix(ix.ID, "codex-") &&
		ix.ToolName != "request_user_input" && !strings.HasPrefix(ix.ToolName, "mcp__")
}

// CoversApproval reports whether an app-server permission and the captured
// command confirmation belong to the same pane. Follow Codex's runtime ancestry
// only while the child has no pane of its own.
func CoversApproval(native, captured proto.Interaction, approval *screen.CodexApprovalDialog, rows map[string]*proto.Session) bool {
	if native.MachineID != captured.MachineID || native.ToolName != "Bash" || approval == nil ||
		approval.Command == "" || strings.TrimSpace(approval.Command) != strings.TrimSpace(native.Summary) {
		return false
	}
	if native.SessionID == captured.SessionID {
		return true
	}
	terminal := rows[captured.SessionID]
	if terminal == nil || terminal.Agent != "codex" || terminal.PaneID == "" {
		return false
	}
	seen := map[string]bool{}
	for id := native.SessionID; id != "" && !seen[id]; {
		if id == terminal.SessionID {
			return true
		}
		row := rows[id]
		if row == nil || row.Agent != "codex" || row.ParentMachineID() != "" && row.ParentMachineID() != native.MachineID {
			return false
		}
		if row.PaneID != "" {
			return row.PaneID == terminal.PaneID
		}
		seen[id] = true
		id = row.ParentSessionID
		if rows[id] == nil && row.RootSessionID == terminal.SessionID {
			return true
		}
	}
	return false
}

// SessionIndex indexes one machine's snapshot for pane ownership checks.
func SessionIndex(list []proto.Session) map[string]*proto.Session {
	rows := make(map[string]*proto.Session, len(list))
	for i := range list {
		rows[list[i].SessionID] = &list[i]
	}
	return rows
}

// Answer turns an answer to a screen card into session.keys parameters. With a dialog the node checks its
// revision before pressing anything; an option's keys come from the node's fresh reading of the screen, and the
// ones worked out here are for nodes that predate that.
func Answer(session string, d *screen.Dialog, r proto.Resolution) (map[string]any, error) {
	params := map[string]any{"session_id": session, "keys": r.Keys, "text": r.Text, "pre_keys": r.PreKeys}
	if d == nil {
		return params, nil
	}
	params["rev"] = d.Rev
	if picked := d.Option(r.Option); d.Multi && !(len(r.Options) == 0 && picked != nil && picked.Kind == screen.KindChat) {
		// Checked and sent by the node one key at a time (node/dialogmulti.go); "Chat about this" is pressed as it is.
		// An app from before multi-select cards names one option: that one alone (the free-text field: the text alone).
		options := r.Options
		if len(options) == 0 && r.Option != "" {
			if o := d.Option(r.Option); o != nil && o.Kind == "" {
				options = []string{o.Key}
			}
		}
		for _, k := range options {
			if o := d.Option(k); o == nil || o.Kind != "" {
				return nil, fmt.Errorf("the dialog has no option %q to check", k)
			}
		}
		if len(options) == 0 && strings.TrimSpace(r.Text) == "" {
			return nil, i18n.Err("hub-hub.pick_or_answer")
		}
		return map[string]any{"session_id": session, "rev": d.Rev, "multi": true, "options": options, "free_text": r.Text}, nil
	}
	if r.Option == "" {
		return params, nil
	}
	o := d.Option(r.Option)
	if o == nil {
		return nil, fmt.Errorf("the dialog has no option %q", r.Option)
	}
	params["option"] = o.Key
	if o.Kind == screen.KindTypeSomething {
		params["pre_keys"], params["keys"] = o.Keys, []string{"enter"}
	} else {
		params["keys"], params["text"], params["pre_keys"] = o.Keys, "", nil
	}
	return params, nil
}

func Trim(text string) string {
	lines := strings.Split(strings.TrimRight(text, "\n "), "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	return strings.Join(lines, "\n")
}

// CleanTitle is ix with its conversation's title as the apps, pushes and channels show it: a node may name it by a
// first message that starts with injected blocks (an older one clipped inside one). Nothing left: the project.
func CleanTitle(ix proto.Interaction) proto.Interaction {
	if ix.SessionTitle == "" {
		return ix
	}
	if ix.SessionTitle = transcript.Title(ix.SessionTitle); ix.SessionTitle == "" && ix.Cwd != "" {
		ix.SessionTitle = path.Base(ix.Cwd)
	}
	return ix
}
