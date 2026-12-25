package filetransfer

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices/codehandoff"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

// CodeHandoffTool is the tool behind code handoffs (docs/server/code-handoff.md): what file_transfer is to files, for
// one commit of a repository, with a grant, a way back and a deletion.
const CodeHandoffTool = "code_handoff"

// HandoffHost is what the tool asks of the assistant.
type HandoffHost interface {
	On() bool
	Physical() Physical
	Service() *codehandoff.Service
	Trust(ctx context.Context, machine string) error
	// ReadOnly reports whether the caller itself may only read, so it cannot let another computer change anything.
	ReadOnly(ctx context.Context, c devicewire.CodeHandoffCaller) bool
	// Todo is the open to-do the handoff belongs to: the caller's own, or the one an assistant conversation names.
	Todo(ctx context.Context, c devicewire.CodeHandoffCaller, asked string) (wireids.TodoID, error)
	// Confirm asks the owner; nil only when the owner allowed it.
	Confirm(ctx context.Context, c devicewire.CodeHandoffCaller, v devicewire.CodeHandoffView, args json.RawMessage) error
}

// passesOn are the tools that hand work or files to someone else.
var passesOn = []string{"task_spawn", "task_plan", "leader_task_plan", "task_dispatch", "dispatch_start", "agent_start", "agent_send", "agent_send_advanced", "agent_switch", "agent_transfer", "task_external_run",
	"a2a_send", "file_transfer", "web_publish", assistantwire.ArtifactToolName}

// HandoffRefuses is why a session that works in a handed-off copy may not call tool; "" when it may. The node holds
// the same line where sessions start; here it covers what never starts one there.
func HandoffRefuses(ctx context.Context, s *codehandoff.Service, machine, cwd, tool string) string {
	if !slices.Contains(passesOn, tool) {
		return ""
	}
	v, ok, err := s.Holding(ctx, machine, cwd)
	switch {
	case err != nil:
		return "Persona cannot tell what this Agent's code handoff allows just now, so nothing was passed on; try again in a moment"
	case !ok || v.Delegate && !slices.Contains([]string{"file_transfer", "web_publish", assistantwire.ArtifactToolName}, tool):
		return ""
	}
	return "this Agent works in the code handoff " + string(v.ID) + ", which may not be passed on: do the work here, then return it with code_handoff"
}

type handoffArgs struct {
	Action      string   `json:"action"`
	ID          string   `json:"id"`
	Machine     string   `json:"machine"`
	From        string   `json:"from"`
	Repository  string   `json:"repository"`
	Commit      string   `json:"commit"`
	Folders     []string `json:"folders"`
	Exclude     []string `json:"exclude"`
	Access      string   `json:"access"`
	Delegate    bool     `json:"delegate"`
	Hours       float64  `json:"hours"`
	MaxMB       int64    `json:"max_mb"`
	TodoID      string   `json:"todo_id"`
	DropIgnored bool     `json:"drop_ignored"`
}

// ExecuteHandoff runs one code_handoff call.
func ExecuteHandoff(ctx context.Context, h HandoffHost, c devicewire.CodeHandoffCaller, args json.RawMessage) (string, error) {
	var a handoffArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %v", err)
	}
	svc := h.Service()
	if svc == nil || h.Physical() == nil {
		return "", errors.New("this Persona cannot reach the computers' connections, so it has no code handoffs")
	}
	if a.Action != "send" && a.Action != "list" && a.ID == "" {
		return "", errors.New("id is required: the handoff's, as send or list gave it")
	}
	switch a.Action {
	case "send":
		return sendHandoff(ctx, h, c, a, args)
	case "list":
		return listHandoffs(ctx, svc, c)
	case "return":
		v, err := svc.Return(ctx, a.ID, c, a.DropIgnored)
		return told(v, err)
	case "revoke":
		v, err := svc.Revoke(ctx, a.ID, c)
		return told(v, err)
	}
	return "", errors.New(`action must be "send", "list", "return" or "revoke"`)
}

