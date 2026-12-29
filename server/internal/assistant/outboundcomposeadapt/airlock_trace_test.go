package outboundcomposeadapt

// Formal trace refinement tests for the bounded OutboundAirlockU1 TLA+ model
// (spec/formal/outbound-airlock/OutboundAirlockU1.tla). Every scenario drives
// the real production enforcement route (composeEnforceViaHook through
// ComposeSync / dispatchEnforce) or the real per-domain mode bridge
// (runModeBridge / runDomainModeBridge) with an optional trace observer
// attached to the context. The observer receives the kernel snapshots emitted
// by those real production transitions; no shadow model synthesizes state.
//
// When PERSONA_OUTBOUND_AIRLOCK_TRACE_DIR is set, each scenario writes one
// <scenario>.jsonl file. When the variable is unset nothing is written and the
// same assertions run in memory, so ordinary go test stays clean.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/outboundhook"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

const airlockTraceEnv = "PERSONA_OUTBOUND_AIRLOCK_TRACE_DIR"

type airlockTraceRow struct {
	Scenario string   `json:"scenario"`
	Seq      int      `json:"seq"`
	Actions  []string `json:"actions"`
	State    any      `json:"state"`
}

type airlockTraceRecorder struct {
	scenario string
	kind     string
	rows     []airlockTraceRow
	seen     map[string]bool
}

func newAirlockTraceRecorder(scenario, kind string) *airlockTraceRecorder {
	return &airlockTraceRecorder{
		scenario: scenario,
		kind:     kind,
		seen:     map[string]bool{},
	}
}

func (r *airlockTraceRecorder) sink(rec airlockTraceRecord) {
	var state any
	switch {
	case r.kind == "route" && rec.Route != nil:
		state = *rec.Route
	case r.kind == "bridge" && rec.Bridge != nil:
		state = *rec.Bridge
	default:
		return
	}
	actions := []string{}
	if rec.Action != "" {
		actions = append(actions, rec.Action)
		r.seen[rec.Action] = true
	}
	r.rows = append(r.rows, airlockTraceRow{
		Scenario: r.scenario,
		Seq:      len(r.rows),
		Actions:  actions,
		State:    state,
	})
}

func (r *airlockTraceRecorder) actions() []string {
	out := make([]string, 0, len(r.rows))
	for _, row := range r.rows {
		out = append(out, row.Actions...)
	}
	return out
}

func (r *airlockTraceRecorder) requireActions(t *testing.T, want ...string) {
	t.Helper()
	got := r.actions()
	if len(got) != len(want) {
		t.Fatalf("%s actions = %v, want %v", r.scenario, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s actions = %v, want %v", r.scenario, got, want)
		}
	}
}

func (r *airlockTraceRecorder) lastRoute(t *testing.T) airlockRouteSnapshot {
	t.Helper()
	for i := len(r.rows) - 1; i >= 0; i-- {
		if snap, ok := r.rows[i].State.(airlockRouteSnapshot); ok {
			return snap
		}
	}
	t.Fatalf("%s has no route snapshot", r.scenario)
	return airlockRouteSnapshot{}
}

func (r *airlockTraceRecorder) lastBridge(t *testing.T) airlockBridgeSnapshot {
	t.Helper()
	for i := len(r.rows) - 1; i >= 0; i-- {
		if snap, ok := r.rows[i].State.(airlockBridgeSnapshot); ok {
			return snap
		}
	}
	t.Fatalf("%s has no bridge snapshot", r.scenario)
	return airlockBridgeSnapshot{}
}

func airlockRouteTestRequest(actionID, draft string, opts ...AsyncPublishOption) AsyncPublishRequest {
	return NewAsyncPublishRequest(
		actionID,
		testEnvelope(actionID, draft),
		NewContextRequest("m1", "s1", "larkcli", "oc_group_1", visiblewrite.PrivacyExternalShared, draft),
		append([]AsyncPublishOption{WithAsyncCardID("ix_" + actionID), WithAsyncMode(outboundcompose.ModeEnforce)}, opts...)...,
	)
}

func airlockBridgeLegacyPin() json.RawMessage {
	return json.RawMessage(`{"revision":2,"binding":{"provider":"launcher.x","model":"m-x"}}`)
}

