package voice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/protectedapps"
	"github.com/nwverse/persona/server/internal/proto"
	skydivecore "github.com/nwverse/persona/server/internal/skydive"
	"github.com/nwverse/persona/server/internal/skydive/voicecall"
	"github.com/nwverse/persona/server/internal/skydive/voicewire"
)

// Thin adapter glue between the voice module's provider dialects and the model-neutral Skydive voice wire package.

type skydiveProvider = skydivecore.Provider

const (
	skydiveProviderRealtime = skydivecore.ProviderRealtime
	skydiveProviderVolc     = skydivecore.ProviderVolc
	skydiveProviderGemini   = skydivecore.ProviderGemini
	skydiveProviderFake     = skydivecore.ProviderFake
)

type skydiveCapabilities = skydivecore.Capabilities
type skydiveRequest = skydivecore.Request
type skydiveOptions = skydivecore.Options
type videoFormat = skydivecore.VideoFormat

const (
	videoFormatJPEG = skydivecore.VideoFormatJPEG
	videoFormatPNG  = skydivecore.VideoFormatPNG
)

type screenFrame = skydivecore.ScreenFrame
type videoLimits = skydivecore.VideoLimits
type videoWireCaps = skydivecore.VideoWireCaps
type videoSubmitStatus = skydivecore.VideoSubmitStatus

const (
	videoAccepted      = skydivecore.VideoAccepted
	videoDroppedOldest = skydivecore.VideoDroppedOldest
	videoRefusedSize   = skydivecore.VideoRefusedSize
	videoRefusedFormat = skydivecore.VideoRefusedFormat
	videoRefusedRate   = skydivecore.VideoRefusedRate
)

type videoSubmitResult = skydivecore.VideoSubmitResult
type videoInputStats = skydivecore.VideoInputStats
type callID = skydivecore.CallID
type typedFunctionCall = skydivecore.TypedFunctionCall
type typedToolResult = skydivecore.TypedToolResult
type interruption = skydivecore.Interruption
type skydiveCall = voicecall.Call

func defaultVideoLimits() videoLimits { return voicecall.DefaultVideoLimits() }

var errSkydiveUnsupported = voicewire.ErrUnsupported

func negotiateSkydive(w any, req skydiveRequest) (skydiveCapabilities, error) {
	return voicewire.Negotiate(w, req)
}

func voiceProtectedApp(app string) bool {
	return protectedapps.Is(app, app) || protectedapps.IsProtectedOrVaultApp(app, app)
}

func newSkydiveCall(caps skydiveCapabilities, videoWanted bool, mode skydivecore.Mode, leaseEpoch, approvalRevision int64, limits videoLimits, onInterrupt func(skydivecore.InterruptKind)) *skydiveCall {
	return voicecall.NewCall(caps, videoWanted, mode, leaseEpoch, approvalRevision, limits, onInterrupt)
}

func dataURL(format videoFormat, data []byte) string { return voicewire.DataURL(format, data) }

func replyFrames(w wire, delegation, text string, final bool, id string) []any {
	if delegation != "" && final {
		if frames, ok := voicewire.ToolResultFrames(w, typedToolResult{CallID: callID(delegation), Output: text, Final: final}); ok {
			return frames
		}
	}
	return w.reply(delegation, text, final, id)
}

func skydiveVideoFrame(frame, format string, width, height int, seq uint64) (screenFrame, error) {
	return voicewire.DecodeVideoFrame(frame, format, width, height, seq)
}

// ---- thin provider dialect methods ----

func (realtimeWire) SkydiveCapabilities() skydiveCapabilities {
	return voicewire.RealtimeCapabilities()
}
func (realtimeWire) VideoCapabilities() videoWireCaps      { return voicewire.RealtimeVideoCapabilities() }
func (realtimeWire) VideoFrame(f screenFrame) (any, error) { return voicewire.RealtimeVideoFrame(f) }
func (realtimeWire) FunctionCall(c typedFunctionCall) (any, error) {
	return voicewire.RealtimeFunctionCall(c)
}
func (realtimeWire) ToolResult(r typedToolResult) ([]any, error) {
	return voicewire.RealtimeToolResult(r)
}
func (realtimeWire) Interrupt(i interruption) []any { return voicewire.RealtimeInterrupt(i) }
func (realtimeWire) Mode(m skydivecore.Mode) (any, error) {
	return voicewire.RealtimeMode(m)
}

