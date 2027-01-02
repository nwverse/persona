package node

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Side chats (#19005; docs/protocol/protocol.md "Side chats"): a question asked beside an Agent session without
// mutating it. The side links to its source (record.View.SideOf -> parent_agent_id) so managers fold it as "side".
// Uses a native fork when available and not mid-turn; otherwise starts a new session with a read-only handoff record.

const (
	sideTextCap    = 32000 // bounds the question, in runes
	sideItemsLimit = 400   // latest items read when handoff readers do not know the session
)

// sideResult is what session.fork with side answers: the side's id, and when the question could not be delivered
// after the side was made (a fork whose first message failed), why; the side is listed and folded either way.
type sideResult struct {
	SessionID string `json:"session_id"`
	SendError string `json:"send_error,omitempty"`
}

// side opens a side chat of session parentID with the question text and optional images and returns it. lang is the
// owner's interface language (the note's title only); clientMsgID is the question's, for the send's echo.
func (n *Node) side(ctx context.Context, parentID, text, lang, clientMsgID string, images []proto.Image) (sideResult, error) {
	text = strings.TrimSpace(text)
	if text == "" && len(images) == 0 {
		return sideResult{}, sessionexec.Refusal("side_text_required", "Write the question or attach an image for the side chat", nil)
	}
	if utf8.RuneCountInString(text) > sideTextCap {
		return sideResult{}, sessionexec.Refusal("side_text_too_long", "The question is too long for a side chat", nil)
	}
	if err := n.awaitStateLoaded(ctx); err != nil {
		return sideResult{}, err
	}
	parent, ok := n.sideParent(ctx, parentID)
	if !ok {
		return sideResult{}, sessionexec.Refusal("side_unsupported", "This session is not on this computer's list", nil)
	}
	if isGuest, _, _, _, _ := n.guests(nil).Resolve(parent.SessionID, parent.Cwd); isGuest {
		return sideResult{}, sessionexec.Refusal("side_unsupported", "A guest conversation cannot have a side chat", nil)
	}
	if n.sessionFlags().Visitor(parent.SessionID) {
		return sideResult{}, sessionexec.Refusal("side_unsupported", "A visitor session cannot have a side chat", nil)
	}
	if reason := nodekit.SideRefusal(parent, n.isAssistantSession(parent.SessionID), stream.SubagentSep); reason != "" {
		return sideResult{}, sessionexec.Refusal("side_unsupported", reason, nil)
	}
	note := prompts.SideChat{Language: lang, Parent: strings.TrimSpace(parent.Title), Message: text}
	if n.forkableIn(parent, nil) && !nodekit.SideRunning(parent) {
		id, err := n.fork(ctx, parent.SessionID, "")
		switch {
		case err == nil:
			n.markSide(id, parent.SessionID, "")
			note.Forked = true
			res := sideResult{SessionID: id}
			if err := n.sideSend(ctx, id, prompts.RenderSideChat(note), clientMsgID, images); err != nil {
				res.SendError = err.Error()
			}
			return res, nil
		case !slices.Contains([]string{"fork_unsupported", "fork_turn_running"}, runtimeextras.RPCCode(err)):
			return sideResult{}, err
		}
		// mid-turn after all, or not forkableIn on a closer look: the record below
	}
	note.Record = n.sideRecord(ctx, parent)
	id, err := n.sideStart(ctx, parent, prompts.RenderSideChat(note), clientMsgID, images)
	if err != nil {
		return sideResult{}, err
	}
	n.markSide(id, parent.SessionID, "")
	return sideResult{SessionID: id}, nil
}

// sideParent is the listed row of session id (by its id, or by one its row names in aliases).
func (n *Node) sideParent(ctx context.Context, id string) (proto.Session, bool) {
	list := n.listing().List(ctx, false)
	for i := range list {
		if list[i].SessionID == id {
			return list[i], true
		}
	}
	for i := range list {
		if slices.Contains(list[i].Aliases(), id) {
			return list[i], true
		}
	}
	return proto.Session{}, false
}

// markSide records that id is a side chat of parent, merging restrictions from parent and optional source.
func (n *Node) markSide(id, parent, source string) {
	if id == "" || id == parent {
		return
	}
	cwd := ""
	if _, ok := n.state.Get(id); !ok {
		cwd = n.sessionCwd(id)
	}
	ro, bc := n.isDispatchReadonly(parent), n.SessionBoundaryConstraints(parent)
	if source != "" && source != parent && source != id {
		ro = ro || n.isDispatchReadonly(source)
		bc = proto.MergeBoundaryConstraints(bc, n.SessionBoundaryConstraints(source))
	}
	n.state.LinkSide(id, parent, cwd, ro, bc, time.Now().UTC())
	n.notifySessions()
}

// sideSend delivers the side's first message to a fresh fork as any message is: its first message starts it.
func (n *Node) sideSend(ctx context.Context, id, text, clientMsgID string, images []proto.Image) error {
	params := map[string]any{"session_id": id, "text": text, "client_msg_id": clientMsgID}
	if len(images) > 0 {
		params["images"] = images
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	_, err = n.handleMethod(ctx, "session.send", raw)
	return err
}

func firstValidMode(launcher string, candidates ...string) string {
	for _, mode := range candidates {
		if mode != "" && validModesFor(launcher, mode, "") == nil {
			return mode
		}
	}
	return ""
}

func firstValidEffort(launcher string, candidates ...string) string {
	for _, effort := range candidates {
		if effort != "" && validModesFor(launcher, "", effort) == nil {
			return effort
		}
	}
	return ""
}

func (n *Node) sideStartParams(parent proto.Session, prompt, clientMsgID string, images []proto.Image) map[string]any {
	st, _ := n.state.Get(parent.SessionID)
	_, owned := n.state.PersonaStart(parent.SessionID)
	cwd, launcher := firstNonEmpty(parent.Cwd, st.Cwd()), firstNonEmpty(parent.Launcher, st.Launcher())
	modeLauncher := firstNonEmpty(parent.Agent, launcher, "claude")
	model := modelswitch.InheritedModelForAgent(parent.Agent, parent.SourceKind, parent.RequestedModel, firstNonEmpty(n.pickedModel(parent.SessionID), st.Model()), parent.Model, owned)
	params := map[string]any{"cwd": cwd, "prompt": prompt, "name_hint": parent.Title}
	if len(images) > 0 {
		params["images"] = images
	}
	if launcher != "" {
		params["launcher"] = launcher
	}
	if parent.Agent != "" {
		params["agent_type"] = parent.Agent
	}
	if model != "" {
		params["model"], params["explicit_model"] = model, model
	}
	if mode := firstValidMode(modeLauncher, parent.PermissionMode); mode != "" {
		params["permission_mode"] = mode
	}
	modelEffort := modelswitch.InheritedModelEffort(model, st.Model(), st.ModelEffort(), agy.SameModel)
	n.mu.Lock()
	m, _ := n.settings.View(parent.SessionID)
	n.mu.Unlock()
	notedEffort := m.EffortFor(model)
	if !proto.IsOrchestratorModelID(model) {
		if effort := firstValidEffort(modeLauncher, parent.Effort, notedEffort, st.AppEffort(), modelEffort); effort != "" {
			params["effort"] = effort
		}
	}
	if parent.Host != "" && n.checkStartHost(parent.Host) == nil {
		params["host"] = parent.Host
	}
	if st.DispatchReadonly() {
		params["enforce_readonly"] = true
	}
	if clientMsgID != "" {
		params["client_msg_id"] = clientMsgID
	}
	return params
}

// sideStart starts the side as a new session of parent's agent in parent's folder, with its launcher, model and
// permission mode (never a wider one: the parent's own), the first message being prompt (plus any images).
func (n *Node) sideStart(ctx context.Context, parent proto.Session, prompt, clientMsgID string, images []proto.Image) (string, error) {
	params := n.sideStartParams(parent, prompt, clientMsgID, images)
	raw, err := json.Marshal(params)
	if err != nil {
		return "", err
	}
	out, err := n.handleMethod(ctx, "session.start", raw)
	if err != nil {
		return "", err
	}
	if m, ok := out.(map[string]any); ok {
		if s, ok := m["session"].(*proto.Session); ok && s != nil && s.SessionID != "" {
			return s.SessionID, nil
		}
	}
	return "", errors.New("the side chat's session did not start")
}

// sideRecord is the read-only record of parent's conversation for a side that is no fork: the handoff readers' for a
// Claude Code, Codex or Antigravity session, else built from the latest items the node serves for it (a runtime's);
// "" when nothing can be read (the note then says so).
func (n *Node) sideRecord(ctx context.Context, parent proto.Session) string {
	agent := parent.Agent
	if agent == "" {
		agent = "claude"
	}
	if _, ok := n.cli(agent).(switchflow.Source); ok {
		note, err := n.handoffNoteFor([]modelswitch.HandoffSpan{{SessionID: parent.SessionID, Agent: agent}}, modelswitch.HandoffNote{From: agent, To: agent, Side: true})
		if err == nil && len(note.Items) > 0 {
			return modelswitch.BuildHandoff(note)
		}
	}
	raw, err := json.Marshal(map[string]any{"session_id": parent.SessionID, "limit": sideItemsLimit})
	if err != nil {
		return ""
	}
	out, err := n.handleMethod(ctx, "session.items", raw)
	if err != nil {
		return ""
	}
	items := nodekit.SideItems(out)
	if len(items) == 0 {
		return ""
	}
	return modelswitch.BuildHandoff(modelswitch.HandoffNote{Items: items, From: agent, To: agent, Side: true})
}
