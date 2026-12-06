package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// file_transfer (#14683, docs/protocol/file-transfer.md "Agents and the assistant"): an Agent or an assistant
// conversation copies a file or a folder between its own computer and another of the user's, in one call, instead of
// ssh / scp (the computers often cannot reach each other) or a chat upload. One end is always the caller's computer.
// The devices move the bytes node to node (devices/agent_transfer.go); this side decides who may and to where: only
// the user's confirmed computers, both online. Guests, meeting turns, Inbox-model turns and scheduled routines do not
// get the tool (their allowlists do not name it). manager.json agents.file_transfer.enabled false turns it off.

const fileTransferTool = "file_transfer"

// fileTransferWait bounds one call: the largest transfer over a slow link, with the folder packed and unpacked.
const fileTransferWait = 90 * time.Minute

// fileTransferTools is the tool while it is on and the manager has the computers' connections, none otherwise.
func (s *Service) fileTransferTools(ctx context.Context) []proto.Tool {
	if s.physicalDevices() == nil || !s.hello(ctx).Agents.FileTransfer.On() {
		return nil
	}
	return toolsNamed([]string{fileTransferTool})
}

// fileTransferPath: p names a path on a computer as the tool takes it, absolute or in the home (~/).
func fileTransferPath(p string) bool {
	return p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "/") || filepath.VolumeName(p) != "" || isWindowsAbs(p)
}

