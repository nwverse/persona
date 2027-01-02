package larkagentmodel

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// InheritedModelKey marks a send's params whose model the Lark /agent purpose's binding set, for the model steps
	// that read the params after it (the root's start.go and logical_calls.go).
	InheritedModelKey     = "lark_agent_inherited_model"
	larkAgentSwitchPrefix = "lark-model:"
)

var (
	errModelsUnavailable     = errors.New("lark agent model configuration unavailable")
	errConvswitchUnavailable = errors.New("conversation switch book unavailable")
)

func (c *Component) convswitch() *convswitch.Component {
	if c == nil || c.convswitchOf == nil {
		return nil
	}
	return c.convswitchOf()
}

func (c *Component) models() *models.Component {
	if c == nil || c.modelsOf == nil {
		return nil
	}
	return c.modelsOf()
}

func (c *Component) historyWake() {
	if c == nil || c.historyOf == nil {
		return
	}
	if h := c.historyOf(); h != nil {
		h.Wake()
	}
}

func (c *Component) logicalChanged() {
	if c == nil || c.observerOf == nil {
		return
	}
	if obs := c.observerOf(); obs != nil {
		obs.LogicalChanged()
	}
}

func (c *Component) segmentsEnabled(ctx context.Context) bool {
	sw := c.convswitch()
	return sw != nil && sw.SegmentsEnabled(ctx)
}

func (c *Component) sessionResolver(defaultMachine string) convswitch.Resolver {
	return func(ctx context.Context, targetMachine, id string) (proto.Session, error) {
		machine := cmp.Or(targetMachine, defaultMachine)
		row, ok := c.host.Session(ctx, machine, id)
		if !ok {
			return proto.Session{}, errors.New("conversation not found")
		}
		row.MachineID = machine
		return row, nil
	}
}

// FollowsCurrentModel makes a send to an existing Lark /agent conversation follow its purpose's model; true when it
// set the send's model itself (or failed to), so the caller takes err as the step's result.
//
// A Lark /agent conversation follows its purpose for every new input, not only
// when the extension first opens it. An execution change uses the same durable
// switch and first-input queue as every other cross-engine conversation move.
func (c *Component) FollowsCurrentModel(ctx context.Context, machine, sid string, params map[string]any) (bool, error) {
	if launcher, _ := params["launcher"].(string); launcher != "" {
		return false, nil
	}
	if model, _ := params["model"].(string); strings.TrimSpace(model) != "" {
		return false, nil
	}
	if !c.host.LarkAgentConversation(ctx, machine, sid) {
		return false, nil
	}
	mc := c.models()
	if mc == nil {
		return true, errModelsUnavailable
	}
	if _, hasPick, err := mc.ReadModelPick(ctx, machine, sid); err != nil || hasPick {
		return err != nil, err
	}
	if c.host.LarkxChannelOrigin(ctx, machine, sid) && !c.OverrideSaved(ctx) {
		// Before #25834 the unified channel kept an existing topic's own launcher/model while its override was empty.
		// Do not make this new source follow assistant on every message merely because its purpose is now known.
		return false, nil
	}
	binding, err := mc.ResolveModel(ctx, models.PurposeLarkAgent)
	if err != nil {
		return false, err
	}
	launcher, ok := strings.CutPrefix(binding.Provider, "launcher.")
	if !ok || launcher == "" || proto.IsExternalLauncher(launcher) {
		// The ordinary purpose validation and start path reject unsupported
		// providers; do not guess an execution identity here.
		return false, nil
	}
	row, known := c.host.Session(ctx, machine, sid)
	if !known || !row.Assistant || row.PaneID != "" || row.IsDeleted() {
		return false, nil
	}
	current, currentEngine, err := c.larkAgentCurrentExecution(ctx, machine, sid, row)
	if err != nil || current.Launcher == "" {
		return false, err
	}
	executionMachine := cmp.Or(current.Machine, machine)
	targetEngine := currentEngine
	if current.Launcher != launcher {
		targetEngine, err = c.larkAgentExecutionIdentity(ctx, executionMachine, launcher)
	}
	if err != nil {
		return true, err
	}
	if targetEngine == "" {
		return true, fmt.Errorf("the current Lark /agent launcher %q has no known execution identity; the message was not sent on the previous model", launcher)
	}
	if currentEngine != targetEngine {
		if err := c.larkAgentStartSwitch(ctx, machine, sid, models.ConversationExecution{
			Machine: executionMachine, Launcher: launcher, Model: binding.Model, Effort: binding.Effort,
		}); err != nil {
			return false, err
		}
		// The caller's original input continues through sendModel to the
		// physical logical-send boundary, which queues it behind this switch.
		return false, nil
	}
	if mc.LeavesPrivateProfile(ctx, models.ModelPick{Launcher: current.Launcher, Runtime: current.Runtime, Channel: current.Channel}, models.ModelPick{Launcher: launcher}) {
		// The node refuses to go on in place out of the managed private profile the transcript lives in, and a Lark
		// conversation has no picker or Clear to recover: it keeps its connection, as the root's DefaultLeavesProfile
		// keeps every other conversation that follows a default.
		return false, nil
	}
	// A model or effort change within one execution path needs no new segment.
	// Apply the whole purpose binding, not just its launcher name.
	params["launcher"] = launcher
	if err := c.larkAgentApplyCurrentModel(ctx, params, binding, launcher); err != nil {
		return true, err
	}
	params[InheritedModelKey] = true
	defer delete(params, InheritedModelKey)
	_, err = c.host.LogicalSendModel(ctx, machine, sid, params)
	return true, err
}