// TestOutboundAirlockTraceExport drives deterministic scenarios through the
// real production route and mode bridge and exports the kernel transition
// snapshots as JSONL when PERSONA_OUTBOUND_AIRLOCK_TRACE_DIR is set.
func TestOutboundAirlockTraceExport(t *testing.T) {
	scenarios := []struct {
		name string
		kind string
		run  func(t *testing.T) *airlockTraceRecorder
	}{
		{
			name: "enforce_adopt",
			kind: "route",
			run: func(t *testing.T) *airlockTraceRecorder {
				rec := newAirlockTraceRecorder("enforce_adopt", "route")
				src := &hookShadowSource{}
				src.set(&hookShadowProvider{id: "outbound-style", prepareRes: hookTextResult("SyncWorker \u5df2\u4fee\u590d\u91cd\u8bd5\u8fb9\u754c\uff0c\u8bf7\u786e\u8ba4\u3002")})
				comp, _, _ := newHookCaptureComp(t, src)
				ctx := withAirlockTraceSink(context.Background(), rec.sink)
				req := airlockRouteTestRequest("send-adopt", "SyncWorker \u4fee\u597d\u4e86\u91cd\u8bd5\u8fb9\u754c\uff0c\u8bf7\u786e\u8ba4\u3002")
				frozen := comp.ComposeSync(ctx, req)
				if !frozen.Composed() || frozen.UsedBaseline() {
					t.Fatalf("adopted route should compose, composed=%v usedBaseline=%v", frozen.Composed(), frozen.UsedBaseline())
				}
				if frozen.FinalText() != "SyncWorker \u5df2\u4fee\u590d\u91cd\u8bd5\u8fb9\u754c\uff0c\u8bf7\u786e\u8ba4\u3002" {
					t.Fatalf("final text = %q", frozen.FinalText())
				}
				rec.requireActions(t, "EligibilityPass", "DispatchCandidates", "ScreenAdopt")
				last := rec.lastRoute(t)
				if last.Airlock != airlockScreenAdopted || last.Terminal != airlockTerminalAdopted || !last.Adopted || last.FrozenBaseline {
					t.Fatalf("adopted snapshot = %+v", last)
				}
				return rec
			},
		},
		{
			name: "airlock_rejected",
			kind: "route",
			run: func(t *testing.T) *airlockTraceRecorder {
				rec := newAirlockTraceRecorder("airlock_rejected", "route")
				src := &hookShadowSource{}
				src.set(&hookShadowProvider{id: "outbound-style", prepareRes: hookTextResult("```go\nsecret()\n```\nSyncWorker \u5df2\u4fee\u590d\u91cd\u8bd5\u8fb9\u754c\uff0c\u8bf7\u786e\u8ba4\u3002")})
				comp, _, _ := newHookCaptureComp(t, src)
				ctx := withAirlockTraceSink(context.Background(), rec.sink)
				req := airlockRouteTestRequest("send-reject", "SyncWorker \u4fee\u597d\u4e86\u91cd\u8bd5\u8fb9\u754c\uff0c\u8bf7\u786e\u8ba4\u3002")
				frozen := comp.ComposeSync(ctx, req)
				if frozen.Composed() || !frozen.UsedBaseline() || frozen.FinalText() != frozen.BaselineText() {
					t.Fatalf("rejected route must freeze baseline: composed=%v used=%v", frozen.Composed(), frozen.UsedBaseline())
				}
				rec.requireActions(t, "EligibilityPass", "DispatchCandidates", "ScreenReject")
				last := rec.lastRoute(t)
				if last.Airlock != airlockScreenRejected || last.RejectCode != "raw_native_tag" ||
					last.Terminal != airlockTerminalFrozenBaseline || !last.FrozenBaseline || last.Adopted {
					t.Fatalf("rejected snapshot = %+v", last)
				}
				return rec
			},
		},
		{
			name: "dispatch_timeout",
			kind: "route",
			run: func(t *testing.T) *airlockTraceRecorder {
				rec := newAirlockTraceRecorder("dispatch_timeout", "route")
				src := &hookShadowSource{}
				started := make(chan struct{})
				release := make(chan struct{})
				p := &blockingHookProvider{id: "outbound-style", started: started, release: release}
				src.set(p)
				comp, _, logs := newHookCaptureComp(t, src)
				comp.hook.enforceBudget = 40 * time.Millisecond
				comp.hook.disp = outboundhook.NewDispatcher(
					outboundhook.WithProviderSource(src.OutboundProviders),
					outboundhook.WithEnforceTimeout(40*time.Millisecond),
					outboundhook.WithLogf(logs.logf),
				)
				ctx := withAirlockTraceSink(context.Background(), rec.sink)
				req := airlockRouteTestRequest("send-timeout", "SyncWorker \u8d85\u65f6\u56de\u9000\u6d4b\u8bd5\u6b63\u6587\u3002")
				done := make(chan FrozenPublishResult, 1)
				go func() { done <- comp.ComposeSync(ctx, req) }()
				select {
				case <-started:
				case <-time.After(2 * time.Second):
					t.Fatal("provider was not invoked")
				}
				var frozen FrozenPublishResult
				select {
				case frozen = <-done:
				case <-time.After(3 * time.Second):
					t.Fatal("timeout fail-open did not return")
				}
				close(release)
				if frozen.Composed() || frozen.FinalText() != frozen.BaselineText() {
					t.Fatalf("timeout route must freeze baseline: composed=%v", frozen.Composed())
				}
				rec.requireActions(t, "EligibilityPass", "DispatchTimeout")
				last := rec.lastRoute(t)
				if last.DispatchClass != airlockDispatchTimeout || last.Terminal != airlockTerminalFrozenBaseline ||
					!last.FrozenBaseline || last.LastEvent != "compose/failed/timeout" {
					t.Fatalf("timeout snapshot = %+v", last)
				}
				return rec
			},
		},
		{
			name: "provider_error",
			kind: "route",
			run: func(t *testing.T) *airlockTraceRecorder {
				rec := newAirlockTraceRecorder("provider_error", "route")
				src := &hookShadowSource{}
				src.set(&hookShadowProvider{id: "outbound-style", prepareErr: errors.New("provider fault")})
				comp, _, _ := newHookCaptureComp(t, src)
				ctx := withAirlockTraceSink(context.Background(), rec.sink)
				req := airlockRouteTestRequest("send-error", "SyncWorker \u9519\u8bef\u56de\u9000\u6b63\u6587\u3002")
				frozen := comp.ComposeSync(ctx, req)
				if frozen.Composed() || frozen.FinalText() != frozen.BaselineText() {
					t.Fatalf("provider error route must freeze baseline: composed=%v", frozen.Composed())
				}
				rec.requireActions(t, "EligibilityPass", "DispatchProviderError")
				last := rec.lastRoute(t)
				if last.DispatchClass != airlockDispatchProviderError || last.Terminal != airlockTerminalFrozenBaseline ||
					!last.FrozenBaseline || last.LastEvent != "compose/failed/provider_error" {
					t.Fatalf("provider error snapshot = %+v", last)
				}
				return rec
			},
		},
		{
			name: "empty_candidate",
			kind: "route",
			run: func(t *testing.T) *airlockTraceRecorder {
				rec := newAirlockTraceRecorder("empty_candidate", "route")
				src := &hookShadowSource{}
				src.set(&hookShadowProvider{id: "outbound-style", prepareRes: hookTextResult("   \n\t ")})
				comp, _, _ := newHookCaptureComp(t, src)
				ctx := withAirlockTraceSink(context.Background(), rec.sink)
				req := airlockRouteTestRequest("send-empty", "SyncWorker \u7a7a\u5019\u9009\u56de\u9000\u6b63\u6587\u3002")
				frozen := comp.ComposeSync(ctx, req)
				if frozen.Composed() || frozen.FinalText() != frozen.BaselineText() {
					t.Fatalf("empty candidate route must freeze baseline: composed=%v", frozen.Composed())
				}
				rec.requireActions(t, "EligibilityPass", "DispatchCandidates", "ScreenEmptyCandidate")
				last := rec.lastRoute(t)
				if last.Airlock != airlockScreenEmpty || last.RejectCode != "empty_candidate" ||
					last.CandidateCount != 0 || last.Terminal != airlockTerminalFrozenBaseline ||
					last.LastEvent != "compose/failed/empty_candidate" {
					t.Fatalf("empty candidate snapshot = %+v", last)
				}
				return rec
			},
		},
		{
			name: "no_provider",
			kind: "route",
			run: func(t *testing.T) *airlockTraceRecorder {
				rec := newAirlockTraceRecorder("no_provider", "route")
				src := &hookShadowSource{}
				comp, _, _ := newHookCaptureComp(t, src)
				ctx := withAirlockTraceSink(context.Background(), rec.sink)
				req := airlockRouteTestRequest("send-none", "SyncWorker \u65e0\u63d0\u4f9b\u8005\u6b63\u6587\u3002")
				frozen := comp.ComposeSync(ctx, req)
				if frozen.Composed() || !frozen.UsedBaseline() || frozen.FinalText() != frozen.BaselineText() {
					t.Fatalf("no-provider route must freeze baseline: composed=%v", frozen.Composed())
				}
				if got := frozen.Outcome().Kind(); got != outboundcompose.OutcomeSkippedUnconfigured {
					t.Fatalf("no-provider outcome kind = %s", got)
				}
				rec.requireActions(t, "EligibilityPass", "DispatchNoProvider")
				last := rec.lastRoute(t)
				if last.DispatchClass != airlockDispatchNoProvider || last.Terminal != airlockTerminalFrozenBaseline ||
					last.LastEvent != "compose/skipped/no_provider" {
					t.Fatalf("no-provider snapshot = %+v", last)
				}
				return rec
			},
		},
		{
			name: "dispatcher_missing",
			kind: "route",
			run: func(t *testing.T) *airlockTraceRecorder {
				rec := newAirlockTraceRecorder("dispatcher_missing", "route")
				comp := New(newStubHost(t))
				ctx := withAirlockTraceSink(context.Background(), rec.sink)
				req := airlockRouteTestRequest("send-dispatch-missing", "SyncWorker \u65e0\u5206\u53d1\u5668\u6b63\u6587\u3002")
				frozen := comp.composeEnforceViaHook(ctx, "ix_dispatcher_missing", req.envelope, outboundcompose.ContextPack{}, req)
				if frozen.Composed() || frozen.FinalText() != frozen.BaselineText() {
					t.Fatalf("missing dispatcher must freeze baseline: composed=%v", frozen.Composed())
				}
				rec.requireActions(t, "DispatcherMissing")
				last := rec.lastRoute(t)
				if last.DispatcherWired || last.Terminal != airlockTerminalFrozenBaseline ||
					!last.FrozenBaseline || last.DispatchClass != airlockDispatchNone ||
					last.LastEvent != "compose/skipped/no_provider" || last.LegacyConsulted {
					t.Fatalf("dispatcher-missing snapshot = %+v", last)
				}
				return rec
			},
		},
		{
			name: "eligibility_skip",
			kind: "route",
			run: func(t *testing.T) *airlockTraceRecorder {
				rec := newAirlockTraceRecorder("eligibility_skip", "route")
				src := &hookShadowSource{}
				prov := &hookShadowProvider{id: "outbound-style", prepareRes: hookTextResult("Provider \u5019\u9009\u6587\u672c\u7edd\u4e0d\u80fd\u88ab\u91c7\u7eb3\u3002")}
				src.set(prov)
				comp, _, _ := newHookCaptureComp(t, src)
				ctx := withAirlockTraceSink(context.Background(), rec.sink)
				req := airlockRouteTestRequest("send-elig", "SyncWorker \u7528\u6237\u6539\u5199\u6b63\u6587\u3002", WithAsyncUserEdited(true))
				frozen := comp.ComposeSync(ctx, req)
				if prepareN, _ := prov.counts(); prepareN != 0 {
					t.Fatalf("ineligible route must not call provider, got %d", prepareN)
				}
				if frozen.Composed() || !frozen.UsedBaseline() || frozen.FinalText() != frozen.BaselineText() {
					t.Fatalf("ineligible route must freeze baseline: composed=%v", frozen.Composed())
				}
				rec.requireActions(t, "EligibilitySkip")
				last := rec.lastRoute(t)
				if last.Eligibility != airlockEligibilityOwnerAuthored || last.Terminal != airlockTerminalFrozenBaseline ||
					!last.FrozenBaseline || last.LastEvent != "compose/skipped/owner_authored" {
					t.Fatalf("eligibility-skip snapshot = %+v", last)
				}
				return rec
			},
		},
		{
			name: "bridge_off_skip",
			kind: "bridge",
			run: func(t *testing.T) *airlockTraceRecorder {
				rec := newAirlockTraceRecorder("bridge_off_skip", "bridge")
				kv := newBridgeKV()
				comp, _ := newBridgeComponent(t, kv, outboundcompose.ModeOff, outboundcompose.ModeOff)
				ctx := withAirlockTraceSink(context.Background(), rec.sink)
				comp.runDomainModeBridge(ctx, kv, ModeBridgeDomainCompose)
				if kv.putCount() != 0 || comp.bridge.completed(ModeBridgeDomainCompose) {
					t.Fatalf("off domain must not write or complete, puts=%d completed=%v", kv.putCount(), comp.bridge.completed(ModeBridgeDomainCompose))
				}
				rec.requireActions(t, "BridgeOffSkip")
				last := rec.lastBridge(t)
				if last.ComposeMode != "off" || last.ComposeStage != airlockBridgeStageOffSkipped ||
					last.ComposeSentinel != airlockBridgeSentinelAbsent || last.ComposeSlot != airlockBridgeSlotUnset ||
					last.ComposeCompleted || last.DocMode != "off" || last.DocStage != airlockBridgeStageIdle {
					t.Fatalf("off-skip snapshot = %+v", last)
				}
				return rec
			},
		},
		{
			name: "bridge_seed_and_sentinel",
			kind: "bridge",
			run: func(t *testing.T) *airlockTraceRecorder {
				rec := newAirlockTraceRecorder("bridge_seed_and_sentinel", "bridge")
				kv := newBridgeKV()
				legacy := airlockBridgeLegacyPin()
				if err := kv.PutSettingIfUnset(context.Background(), legacyComposeModelKey, legacy); err != nil {
					t.Fatal(err)
				}
				comp, _ := newBridgeComponent(t, kv, outboundcompose.ModeEnforce, outboundcompose.ModeOff)
				ctx := withAirlockTraceSink(context.Background(), rec.sink)
				comp.runDomainModeBridge(ctx, kv, ModeBridgeDomainCompose)
				if got := kv.raw(modeBridgeModelKey("extension.test-compose-style")); string(got) != string(legacy) {
					t.Fatalf("seeded slot = %s, want %s", got, legacy)
				}
				if kv.raw(modeBridgeSentinelKey(ModeBridgeDomainCompose)) == nil || !comp.bridge.completed(ModeBridgeDomainCompose) {
					t.Fatal("active domain should seed and mark its sentinel")
				}
				rec.requireActions(t, "BridgeMark")
				last := rec.lastBridge(t)
				if last.ComposeMode != "enforce" || last.ComposeSentinel != airlockBridgeSentinelPresent ||
					last.ComposeSlot != airlockBridgeSlotSeeded || last.ComposeStage != airlockBridgeStageDone ||
					!last.ComposeCompleted || !last.LegacyPin || last.DocMode != "off" {
					t.Fatalf("seed snapshot = %+v", last)
				}
				return rec
			},
		},
		{
			name: "bridge_user_slot_preserved",
			kind: "bridge",
			run: func(t *testing.T) *airlockTraceRecorder {
				rec := newAirlockTraceRecorder("bridge_user_slot_preserved", "bridge")
				kv := newBridgeKV()
				if err := kv.PutSettingIfUnset(context.Background(), legacyComposeModelKey, airlockBridgeLegacyPin()); err != nil {
					t.Fatal(err)
				}
				userSlot := json.RawMessage(`{"revision":1,"binding":{"provider":"user.provider","model":"user-model"}}`)
				targetKey := modeBridgeModelKey("extension.test-compose-style")
				if err := kv.PutSettingIfUnset(context.Background(), targetKey, userSlot); err != nil {
					t.Fatal(err)
				}
				comp, _ := newBridgeComponent(t, kv, outboundcompose.ModeEnforce, outboundcompose.ModeOff)
				ctx := withAirlockTraceSink(context.Background(), rec.sink)
				comp.runDomainModeBridge(ctx, kv, ModeBridgeDomainCompose)
				if got := kv.raw(targetKey); string(got) != string(userSlot) {
					t.Fatalf("user slot overwritten: got %s want %s", got, userSlot)
				}
				if kv.raw(modeBridgeSentinelKey(ModeBridgeDomainCompose)) == nil || !comp.bridge.completed(ModeBridgeDomainCompose) {
					t.Fatal("user-set slot domain should still mark its sentinel")
				}
				rec.requireActions(t, "BridgeMark")
				last := rec.lastBridge(t)
				if last.ComposeSlot != airlockBridgeSlotUser || !last.ComposeUserSlot ||
					last.ComposeSentinel != airlockBridgeSentinelPresent || last.ComposeStage != airlockBridgeStageDone ||
					!last.ComposeCompleted || !last.LegacyPin {
					t.Fatalf("user-slot snapshot = %+v", last)
				}
				return rec
			},
		},
		{
			name: "bridge_sentinel_present_noop",
			kind: "bridge",
			run: func(t *testing.T) *airlockTraceRecorder {
				rec := newAirlockTraceRecorder("bridge_sentinel_present_noop", "bridge")
				kv := newBridgeKV()
				if err := kv.PutSettingIfUnset(context.Background(), modeBridgeSentinelKey(ModeBridgeDomainCompose), true); err != nil {
					t.Fatal(err)
				}
				baselinePuts := kv.putCount()
				comp, _ := newBridgeComponent(t, kv, outboundcompose.ModeEnforce, outboundcompose.ModeOff)
				ctx := withAirlockTraceSink(context.Background(), rec.sink)
				comp.runDomainModeBridge(ctx, kv, ModeBridgeDomainCompose)
				if kv.putCount() != baselinePuts {
					t.Fatalf("present sentinel must be a no-op, puts %d -> %d", baselinePuts, kv.putCount())
				}
				if !comp.bridge.completed(ModeBridgeDomainCompose) {
					t.Fatal("present sentinel should mark the domain complete")
				}
				rec.requireActions(t, "BridgeSentinelPresent")
				last := rec.lastBridge(t)
				if last.ComposeSentinel != airlockBridgeSentinelPresent || last.ComposeSlot != airlockBridgeSlotUnset ||
					last.ComposeStage != airlockBridgeStageDone || !last.ComposeCompleted || last.LegacyPin {
					t.Fatalf("sentinel-present snapshot = %+v", last)
				}
				return rec
			},
		},
		{
			name: "bridge_apply_fault_then_retry",
			kind: "bridge",
			run: func(t *testing.T) *airlockTraceRecorder {
				rec := newAirlockTraceRecorder("bridge_apply_fault_then_retry", "bridge")
				kv := newBridgeKV()
				if err := kv.PutSettingIfUnset(context.Background(), legacyComposeModelKey, airlockBridgeLegacyPin()); err != nil {
					t.Fatal(err)
				}
				comp, _ := newBridgeComponent(t, kv, outboundcompose.ModeEnforce, outboundcompose.ModeOff)
				ctx := withAirlockTraceSink(context.Background(), rec.sink)
				kv.putErr = errors.New("store unavailable")
				comp.runDomainModeBridge(ctx, kv, ModeBridgeDomainCompose)
				if comp.bridge.completed(ModeBridgeDomainCompose) {
					t.Fatal("apply fault must not mark the domain complete")
				}
				if kv.raw(modeBridgeSentinelKey(ModeBridgeDomainCompose)) != nil {
					t.Fatal("apply fault must not write the sentinel")
				}
				kv.putErr = nil
				comp.runDomainModeBridge(ctx, kv, ModeBridgeDomainCompose)
				if !comp.bridge.completed(ModeBridgeDomainCompose) {
					t.Fatal("retry after apply recovery must complete")
				}
				rec.requireActions(t, "BridgeApplyFault", "BridgeMark")
				last := rec.lastBridge(t)
				if last.ComposeSentinel != airlockBridgeSentinelPresent || last.ComposeSlot != airlockBridgeSlotSeeded ||
					last.ComposeStage != airlockBridgeStageDone || !last.ComposeCompleted || !last.LegacyPin {
					t.Fatalf("apply-retry snapshot = %+v", last)
				}
				return rec
			},
		},
		{
			name: "bridge_read_fault_then_retry",
			kind: "bridge",
			run: func(t *testing.T) *airlockTraceRecorder {
				rec := newAirlockTraceRecorder("bridge_read_fault_then_retry", "bridge")
				kv := newBridgeKV()
				comp, _ := newBridgeComponent(t, kv, outboundcompose.ModeEnforce, outboundcompose.ModeOff)
				ctx := withAirlockTraceSink(context.Background(), rec.sink)
				kv.readFailKeys = map[string]bool{modeBridgeSentinelKey(ModeBridgeDomainCompose): true}
				comp.runDomainModeBridge(ctx, kv, ModeBridgeDomainCompose)
				if comp.bridge.completed(ModeBridgeDomainCompose) {
					t.Fatal("sentinel read fault must not mark the domain complete")
				}
				kv.readFailKeys = nil
				comp.runDomainModeBridge(ctx, kv, ModeBridgeDomainCompose)
				if !comp.bridge.completed(ModeBridgeDomainCompose) {
					t.Fatal("retry after sentinel read recovery must complete")
				}
				rec.requireActions(t, "BridgeSentinelReadFault", "BridgeMark")
				last := rec.lastBridge(t)
				if last.ComposeSentinel != airlockBridgeSentinelPresent || last.ComposeSlot != airlockBridgeSlotUnset ||
					last.ComposeStage != airlockBridgeStageDone || !last.ComposeCompleted || last.LegacyPin {
					t.Fatalf("read-retry snapshot = %+v", last)
				}
				return rec
			},
		},
		{
			name: "bridge_legacy_read_fault_then_retry",
			kind: "bridge",
			run: func(t *testing.T) *airlockTraceRecorder {
				rec := newAirlockTraceRecorder("bridge_legacy_read_fault_then_retry", "bridge")
				kv := newBridgeKV()
				comp, _ := newBridgeComponent(t, kv, outboundcompose.ModeEnforce, outboundcompose.ModeOff)
				ctx := withAirlockTraceSink(context.Background(), rec.sink)
				kv.readFailKeys = map[string]bool{legacyComposeModelKey: true}
				comp.runDomainModeBridge(ctx, kv, ModeBridgeDomainCompose)
				if comp.bridge.completed(ModeBridgeDomainCompose) {
					t.Fatal("legacy read fault must not mark the domain complete")
				}
				kv.readFailKeys = nil
				comp.runDomainModeBridge(ctx, kv, ModeBridgeDomainCompose)
				if !comp.bridge.completed(ModeBridgeDomainCompose) {
					t.Fatal("retry after legacy read recovery must complete")
				}
				rec.requireActions(t, "BridgeLegacyReadFault", "BridgeMark")
				last := rec.lastBridge(t)
				if last.ComposeSentinel != airlockBridgeSentinelPresent || last.ComposeSlot != airlockBridgeSlotUnset ||
					last.ComposeStage != airlockBridgeStageDone || !last.ComposeCompleted || last.LegacyPin {
					t.Fatalf("legacy-read-retry snapshot = %+v", last)
				}
				return rec
			},
		},
		{
			name: "bridge_slot_read_fault_then_retry",
			kind: "bridge",
			run: func(t *testing.T) *airlockTraceRecorder {
				rec := newAirlockTraceRecorder("bridge_slot_read_fault_then_retry", "bridge")
				kv := newBridgeKV()
				if err := kv.PutSettingIfUnset(context.Background(), legacyComposeModelKey, airlockBridgeLegacyPin()); err != nil {
					t.Fatal(err)
				}
				comp, _ := newBridgeComponent(t, kv, outboundcompose.ModeEnforce, outboundcompose.ModeOff)
				ctx := withAirlockTraceSink(context.Background(), rec.sink)
				kv.readFailKeys = map[string]bool{modeBridgeModelKey("extension.test-compose-style"): true}
				comp.runDomainModeBridge(ctx, kv, ModeBridgeDomainCompose)
				if comp.bridge.completed(ModeBridgeDomainCompose) {
					t.Fatal("slot read fault must not mark the domain complete")
				}
				kv.readFailKeys = nil
				comp.runDomainModeBridge(ctx, kv, ModeBridgeDomainCompose)
				if !comp.bridge.completed(ModeBridgeDomainCompose) {
					t.Fatal("retry after slot read recovery must complete")
				}
				rec.requireActions(t, "BridgeSlotReadFault", "BridgeMark")
				last := rec.lastBridge(t)
				if last.ComposeSentinel != airlockBridgeSentinelPresent || last.ComposeSlot != airlockBridgeSlotSeeded ||
					last.ComposeStage != airlockBridgeStageDone || !last.ComposeCompleted || !last.LegacyPin {
					t.Fatalf("slot-read-retry snapshot = %+v", last)
				}
				return rec
			},
		},
		{
			name: "bridge_both_domains",
			kind: "bridge",
			run: func(t *testing.T) *airlockTraceRecorder {
				rec := newAirlockTraceRecorder("bridge_both_domains", "bridge")
				kv := newBridgeKV()
				legacy := airlockBridgeLegacyPin()
				if err := kv.PutSettingIfUnset(context.Background(), legacyComposeModelKey, legacy); err != nil {
					t.Fatal(err)
				}
				comp, _ := newBridgeComponent(t, kv, outboundcompose.ModeEnforce, outboundcompose.ModeEnforce)
				ctx := withAirlockTraceSink(context.Background(), rec.sink)
				comp.runModeBridge(ctx)
				for _, key := range []string{
					modeBridgeModelKey("extension.test-compose-style"),
					modeBridgeModelKey("extension.test-doc-brief"),
				} {
					if got := kv.raw(key); string(got) != string(legacy) {
						t.Fatalf("slot %s = %s, want legacy pin", key, got)
					}
				}
				if kv.raw(modeBridgeSentinelKey(ModeBridgeDomainCompose)) == nil ||
					kv.raw(modeBridgeSentinelKey(ModeBridgeDomainDoc)) == nil {
					t.Fatal("both domain sentinels must be written")
				}
				rec.requireActions(t, "BridgeMark", "BridgeMark")
				last := rec.lastBridge(t)
				if last.ComposeMode != "enforce" || last.DocMode != "enforce" ||
					last.ComposeSentinel != airlockBridgeSentinelPresent || last.DocSentinel != airlockBridgeSentinelPresent ||
					last.ComposeSlot != airlockBridgeSlotSeeded || last.DocSlot != airlockBridgeSlotSeeded ||
					last.ComposeStage != airlockBridgeStageDone || last.DocStage != airlockBridgeStageDone ||
					!last.ComposeCompleted || !last.DocCompleted || !last.LegacyPin {
					t.Fatalf("both-domains snapshot = %+v", last)
				}
				return rec
			},
		},
	}

	seen := map[string]bool{}
	all := make([]*airlockTraceRecorder, 0, len(scenarios))
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			rec := scenario.run(t)
			if len(rec.rows) < 1 {
				t.Fatalf("scenario %s recorded no checkpoints", scenario.name)
			}
			for action := range rec.seen {
				seen[action] = true
			}
			all = append(all, rec)
		})
	}
	for _, action := range []string{
		"DispatcherMissing",
		"EligibilitySkip",
		"EligibilityPass",
		"DispatchNoProvider",
		"DispatchTimeout",
		"DispatchProviderError",
		"DispatchCandidates",
		"ScreenAdopt",
		"ScreenReject",
		"ScreenEmptyCandidate",
		"BridgeOffSkip",
		"BridgeSentinelReadFault",
		"BridgeLegacyReadFault",
		"BridgeSlotReadFault",
		"BridgeApplyFault",
		"BridgeMark",
		"BridgeSentinelPresent",
	} {
		if !seen[action] {
			t.Fatalf("trace scenarios never exercised modeled action %s", action)
		}
	}

	outDir := strings.TrimSpace(os.Getenv(airlockTraceEnv))
	if outDir == "" {
		return
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("create trace output dir: %v", err)
	}
	for _, rec := range all {
		var data []byte
		for _, row := range rec.rows {
			line, err := json.Marshal(row)
			if err != nil {
				t.Fatalf("marshal trace row: %v", err)
			}
			data = append(data, line...)
			data = append(data, '\n')
		}
		path := filepath.Join(outDir, rec.scenario+".jsonl")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatalf("write trace %s: %v", path, err)
		}
	}
}