func (*volcWire) SkydiveCapabilities() skydiveCapabilities { return voicewire.VolcCapabilities() }
func (*volcWire) VideoCapabilities() videoWireCaps         { return voicewire.VolcVideoCapabilities() }
func (*volcWire) VideoFrame(f screenFrame) (any, error)    { return voicewire.VolcVideoFrame(f) }
func (*volcWire) FunctionCall(c typedFunctionCall) (any, error) {
	return voicewire.VolcFunctionCall(c)
}
func (*volcWire) ToolResult(r typedToolResult) ([]any, error) { return voicewire.VolcToolResult(r) }
func (*volcWire) Interrupt(i interruption) []any              { return voicewire.VolcInterrupt(i) }
func (*volcWire) Mode(m skydivecore.Mode) (any, error)        { return voicewire.VolcMode(m) }

func (fakeWire) SkydiveCapabilities() skydiveCapabilities { return voicewire.FakeCapabilities() }
func (fakeWire) VideoCapabilities() videoWireCaps         { return voicewire.FakeVideoCapabilities() }
func (fakeWire) VideoFrame(f screenFrame) (any, error)    { return voicewire.FakeVideoFrame(f) }
func (fakeWire) FunctionCall(c typedFunctionCall) (any, error) {
	return voicewire.FakeFunctionCall(c)
}
func (fakeWire) ToolResult(r typedToolResult) ([]any, error) { return voicewire.FakeToolResult(r) }
func (fakeWire) Interrupt(i interruption) []any              { return voicewire.FakeInterrupt(i) }
func (fakeWire) Mode(m skydivecore.Mode) (any, error)        { return voicewire.FakeMode(m) }

// ---- hub client and tool DTOs ----

func (h *hubClient) skydiveBatch(ctx context.Context, machine string, req skydiveBatchRequest) (skydiveBatchResponse, error) {
	var out skydiveBatchResponse
	err := h.call(ctx, "POST", "/api/v1/machines/"+url.PathEscape(machine)+"/skydive/batch", req, &out)
	return out, err
}

func (h *hubClient) skydiveMode(ctx context.Context, req skydiveModeRequest) (skydiveModeResponse, error) {
	var out skydiveModeResponse
	err := h.call(ctx, "POST", "/api/v1/skydive/mode", req, &out)
	return out, err
}

func (h *hubClient) skydiveEmergencyStop(ctx context.Context, machine, reason string) (skydiveModeResponse, error) {
	var out skydiveModeResponse
	err := h.call(ctx, "POST", "/api/v1/skydive/emergency-stop", skydiveEmergencyRequest{Machine: machine, Reason: reason}, &out)
	return out, err
}

func (h *hubClient) skydiveState(ctx context.Context, machine string) (skydiveStateResponse, error) {
	var out skydiveStateResponse
	err := h.call(ctx, "GET", "/api/v1/skydive/state?machine="+url.QueryEscape(machine), nil, &out)
	return out, err
}

type skydiveBatchRequest struct {
	Session      string             `json:"session"`
	Conversation string             `json:"conversation,omitempty"`
	App          string             `json:"app,omitempty"`
	Batch        proto.ControlBatch `json:"batch"`
}

type skydiveBatchResponse struct {
	Receipt json.RawMessage   `json:"receipt"`
	State   skydivecore.State `json:"state"`
}

type skydiveModeRequest struct {
	Machine          string           `json:"machine"`
	Mode             skydivecore.Mode `json:"mode"`
	LeaseEpoch       int64            `json:"lease_epoch,omitempty"`
	ApprovalRevision int64            `json:"approval_revision,omitempty"`
	Reason           string           `json:"reason,omitempty"`
}

