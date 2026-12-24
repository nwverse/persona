package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/attachments"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/filetransfer"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devices/codehandoff"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// file_transfer (#14683, docs/protocol/file-transfer.md "Agents and the assistant"): an Agent or an assistant
// conversation copies a file or a folder between its own computer and another of the user's, in one call.
// One end is always the caller's physical computer; core validation and formatting live in assistant/filetransfer.

const fileTransferTool = "file_transfer"

func (s *Service) fileTransferTools(ctx context.Context) []proto.Tool {
	if s.logicalHistory().PhysicalDevices() == nil {
		return nil
	}
	var names []string
	if s.hello(ctx).Agents.FileTransfer.On() {
		names = append(names, fileTransferTool)
	}
	if s.hello(ctx).Agents.CodeHandoff.Enabled {
		names = append(names, filetransfer.CodeHandoffTool)
	}
	return toolsNamed(names)
}

// codeHandoffCall runs code_handoff (docs/server/code-handoff.md) and holds an Agent that works in a handed-off copy
// to its grant: handled is false for any other call.
func (s *Service) codeHandoffCall(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool) (res proto.ToolResult, handled bool) {
	h := codeHandoffHost{s}
	svc := h.Service()
	if svc == nil {
		return res, false
	}
	at := h.Physical().Canonical(s.fileTransferCallerMachine(ctx, machine, session, assistant))
	c := devicewire.CodeHandoffCaller{Machine: wireids.MachineID(at), Session: wireids.SessionID(session), Assistant: assistant}
	if row, ok := s.session(ctx, machine, session); ok {
		c.Cwd = row.Cwd
	}
	if !assistant {
		if why := filetransfer.HandoffRefuses(ctx, svc, at, c.Cwd, name); why != "" {
			return proto.TextResult(why, true), true
		}
	}
	if name != filetransfer.CodeHandoffTool {
		return res, false
	}
	if session == "" {
		return proto.TextResult("Persona cannot tell which Agent is calling; nothing was done", true), true
	}
	text, err := filetransfer.ExecuteHandoff(ctx, h, c, args)
	if err != nil {
		return proto.TextResult(err.Error(), true), true
	}
	return proto.TextResult(text, false), true
}

type codeHandoffHost struct{ s *Service }

func (h codeHandoffHost) On() bool {
	return h.s.hello(context.Background()).Agents.CodeHandoff.Enabled
}

func (h codeHandoffHost) Physical() filetransfer.Physical {
	if d := h.s.logicalHistory().PhysicalDevices(); d != nil {
		return d
	}
	return nil
}

func (h codeHandoffHost) Service() *codehandoff.Service {
	if d, ok := h.s.logicalHistory().PhysicalDevices().(interface{ CodeHandoffs() *codehandoff.Service }); ok {
		return d.CodeHandoffs()
	}
	return nil
}

func (h codeHandoffHost) Trust(ctx context.Context, machine string) error {
	return h.s.machineTrust(ctx, machine)
}

func (h codeHandoffHost) ReadOnly(ctx context.Context, c devicewire.CodeHandoffCaller) bool {
	level, _ := h.s.callerCapabilityCeiling(ctx, string(c.Machine), string(c.Session), c.Assistant)
	return dispatchcap.PlanCeilingRank(level) == 0
}

func (h codeHandoffHost) Todo(ctx context.Context, c devicewire.CodeHandoffCaller, asked string) (wireids.TodoID, error) {
	if !c.Assistant {
		t, ok := h.s.taskOf(ctx, h.s.canonical(string(c.Machine)), string(c.Session))
		if !ok || asked != "" && asked != t.ID {
			return "", errors.New("a code handoff belongs to a to-do, and this Agent works on none (or not on that one); nothing was sent")
		}
		return wireids.TodoID(t.ID), nil
	}
	t, ok, err := h.s.todo(ctx, asked)
	if err != nil {
		return "", err
	}
	if !ok || t.DoneAt != nil || t.Cancelled() {
		return "", errors.New("todo_id must name an open to-do the work belongs to; nothing was sent")
	}
	return wireids.TodoID(t.ID), nil
}

// Confirm asks the owner on a card no rule, standing yes or other Agent can answer.
func (h codeHandoffHost) Confirm(ctx context.Context, c devicewire.CodeHandoffCaller, v devicewire.CodeHandoffView, args json.RawMessage) error {
	now := time.Now().UTC()
	ix := proto.Interaction{ID: "ix_" + randomHex(6), MachineID: string(c.Machine), SessionID: string(c.Session), Kind: proto.IxPermission,
		ToolName: filetransfer.CodeHandoffTool, Summary: filetransfer.HandoffCard(h.s.lang(ctx), v, h.s.location(ctx)), ToolInput: args,
		SessionTitle: "Persona", Cwd: c.Cwd, OwnerProposal: true, OutwardWrite: true, DecisionClass: proto.DecisionOutward,
		CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute)}
	r, err := h.s.ask(ctx, ix)
	if err != nil {
		return err
	}
	if !validInternalAnswer(ix, r) {
		return errors.New(outboundNotDone(r.Outcome(), "The user did not allow the code handoff: nothing was sent.", "nothing was sent"))
	}
	return nil
}