// OverrideSaved reports whether this source has a binding of its own. With an empty record the unified
// channel keeps its pre-#25834 send path exactly; the first turn still resolves assistant through the same parent.
func (c *Component) OverrideSaved(ctx context.Context) bool {
	mc := c.models()
	if mc == nil {
		return false
	}
	r, err := mc.ModelRecord(ctx, models.PurposeLarkAgent)
	return err == nil && (r.Binding.Provider != "" || r.Binding.Model != "" || r.Binding.Effort != "")
}

func (c *Component) larkAgentApplyCurrentModel(ctx context.Context, params map[string]any, binding assistantwire.ModelBinding, launcher string) error {
	mc := c.models()
	if mc == nil {
		return errModelsUnavailable
	}
	delete(params, "model_fingerprint")
	delete(params, "proc_fingerprint")
	delete(params, "model")
	delete(params, "effort")
	if err := mc.ApplyModelBinding(ctx, models.PurposeLarkAgent, params, false); err != nil {
		return err
	}
	if binding.Effort != "" && params["effort"] != binding.Effort {
		return fmt.Errorf("the current Lark /agent effort %q was not applied to launcher %q", binding.Effort, launcher)
	}
	return nil
}

func (c *Component) larkAgentCurrentExecution(ctx context.Context, machine, sid string, row proto.Session) (models.ConversationExecution, string, error) {
	st, ok := c.host.Store().(ports.LogicalSwitchStore)
	if !ok {
		return models.ExecutionNow(machine, row, nil), proto.AssistantExecutionIdentity(proto.SessionEngineAgent(row), row.SourceKind, row.SourceInstanceID, row.Launcher), nil
	}
	logical, err := st.LogicalConversation(ctx, machine, sid)
	if err != nil {
		return models.ConversationExecution{}, "", err
	}
	current := models.ExecutionNow(machine, row, logical)
	if logical != nil && logical.Epoch > 1 {
		if active, ok := logical.Active(); ok {
			return current, active.Engine, nil
		}
	}
	engine := proto.AssistantExecutionIdentity(proto.SessionEngineAgent(row), row.SourceKind, row.SourceInstanceID, row.Launcher)
	return current, engine, nil
}

func (c *Component) larkAgentExecutionIdentity(ctx context.Context, machine, launcher string) (string, error) {
	_, segments := c.host.Store().(ports.LogicalSwitchStore)
	if segments && c.segmentsEnabled(ctx) {
		engine, ok, err := c.host.LogicalEngine(ctx, machine, launcher)
		if err != nil {
			return "", err
		}
		if ok {
			return engine, nil
		}
		return "", fmt.Errorf("launcher %q cannot run an existing Lark /agent conversation on %s", launcher, machine)
	}
	mc := c.models()
	if mc == nil {
		return "", errModelsUnavailable
	}
	// A manager before logical segments can still follow a model or effort
	// change on the same agent, but must not silently resume a foreign engine.
	return models.AssistantKind(mc.LauncherAgent(ctx, machine, launcher)), nil
}

func (c *Component) larkAgentStartSwitch(ctx context.Context, machine, sid string, target models.ConversationExecution) error {
	st, ok := c.host.Store().(ports.LogicalSwitchStore)
	if !ok {
		return errors.New("this hub cannot move an existing Lark /agent conversation to another runtime; update the manager")
	}
	sw := c.convswitch()
	if sw == nil {
		return errConvswitchUnavailable
	}
	if !sw.SegmentsEnabled(ctx) {
		return errors.New("this hub cannot move an existing Lark /agent conversation to another runtime; update the manager")
	}
	state, err := sw.Refresh(ctx)
	if err != nil {
		return err
	}
	for _, batch := range state.Batches {
		for _, item := range batch.Items {
			if item.Machine == machine && item.ConversationID == sid &&
				(item.Outcome == convswitch.Queued || item.Outcome == convswitch.Ready || item.Outcome == convswitch.Switching) &&
				models.SameConversationExecution(item.Target, target) {
				return nil
			}
		}
	}
	item := sw.PlanItem(ctx, state, st, machine, sid, target, false, nil, c.sessionResolver(machine))
	if item.Outcome == convswitch.Refused {
		return fmt.Errorf("cannot move the existing Lark /agent conversation to %s: %s", target.Launcher, item.Reason)
	}
	item.OperationID, item.Outcome = larkAgentSwitchPrefix+randomHex(16), convswitch.Queued
	batch := convswitch.ConversationSwitchBatch{ID: randomHex(16), Items: []convswitch.ConversationSwitchItem{item}, FirstTurn: true}
	if err := sw.Submit(ctx, &state, batch); err != nil {
		return err
	}
	if err := sw.Advance(ctx, &state); err != nil {
		return err
	}
	c.logicalChanged()
	c.historyWake()
	return nil
}