type skydiveModeResponse struct {
	Report    skydivecore.Report `json:"report"`
	Available bool               `json:"available"`
}

type skydiveEmergencyRequest struct {
	Machine string `json:"machine"`
	Reason  string `json:"reason,omitempty"`
}

type skydiveStateResponse struct {
	State     skydivecore.State `json:"state"`
	Available bool              `json:"available"`
}

type skydiveControlArgs struct {
	Machine      string             `json:"machine_id"`
	MachineAlt   string             `json:"machine"`
	Session      string             `json:"session_id"`
	Conversation string             `json:"conversation"`
	App          string             `json:"app"`
	Batch        proto.ControlBatch `json:"batch"`
}

type skydiveModeArgs struct {
	Machine          string           `json:"machine_id"`
	MachineAlt       string           `json:"machine"`
	Mode             skydivecore.Mode `json:"mode"`
	LeaseEpoch       int64            `json:"lease_epoch"`
	ApprovalRevision int64            `json:"approval_revision"`
	Reason           string           `json:"reason"`
}

func (a skydiveControlArgs) machine() string {
	if a.Machine != "" {
		return a.Machine
	}
	return a.MachineAlt
}

func (a skydiveModeArgs) machine() string {
	if a.Machine != "" {
		return a.Machine
	}
	return a.MachineAlt
}

// ---- tools ----

var skydiveTools = []string{"skydive_control", "skydive_mode"}

func refusalJSON(code skydivecore.ErrorCode, reason string) string {
	return voicewire.RefusalJSON(code, reason)
}

func skydiveOKJSON(v any) string { return voicewire.JSON(v) }

func (c *conversation) reconcileSkydiveHubCall(sk *skydiveCall, st skydivecore.State, err error) {
	if err != nil {
		var he *hubError
		if errors.As(err, &he) && he.Code != "" {
			reconcileHubError(sk, he.Code, he.Message)
		}
		return
	}
	if st.Mode.Valid() {
		sk.Reconcile(st)
	}
}

func reconcileHubError(sk *skydiveCall, code, reason string) {
	switch skydivecore.ErrorCode(code) {
	case skydivecore.CodeStopped:
		sk.Reconcile(skydivecore.State{Mode: skydivecore.ModeEmergencyStop, Phase: skydivecore.PhaseStopped, Reason: reason})
	case skydivecore.CodeHumanPreempted, skydivecore.CodePaused:
		sk.Reconcile(skydivecore.State{Mode: skydivecore.ModeCopilot, Phase: skydivecore.PhasePaused, HumanPreempted: true})
	}
}