func sendHandoff(ctx context.Context, h HandoffHost, c devicewire.CodeHandoffCaller, a handoffArgs, args json.RawMessage) (string, error) {
	if !h.On() {
		return "", errors.New("code handoffs are off on this Persona (agents.code_handoff.enabled in manager.json); nothing was sent")
	}
	phys := h.Physical()
	from := string(c.Machine)
	if a.From != "" {
		if !c.Assistant {
			return "", errors.New("an Agent sends from its own computer: leave from out; nothing was sent")
		}
		id, _, ok := Target(phys, phys.List(), a.From)
		if !ok {
			return "", fmt.Errorf("there is no computer %q; nothing was sent", a.From)
		}
		from = id
	}
	from = phys.Canonical(from)
	to, _, ok := Target(phys, phys.List(), a.Machine)
	if !ok {
		return "", fmt.Errorf("there is no computer %q; nothing was sent", a.Machine)
	}
	repository := strings.TrimSpace(a.Repository)
	if repository == "" {
		repository = c.Cwd
	}
	allowed := func() error {
		for _, m := range []string{from, to} {
			if h.Trust(ctx, m) != nil {
				return fmt.Errorf("%s is not confirmed in Persona yet; nothing was sent", MachineName(phys, m))
			}
		}
		if a.Access == "edit" && h.ReadOnly(ctx, c) {
			return errors.New("this Agent may only read, so it cannot let another computer change the files; nothing was sent")
		}
		if !h.On() {
			return errors.New("code handoffs were turned off; nothing was sent")
		}
		return nil
	}
	if err := allowed(); err != nil {
		return "", err
	}
	if a.Hours < 0 || a.Hours > 24*365 || a.MaxMB < 0 || a.MaxMB > 1<<20 {
		return "", errors.New("hours and max_mb must be positive and within the limits; nothing was sent")
	}
	todo, err := h.Todo(ctx, c, a.TodoID)
	if err != nil {
		return "", err
	}
	v, err := h.Service().Send(ctx, devicewire.CodeHandoffSend{Caller: c, TodoID: todo, Source: wireids.MachineID(from), Target: wireids.MachineID(to),
		Repository: repository, Commit: a.Commit, Dirs: a.Folders, Exclude: a.Exclude, Access: cmp.Or(a.Access, "read"), Delegate: a.Delegate,
		Life: time.Duration(a.Hours * float64(time.Hour)), MaxBytes: a.MaxMB << 20,
		Confirm: func(v devicewire.CodeHandoffView) error { return h.Confirm(ctx, c, v, args) }, Allowed: allowed})
	return told(v, err)
}

// told is a step's answer for the model. A handoff a computer has not confirmed is said to be open, with what it waits
// for, and never as done.
func told(v devicewire.CodeHandoffView, err error) (string, error) {
	if v.ID == "" || err != nil && v.Phase != devicewire.CodeHandoffPreparing && v.Phase != devicewire.CodeHandoffReturning &&
		v.Phase != devicewire.CodeHandoffClosing && v.Phase != devicewire.CodeHandoffDeleting {
		if err != nil && v.ID != "" {
			err = fmt.Errorf("%w (%s)", err, describe(v))
		}
		return "", err
	}
	text := describe(v)
	if err != nil {
		text += " It is not finished: " + err.Error() + ". Persona goes on by itself when the computers answer; do not start it again."
	}
	return text, nil
}