func (s *Service) fileTransferToolCall(ctx context.Context, machine, session string, args json.RawMessage, assistant bool) proto.ToolResult {
	text, err := s.fileTransfer(ctx, machine, session, args, assistant)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	return proto.TextResult(text, false)
}

// fileTransferCallerMachine returns the physical computer running this turn so logical conversations whose
// public root moved or was removed still transfer from/to their active physical host.
func (s *Service) fileTransferCallerMachine(ctx context.Context, machine, session string, assistant bool) string {
	if caller, ok := ctx.Value(logicalhistory.LogicalAuthenticatedKey{}).(logicalhistory.LogicalAuthenticated); ok &&
		caller.Machine == machine && caller.Session == session && caller.Current() && caller.PhysicalMachine != "" {
		return caller.PhysicalMachine
	}
	if assistant && machine != "" && session != "" {
		if exec := s.logicalExecutionMachine(ctx, machine, session); exec != "" {
			return exec
		}
	}
	return machine
}

func (s *Service) fileTransfer(ctx context.Context, machine, session string, args json.RawMessage, assistant bool) (string, error) {
	var phys filetransfer.Physical
	if d := s.logicalHistory().PhysicalDevices(); d != nil {
		phys = d
	}
	raw := s.devices(ctx)
	catalog := make([]devices.Summary, len(raw))
	for i, m := range raw {
		catalog[i] = devices.Summary{ID: m.ID, Name: m.Name, SSHHost: m.SSHHost, Home: m.Home, Online: m.Online}
	}
	return filetransfer.Execute(ctx, s.hello(ctx).Agents.FileTransfer.On(), phys, catalog,
		s.fileTransferCallerMachine(ctx, machine, session, assistant), session, assistant, args, s.sameMachine, s.machineTrust)
}

// attachments is how the pictures and files the user gave the assistant reach an agent on another of the user's
// computers (#2437, internal/assistant/attachments). It holds no state, so the root makes one on each use; the
// forwarders below keep the callers in tools.go, tasks_plan.go, tasks_placement.go, task_files.go and
// visual_evidence.go unchanged.
func (s *Service) attachments() *attachments.Component { return attachments.New(attachmentsHost{s, s}) }

// attachmentsHost is the attachments' Host: the Service it forwards to, held in a field so that the compiler writes
// the adapter no wrapper for each of the Service's methods.
type attachmentsHost struct {
	platform.Base
	s *Service
}

var _ attachments.Host = attachmentsHost{}

func (h attachmentsHost) Machine(id string) (home, dataDir string, ok bool) {
	m, ok := h.s.fleetMachine(id)
	return m.Home, m.DataDir, ok
}

func (h attachmentsHost) SameMachine(a string, b string) bool { return h.s.sameMachine(a, b) }

func (h attachmentsHost) UploadBytesInto(ctx context.Context, machine string, name string, data []byte, dest string) (string, error) {
	return h.s.uploadBytesInto(ctx, machine, name, data, dest)
}

// handedAttachments are the attachments as they reach the agent's computer: attachments.Handed, with the root's
// said and text.
type handedAttachments attachments.Handed

func (h handedAttachments) said() string { return attachments.Handed(h).Said() }

func (h handedAttachments) text() string { return attachments.Handed(h).Text() }

func cleanAttachments(in []string) ([]string, error) { return attachments.Clean(in) }

func withAttachments(text string, h handedAttachments) string {
	return attachments.With(text, attachments.Handed(h))
}

func sanitizeAttachmentName(raw string) string { return attachments.SanitizeName(raw) }

func (s *Service) checkAttachments(ctx context.Context, from, self string, paths []string) ([]string, error) {
	return s.attachments().Check(ctx, from, self, paths)
}

func (s *Service) mentionedAttachments(ctx context.Context, from, self, text string, named []string) []string {
	return s.attachments().Mentioned(ctx, from, self, text, named)
}

func (s *Service) handAttachments(ctx context.Context, from, to string, named, mentioned []string) handedAttachments {
	return handedAttachments(s.attachments().Hand(ctx, from, to, named, mentioned))
}

func (s *Service) readAttachment(ctx context.Context, machine, p string) (name, mime string, data []byte, err error) {
	return s.attachments().Read(ctx, machine, p)
}