// skydiveToolOutput runs skydive_control or skydive_mode. Control batches go through the hub HTTP API and its
// existing ControlBatch channel with approval_revision, lease_epoch and tree_revision preserved; the voice module
// never imports the computer-use module and never carries secret material.
func (c *conversation) skydiveToolOutput(e event) string {
	sk := c.skydiveCall()
	if sk == nil {
		return refusalJSON(skydivecore.CodeSkydiveUnavail, "skydive is not active in this call")
	}
	switch e.name {
	case "skydive_mode":
		var in skydiveModeArgs
		if strings.TrimSpace(e.args) != "" {
			if err := json.Unmarshal([]byte(e.args), &in); err != nil {
				return refusalJSON(skydivecore.CodeInvalidMode, "bad arguments")
			}
		}
		machine := strings.TrimSpace(in.machine())
		if machine == "" {
			return refusalJSON(skydivecore.CodeInvalidMode, "machine_id is required")
		}
		sk.SetMachine(machine)
		mode, ok := skydivecore.ParseMode(string(in.Mode))
		if !ok {
			return refusalJSON(skydivecore.CodeInvalidMode, "unknown skydive mode")
		}
		if mode == skydivecore.ModeEmergencyStop {
			sk.EmergencyStop(in.Reason)
		} else if _, err := sk.SetMode(mode, in.LeaseEpoch, in.ApprovalRevision); err != nil {
			var se *skydivecore.Error
			if errors.As(err, &se) {
				return refusalJSON(se.Code, se.Message)
			}
			return refusalJSON(skydivecore.CodeInvalidMode, err.Error())
		}
		ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
		defer cancel()
		resp, err := c.pl.hub.skydiveMode(ctx, skydiveModeRequest{Machine: machine, Mode: mode,
			LeaseEpoch: in.LeaseEpoch, ApprovalRevision: in.ApprovalRevision, Reason: in.Reason})
		if err != nil {
			var he *hubError
			if errors.As(err, &he) && he.Code != "" {
				reconcileHubError(sk, he.Code, he.Message)
				return refusalJSON(skydivecore.ErrorCode(he.Code), he.Message)
			}
			return refusalJSON(skydivecore.CodeSkydiveUnavail, "hub did not accept the mode change")
		}
		sk.Reconcile(resp.Report.State)
		st := sk.Snapshot()
		return skydiveOKJSON(map[string]any{"ok": true, "mode": st.Mode, "phase": st.Phase, "lease_epoch": st.LeaseEpoch, "approval_revision": st.ApprovalRevision})
	case "skydive_control":
		var in skydiveControlArgs
		if strings.TrimSpace(e.args) != "" {
			if err := json.Unmarshal([]byte(e.args), &in); err != nil {
				return refusalJSON(skydivecore.CodeBatchInvalid, "bad arguments")
			}
		}
		machine := strings.TrimSpace(in.machine())
		if machine == "" {
			return refusalJSON(skydivecore.CodeBatchInvalid, "machine_id is required")
		}
		sk.SetMachine(machine)
		if err := voicewire.ValidateBatch(in.App, in.Batch, voiceProtectedApp); err != nil {
			var se *skydivecore.Error
			if errors.As(err, &se) {
				return refusalJSON(se.Code, se.Message)
			}
			return refusalJSON(skydivecore.CodeBatchInvalid, err.Error())
		}
		if err := sk.AuthorizeBatch(in.Batch.LeaseEpoch, in.Batch.ApprovalRevision); err != nil {
			var se *skydivecore.Error
			if errors.As(err, &se) {
				return refusalJSON(se.Code, se.Message)
			}
			return refusalJSON(skydivecore.CodeStaleLease, err.Error())
		}
		ctx, cancel := context.WithCancel(c.ctx)
		done := sk.RegisterInFlight(cancel)
		defer done()
		defer cancel()
		resp, err := c.pl.hub.skydiveBatch(ctx, machine, skydiveBatchRequest{Session: in.Session,
			Conversation: in.Conversation, App: in.App, Batch: in.Batch})
		if err != nil {
			var he *hubError
			if errors.As(err, &he) {
				reconcileHubError(sk, he.Code, he.Message)
				code := skydivecore.ErrorCode(he.Code)
				if code == "" {
					code = skydivecore.CodeSkydiveUnavail
				}
				return refusalJSON(code, he.Message)
			}
			if errors.Is(err, context.Canceled) {
				return refusalJSON(skydivecore.CodeStopped, "control batch cancelled")
			}
			return refusalJSON(skydivecore.CodeSkydiveUnavail, "hub did not accept the control batch")
		}
		sk.Reconcile(resp.State)
		state := sk.Snapshot()
		return skydiveOKJSON(map[string]any{"ok": true, "receipt": json.RawMessage(resp.Receipt), "mode": state.Mode, "phase": state.Phase})
	default:
		return refusalJSON(skydivecore.CodeSkydiveUnavail, fmt.Sprintf("unknown skydive tool %q", e.name))
	}
}

func (c *conversation) skydiveCall() *skydiveCall {
	return c.skydive.Load()
}

func skydiveLatched(st skydivecore.State) bool {
	return st.Mode == skydivecore.ModeEmergencyStop || st.Phase != skydivecore.PhaseRunning || st.HumanPreempted
}