func describe(v devicewire.CodeHandoffView) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Code handoff %s, %s at %.12s from %s to %s: ", v.ID, v.Repository, v.Commit, v.Source.Name, v.Target.Name)
	switch v.Phase {
	case devicewire.CodeHandoffPreparing:
		b.WriteString("on its way.")
	case devicewire.CodeHandoffSent:
		fmt.Fprintf(&b, "open (%s) until %s. The copy is %s on %s: %d files, no history and no remote. Start the Agent there on that computer in that folder", v.Access,
			v.ExpiresAt.UTC().Format(time.RFC3339), v.Path, v.Target.ID, v.Files)
		if v.Access == "edit" {
			b.WriteString(" (permission mode default, acceptEdits or plan); its changes come back with action return.")
		} else {
			b.WriteString(", read-only.")
		}
		if v.Omitted > 0 {
			fmt.Fprintf(&b, " %d files were left out (hooks, tool settings or excluded).", v.Omitted)
		}
	case devicewire.CodeHandoffReturning:
		b.WriteString("its changes are on their way back.")
	case devicewire.CodeHandoffClosing:
		fmt.Fprintf(&b, "%s, but %s has not confirmed yet that the copy is closed.", cmp.Or(string(v.Reason), "ended"), v.Target.Name)
	case devicewire.CodeHandoffClosed:
		fmt.Fprintf(&b, "%s; the copy is closed and kept, because it holds changes that were not taken back.", cmp.Or(string(v.Reason), "ended"))
	case devicewire.CodeHandoffDeleting:
		b.WriteString("its copy is still to be deleted; that is not confirmed yet.")
	case devicewire.CodeHandoffDeleted:
		b.WriteString("the copy and the packages are deleted.")
	case devicewire.CodeHandoffFailed:
		b.WriteString("it was never opened there, and what had arrived is deleted.")
	default:
		fmt.Fprintf(&b, "%s.", v.Phase)
	}
	if r := v.Returned; r != nil {
		if r.Branch == "" {
			b.WriteString(" Nothing had changed.")
		} else {
			fmt.Fprintf(&b, " %d changed files are stored on the branch %s in the repository on %s; nothing was pushed or merged.", r.Changed, r.Branch, v.Source.Name)
		}
		if r.BaseMoved {
			b.WriteString(" The repository has moved on since, so the branch stands on an older commit.")
		}
	}
	return b.String()
}

func listHandoffs(ctx context.Context, svc *codehandoff.Service, c devicewire.CodeHandoffCaller) (string, error) {
	all, err := svc.ListFor(ctx, c)
	if err != nil {
		return "", err
	}
	if len(all) == 0 {
		return "There is no code handoff.", nil
	}
	lines := make([]string, 0, len(all))
	for _, v := range all {
		lines = append(lines, "- "+describe(v))
	}
	return strings.Join(lines, "\n"), nil
}

// HandoffCard is what the owner reads before a repository's files go to a computer.
func HandoffCard(l i18n.Lang, v devicewire.CodeHandoffView, loc *time.Location) string {
	access := i18n.T(l, "assistant-code_handoff.access_"+v.Access)
	if v.Delegate {
		access += i18n.T(l, "assistant-code_handoff.delegate")
	} else {
		access += i18n.T(l, "assistant-code_handoff.no_delegate")
	}
	dirs := i18n.T(l, "assistant-code_handoff.whole")
	if len(v.Dirs) != 1 || v.Dirs[0] != "." {
		dirs = quoted(v.Dirs)
	}
	if v.Omitted > 0 {
		dirs += i18n.T(l, "assistant-code_handoff.omitted", i18n.Args{"count": v.Omitted})
	}
	if len(v.Exclude) > 0 {
		dirs += i18n.T(l, "assistant-code_handoff.excluded", i18n.Args{"names": quoted(v.Exclude)})
	}
	remote := cmp.Or(v.Remote, i18n.T(l, "assistant-code_handoff.no_remote"))
	return i18n.T(l, "assistant-code_handoff.card", i18n.Args{"repository": strconv.Quote(v.Repository), "remote": remote, "commit": fmt.Sprintf("%.12s", v.Commit), "source": v.Source.Name,
		"target": v.Target.Name, "folders": dirs, "files": v.Files, "size": ByteSize(v.Bytes), "access": access, "until": v.ExpiresAt.In(loc).Format("2006-01-02 15:04")})
}

// quoted names cannot pass for the card's own words, nor turn its direction.
func quoted(names []string) string {
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = strconv.QuoteToGraphic(name)
	}
	return strings.Join(out, ", ")
}