// isWindowsAbs: C:\… or C:/…, a Windows computer's absolute path, whatever system the manager runs on.
func isWindowsAbs(p string) bool {
	return len(p) >= 3 && (p[0] >= 'A' && p[0] <= 'Z' || p[0] >= 'a' && p[0] <= 'z') && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

// fileTransferToolCall runs file_transfer for the conversation or Agent session on machine.
func (s *Service) fileTransferToolCall(ctx context.Context, machine, session string, args json.RawMessage, assistant bool) proto.ToolResult {
	text, err := s.fileTransfer(ctx, machine, session, args, assistant)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	return proto.TextResult(text, false)
}

// fileTransferCallerMachine returns the physical computer running this turn. A logical conversation keeps its public
// root machine even after moving to another computer or after the root machine is removed, whereas file_transfer moves
// bytes between the running node and another physical computer.
func (s *Service) fileTransferCallerMachine(ctx context.Context, machine, session string, assistant bool) string {
	if caller, ok := ctx.Value(logicalAuthenticatedKey{}).(logicalAuthenticated); ok &&
		caller.Machine == machine && caller.Session == session && caller.current() && caller.PhysicalMachine != "" {
		return caller.PhysicalMachine
	}
	if assistant && machine != "" && session != "" {
		if exec := s.logicalExecutionMachine(ctx, machine, session); exec != "" {
			return exec
		}
	}
	return machine
}

// fileTransferTarget resolves query (an id, name, or ssh alias) to a physical computer known to phys, ignoring
// projected logical roots that share a display name or outlive a removed physical machine.
func (s *Service) fileTransferTarget(ctx context.Context, phys Devices, query string) (id, name string, ok bool) {
	raw := s.devices(ctx)
	physical := make([]Device, 0, len(raw))
	for _, m := range raw {
		if phys.Has(m.ID) {
			physical = append(physical, m)
		}
	}
	if other, ok := machineNamed(physical, query); ok {
		otherID := phys.Canonical(other.ID)
		return otherID, cmp.Or(other.Name, fileTransferMachineName(phys, otherID)), true
	}
	if phys.Has(query) {
		otherID := phys.Canonical(query)
		return otherID, fileTransferMachineName(phys, otherID), true
	}
	for _, d := range phys.List() {
		if d.ID == query || strings.EqualFold(d.Name, query) {
			otherID := phys.Canonical(d.ID)
			return otherID, cmp.Or(d.Name, otherID), true
		}
	}
	return "", "", false
}

// fileTransferMachineName is a physical computer's display name, falling back to its id.
func fileTransferMachineName(phys Devices, id string) string {
	if phys != nil && id != "" {
		if d, ok := phys.Summary(id); ok && d.Name != "" {
			return d.Name
		}
	}
	return id
}

func (s *Service) fileTransfer(ctx context.Context, machine, session string, args json.RawMessage, assistant bool) (string, error) {
	if !s.hello(ctx).Agents.FileTransfer.On() {
		return "", errors.New("moving files between computers is switched off (agents.file_transfer.enabled in manager.json); nothing was copied")
	}
	phys := s.physicalDevices()
	if phys == nil {
		return "", errors.New("this Persona cannot reach the computers' connections, so files cannot be moved between them; nothing was copied")
	}
	var a struct {
		Direction string `json:"direction"`
		Machine   string `json:"machine"`
		Path      string `json:"path"`
		Dest      string `json:"dest"`
		Overwrite bool   `json:"overwrite"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &a); err != nil {
			return "", fmt.Errorf("arguments: %v", err)
		}
	}
	a.Direction, a.Machine, a.Path, a.Dest = strings.TrimSpace(a.Direction), strings.TrimSpace(a.Machine), strings.TrimSpace(a.Path), strings.TrimSpace(a.Dest)
	here := phys.Canonical(s.fileTransferCallerMachine(ctx, machine, session, assistant))
	switch a.Direction {
	case "list":
		return s.fileTransferList(ctx, phys, here), nil
	case "send", "fetch":
	default:
		return "", errors.New(`direction must be "send", "fetch" or "list"; nothing was copied`)
	}
	switch {
	case a.Machine == "":
		return "", fmt.Errorf("machine is required (the other computer; %s); nothing was copied", s.fileTransferNames(ctx, phys, here))
	case a.Path == "":
		return "", errors.New("path is required: the file or folder to copy; nothing was copied")
	case !fileTransferPath(a.Path):
		return "", fmt.Errorf("path %q must be absolute or start with ~/ (the home of the computer it is on); nothing was copied", a.Path)
	case a.Dest != "" && !fileTransferPath(a.Dest):
		return "", fmt.Errorf("dest %q must be absolute or start with ~/ (the home of the receiving computer); nothing was copied", a.Dest)
	}
	otherID, name, ok := s.fileTransferTarget(ctx, phys, a.Machine)
	if !ok {
		return "", fmt.Errorf("there is no computer %q (%s); nothing was copied", a.Machine, s.fileTransferNames(ctx, phys, here))
	}
	switch {
	case otherID == here || s.sameMachine(otherID, here):
		return "", errors.New("that is the computer you run on: copy files there with your own tools (cp, mv); nothing was copied")
	case s.machineTrust(ctx, otherID) != nil:
		return "", fmt.Errorf("%s is not confirmed in Persona yet: files are not moved to or from it until the user confirms it; nothing was copied", name)
	}
	t := devices.AgentTransfer{From: here, To: otherID, Path: a.Path, Dest: a.Dest, Overwrite: a.Overwrite,
		CallerMachine: here, CallerSession: session, Assistant: assistant, Direction: a.Direction}
	if a.Direction == "fetch" {
		t.From, t.To = otherID, here
	}
	cctx, cancel := context.WithTimeout(ctx, fileTransferWait)
	defer cancel()
	res, err := phys.AgentTransfer(cctx, t)
	if err != nil {
		return "", fmt.Errorf("%w; nothing was copied", err)
	}
	return fileTransferDone(phys, t, res), nil
}

// fileTransferDone words a done transfer for the model.
func fileTransferDone(phys Devices, t devices.AgentTransfer, res devices.AgentTransferResult) string {
	from, to := fileTransferMachineName(phys, t.From), fileTransferMachineName(phys, t.To)
	var b strings.Builder
	if res.Kind == proto.FilePackDir {
		fmt.Fprintf(&b, "Copied the folder %s (%d files, %s) from %s:%s to %s:%s.", res.Name, res.Files, byteSize(res.Bytes),
			from, res.Source, to, res.ResultPath)
		if res.Skipped > 0 {
			fmt.Fprintf(&b, " Left out %d entries (credentials by their name, links, special or unreadable files)", res.Skipped)
			if len(res.SkippedNames) > 0 {
				fmt.Fprintf(&b, ", among them: %s", strings.Join(res.SkippedNames, ", "))
			}
			b.WriteString(".")
		}
		fmt.Fprintf(&b, " It went as a %s zip with SHA-256 %s, checked on %s before it was unpacked.", byteSize(res.Size), res.SHA256, to)
	} else {
		fmt.Fprintf(&b, "Copied %s (%s) from %s:%s to %s:%s. SHA-256 %s, checked on %s before the file got its name.",
			res.Name, byteSize(res.Size), from, res.Source, to, res.ResultPath, res.SHA256, to)
	}
	return b.String()
}

// byteSize is n bytes for a person: 512 B, 3.4 KB, 12.0 MB, 1.5 GB.
func byteSize(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	case n < 1<<30:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
}

// fileTransferComputer is one computer as list shows it.
type fileTransferComputer struct {
	ID, Name, Home, State string
}

// fileTransferComputers are the computers file_transfer can reach from here: the user's confirmed physical computers
// other than here, online or not.
func (s *Service) fileTransferComputers(ctx context.Context, phys Devices, here string) []fileTransferComputer {
	var out []fileTransferComputer
	for _, d := range phys.List() {
		id := phys.Canonical(d.ID)
		if id == here || s.sameMachine(id, here) || s.machineTrust(ctx, id) != nil {
			continue
		}
		state := "offline"
		if d.Online {
			state = "online"
		}
		out = append(out, fileTransferComputer{ID: id, Name: cmp.Or(d.Name, id), Home: d.Home, State: state})
	}
	slices.SortFunc(out, func(a, b fileTransferComputer) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// fileTransferList answers direction list.
func (s *Service) fileTransferList(ctx context.Context, phys Devices, here string) string {
	list := s.fileTransferComputers(ctx, phys, here)
	if len(list) == 0 {
		return "There is no other computer of the user's to copy files to or from (computers not yet confirmed are left out)."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You are on %s. The other computers (id, name, state, home):", fileTransferMachineName(phys, here))
	for _, c := range list {
		fmt.Fprintf(&b, "\n- %s, %s, %s, %s", c.ID, c.Name, c.State, cmp.Or(c.Home, "home unknown"))
	}
	b.WriteString("\nOnly an online computer can send or receive.")
	return b.String()
}

// fileTransferNames lists the computers for an error: "computers: a (online), b (offline)".
func (s *Service) fileTransferNames(ctx context.Context, phys Devices, here string) string {
	list := s.fileTransferComputers(ctx, phys, here)
	if len(list) == 0 {
		return "there is no other computer to use"
	}
	names := make([]string, 0, len(list))
	for _, c := range list {
		names = append(names, fmt.Sprintf("%s (%s)", c.ID, c.State))
	}
	return "computers: " + strings.Join(names, ", ")
}