// handleSkydiveInterrupt cuts the model's turn and tells the upstream wire (barge-in, human_preempted or emergency
// stop) and the app's mode indicator. Control cancellations already ran synchronously in the state machine.
func (c *conversation) handleSkydiveInterrupt(kind skydivecore.InterruptKind) {
	sk := c.skydiveCall()
	if sk == nil {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	now := time.Now()
	c.cancelMeetingHoldingLocked()
	c.dropAudio, c.lastAudio, c.cutAt = true, now, time.Time{}
	c.pace.drop(now)
	c.barge = barge{}
	if c.tts != nil {
		c.ttsCutLocked(now, false)
	}
	c.closeAsst()
	c.clearApp()
	c.closeReply(true)
	w, gen := c.w, c.gen
	c.mu.Unlock()
	if iw, ok := w.(voicewire.InterruptionWire); ok {
		frames := iw.Interrupt(interruption{Kind: kind, Reason: string(kind), At: now})
		if len(frames) > 0 {
			c.sendUp(gen, frames...)
		}
	}
	c.sendApp(map[string]any{"type": "skydive_state", "state": sk.Snapshot()})
}

const (
	skydiveStateCheckInterval = 500 * time.Millisecond
	skydiveStatePollEvery     = 250 * time.Millisecond
)

// startSkydivePolling runs an independent bounded poll for the lifetime of the call so an external emergency stop,
// human preemption or ordinary mode change reaches this call even with video off, idle or unavailable. The loop exits
// when the conversation context is canceled; the conversation waits for it before finishing.
func (c *conversation) startSkydivePolling(sk *skydiveCall) {
	done := make(chan struct{})
	c.mu.Lock()
	c.skydivePollDone = done
	c.mu.Unlock()
	go func() {
		defer close(done)
		tick := time.NewTicker(skydiveStatePollEvery)
		defer tick.Stop()
		for {
			select {
			case <-c.ctx.Done():
				return
			case <-tick.C:
				if c.skydiveCall() != sk {
					return
				}
				c.reconcileSkydiveState(sk)
			}
		}
	}()
}

// reconcileSkydiveState applies the authoritative hub state regardless of the video capability or its availability. A
// stop or preemption interrupts the active turn and clears queued frames; any other visible mode change is pushed to
// the app as skydive_state.
func (c *conversation) reconcileSkydiveState(sk *skydiveCall) {
	machine := c.skydiveMachine("")
	if machine == "" {
		machine = sk.Machine()
	}
	if machine == "" || !sk.BeginStateCheck(skydiveStateCheckInterval) {
		return
	}
	defer sk.EndStateCheck()
	ctx, cancel := context.WithTimeout(c.ctx, 2*time.Second)
	defer cancel()
	resp, err := c.pl.hub.skydiveState(ctx, machine)
	if err != nil {
		return
	}
	before := sk.Snapshot()
	report := sk.Reconcile(resp.State)
	if after := sk.Snapshot(); after != before && !report.Interrupted {
		c.sendApp(map[string]any{"type": "skydive_state", "state": after})
	}
}

// flushSkydiveVideo reconciles authoritative stop/preemption state, then drains the bounded video queue into the
// upstream wire, which already applied drop-oldest and adaptive rate limits when frames were submitted.
func (c *conversation) flushSkydiveVideo() {
	sk := c.skydiveCall()
	if sk == nil {
		return
	}
	c.reconcileSkydiveState(sk)
	if skydiveLatched(sk.Snapshot()) {
		sk.ClearVideo()
		return
	}
	c.mu.Lock()
	w := c.w
	c.mu.Unlock()
	vw, ok := w.(voicewire.VideoInputWire)
	if !ok {
		return
	}
	for {
		frame, ok := sk.PopVideo()
		if !ok {
			return
		}
		encoded, err := vw.VideoFrame(frame)
		if err != nil {
			continue
		}
		c.sendUp(-1, encoded)
	}
}

// skydiveMachine resolves the machine a voice Skydive mode/stop frame applies to without assuming a live-call entry.
func (c *conversation) skydiveMachine(explicit string) string {
	if explicit != "" {
		return explicit
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.target != nil && c.target.MachineID != "" {
		return c.target.MachineID
	}
	if c.live != nil {
		return c.live.machine
	}
	return ""
}
