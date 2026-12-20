package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/rpc"
)

type memoryMethodCall struct {
	method string
	params any
}

type fakeMemoryMethodCaller struct {
	mu     sync.Mutex
	calls  []memoryMethodCall
	handle func(context.Context, string, any) (json.RawMessage, error)
}

func (f *fakeMemoryMethodCaller) Call(ctx context.Context, method string, params, out any) error {
	f.mu.Lock()
	f.calls = append(f.calls, memoryMethodCall{method: method, params: params})
	handle := f.handle
	f.mu.Unlock()
	if handle != nil {
		raw, err := handle(ctx, method, params)
		if err != nil {
			return err
		}
		*(out.(*json.RawMessage)) = raw
		return nil
	}
	*(out.(*json.RawMessage)) = json.RawMessage(`{}`)
	return nil
}

func (f *fakeMemoryMethodCaller) snapshot() []memoryMethodCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]memoryMethodCall(nil), f.calls...)
}

type memoryMethodFixture struct {
	manager    *Manager
	callers    map[string]*fakeMemoryMethodCaller
	generation uint64
}

func newMemoryMethodFixture(t *testing.T, contributions map[string]string) *memoryMethodFixture {
	t.Helper()
	h := newTestManager(t)
	h.extensions = newExtensions(t.TempDir(), nil, h.logf)
	h.extensions.reg = memorySourceRegistry(t, contributions)
	f := &memoryMethodFixture{manager: h, callers: map[string]*fakeMemoryMethodCaller{}, generation: 1}
	h.extensions.memory.caller = func(id string) memoryCaller {
		if caller := f.callers[id]; caller != nil {
			return caller
		}
		return nil
	}
	h.extensions.memory.procGen = func(*hubExtension) uint64 { return f.generation }
	return f
}

func (f *memoryMethodFixture) caller(id string) *fakeMemoryMethodCaller {
	c := &fakeMemoryMethodCaller{}
	f.callers[id] = c
	return c
}

func memorySourceManifest(_, methods string) string {
	if methods == "" {
		return `{"memory_sources":[{"id":"contribution-a","name":"Memory A"}]}`
	}
	return fmt.Sprintf(`{"memory_sources":[{"id":"contribution-a","name":"Memory A","methods":[%s]}]}`, methods)
}

func briefResult(mode string) json.RawMessage {
	raw, _ := json.Marshal(wire.MemoryTensionBriefResult{
		SchemaVersion: "1", Mode: mode, Status: "no_analogy", Analogies: []wire.MemoryTensionBriefAnalogy{},
	})
	return raw
}

func feedbackReceipt(batchID string) json.RawMessage {
	raw, _ := json.Marshal(wire.MemoryLedgerFeedbackResult{
		BatchID: wire.MemoryBatchID(batchID), Mode: "shadow", Accepted: 1,
	})
	return raw
}

func validBriefParams() wire.MemoryTensionBriefParams {
	return wire.MemoryTensionBriefParams{
		Contribution: "wrong-contribution", SessionID: "session-a", Domain: "general", CurrentFork: "synthetic fork",
		Projects: []string{"project-a"}, MaxBytes: 1536,
	}
}

func validFeedbackParams() wire.MemoryLedgerFeedbackParams {
	return wire.MemoryLedgerFeedbackParams{
		BatchID: "batch-a", SessionID: "session-a", Trigger: "topic_close", EmittedAt: "2026-12-20T12:00:00Z",
		Auth: wire.MemoryFeedbackAuth{ActorRole: "system", OriginType: "auto_compact", HubVerified: false},
		Events: []wire.MemoryLedgerFeedbackEvent{{
			IdempotencyKey: "key-a", EventType: "negative_transfer", Domain: "general", RecordedAt: "2026-12-20T12:00:00Z",
		}},
	}
}

func TestMemoryTensionBriefUnknownMethodCachedPerProcessGeneration(t *testing.T) {
	f := newMemoryMethodFixture(t, map[string]string{"provider-a": memorySourceManifest("provider-a", "")})
	caller := f.caller("provider-a")
	caller.handle = func(context.Context, string, any) (json.RawMessage, error) {
		return nil, &rpc.Error{Code: buswire.CodeUnknownMethod, Message: "unknown method"}
	}

	_, err := f.manager.MemoryTensionBrief(t.Context(), "", validBriefParams())
	if !errors.Is(err, ErrMemoryMethodUnknown) {
		t.Fatalf("first call: got %v, want unknown_method", err)
	}
	calls := caller.snapshot()
	if len(calls) != 1 {
		t.Fatalf("first call count = %d, want 1", len(calls))
	}
	probe := calls[0].params.(wire.MemoryTensionBriefParams)
	if probe.SessionID != "" || len(probe.Projects) != 0 || probe.CurrentFork != memoryBriefProbeFork || probe.Contribution != "contribution-a" {
		t.Fatalf("probe carried request data: %+v", probe)
	}

	if _, err := f.manager.MemoryTensionBrief(t.Context(), "", validBriefParams()); !errors.Is(err, ErrMemoryMethodUnknown) {
		t.Fatalf("cached call: got %v", err)
	}
	if got := len(caller.snapshot()); got != 1 {
		t.Fatalf("negative cache did not suppress the call: %d", got)
	}

	f.generation = 2
	if _, err := f.manager.MemoryTensionBrief(t.Context(), "", validBriefParams()); !errors.Is(err, ErrMemoryMethodUnknown) {
		t.Fatalf("new generation: got %v", err)
	}
	if got := len(caller.snapshot()); got != 2 {
		t.Fatalf("process generation did not reset the cache: %d", got)
	}
}

func TestMemoryTensionBriefProbeConfirmsThenSendsActualRequest(t *testing.T) {
	f := newMemoryMethodFixture(t, map[string]string{"provider-a": memorySourceManifest("provider-a", "")})
	caller := f.caller("provider-a")
	caller.handle = func(_ context.Context, _ string, params any) (json.RawMessage, error) {
		if p := params.(wire.MemoryTensionBriefParams); p.CurrentFork == memoryBriefProbeFork {
			return briefResult("off"), nil
		}
		return briefResult("shadow"), nil
	}

	result, err := f.manager.MemoryTensionBrief(t.Context(), "", validBriefParams())
	if err != nil {
		t.Fatal(err)
	}
	if result.Mode != "shadow" {
		t.Fatalf("mode = %q, want shadow", result.Mode)
	}
	calls := caller.snapshot()
	if len(calls) != 2 {
		t.Fatalf("calls = %d, want probe and actual", len(calls))
	}
	actual := calls[1].params.(wire.MemoryTensionBriefParams)
	if actual.Contribution != "contribution-a" || actual.SessionID != "session-a" || len(actual.Projects) != 1 {
		t.Fatalf("actual request lost fields or kept caller contribution: %+v", actual)
	}

	if _, err := f.manager.MemoryTensionBrief(t.Context(), "", validBriefParams()); err != nil {
		t.Fatal(err)
	}
	if got := len(caller.snapshot()); got != 3 {
		t.Fatalf("confirmed provider was probed again: %d calls", got)
	}
}

func TestMemoryMethodTimeoutIsIndependent(t *testing.T) {
	f := newMemoryMethodFixture(t, map[string]string{"provider-a": memorySourceManifest("provider-a", `"tension_brief"`)})
	caller := f.caller("provider-a")
	caller.handle = func(ctx context.Context, _ string, _ any) (json.RawMessage, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	params := validBriefParams()
	params.BudgetMs = 20
	start := time.Now()
	_, err := f.manager.MemoryTensionBrief(t.Context(), "", params)
	if err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("got %v, want timeout", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
}

func TestMemoryTensionBriefResponseValidationAndModeCompatibility(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		max     int
		wantErr error
		mode    string
	}{
		{name: "off", raw: `{"mode":"off","analogies":[]}`, mode: "off"},
		{name: "unknown mode", raw: `{"mode":"future-mode","analogies":[]}`, mode: "future-mode"},
		{name: "missing analogies", raw: `{"mode":"off"}`, wantErr: ErrMemoryResponseInvalid},
		{name: "null analogies", raw: `{"mode":"off","analogies":null}`, wantErr: ErrMemoryResponseInvalid},
		{name: "malformed", raw: `{"mode":`, wantErr: ErrMemoryResponseInvalid},
		{name: "trailing value", raw: `{"analogies":[]} {}`, wantErr: ErrMemoryResponseInvalid},
		{name: "not object", raw: `[]`, wantErr: ErrMemoryResponseInvalid},
		{name: "too many refs", raw: `{"analogies":[{"source_refs":["a","b","c","d"]}]}`, wantErr: ErrMemoryResponseInvalid},
		{name: "ref too many bytes", raw: `{"analogies":[{"source_refs":["` + strings.Repeat("x", 129) + `"]}]}`, wantErr: ErrMemoryResponseInvalid},
		{name: "three refs at byte limit", raw: `{"mode":"off","analogies":[{"source_refs":["` + strings.Repeat("x", 128) + `","b","c"]}]}`, mode: "off"},
		{name: "over final max bytes", raw: `{"mode":"off","analogies":[],"warnings":["` + strings.Repeat("x", 1600) + `"]}`, wantErr: ErrMemoryResponseTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			max := tc.max
			if max == 0 {
				max = memoryBriefDefaultMaxBytes
			}
			result, err := parseMemoryTensionBrief(json.RawMessage(tc.raw), max)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("got %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if result.Mode != tc.mode {
				t.Fatalf("mode = %q, want %q", result.Mode, tc.mode)
			}
		})
	}
}

func TestMemoryMethodRawResponseCap(t *testing.T) {
	raw := json.RawMessage(`{"analogies":[],"warnings":["` + strings.Repeat("x", memoryMethodMaxResponseByte) + `"]}`)
	_, err := parseMemoryTensionBrief(raw, memoryBriefMaxMaxBytes)
	if !errors.Is(err, ErrMemoryResponseTooLarge) {
		t.Fatalf("got %v, want response_too_large", err)
	}
}

func TestMemoryLedgerFeedbackUndeclaredNeverSendsEvents(t *testing.T) {
	f := newMemoryMethodFixture(t, map[string]string{"provider-a": memorySourceManifest("provider-a", `"tension_brief"`)})
	caller := f.caller("provider-a")
	_, err := f.manager.MemoryLedgerFeedback(t.Context(), "", validFeedbackParams())
	if !errors.Is(err, ErrMemoryMethodUndeclared) {
		t.Fatalf("got %v, want method_undeclared", err)
	}
	if got := len(caller.snapshot()); got != 0 {
		t.Fatalf("undeclared provider received %d calls", got)
	}
}

func TestMemoryLedgerFeedbackDeclaredReceiptAndContribution(t *testing.T) {
	f := newMemoryMethodFixture(t, map[string]string{"provider-a": memorySourceManifest("provider-a", `"ledger_feedback"`)})
	caller := f.caller("provider-a")
	caller.handle = func(_ context.Context, _ string, params any) (json.RawMessage, error) {
		p := params.(wire.MemoryLedgerFeedbackParams)
		return feedbackReceipt(string(p.BatchID)), nil
	}
	result, err := f.manager.MemoryLedgerFeedback(t.Context(), "", validFeedbackParams())
	if err != nil {
		t.Fatal(err)
	}
	if result.Accepted != 1 || !result.AppliedToLive && result.Mode != "shadow" {
		t.Fatalf("unexpected receipt: %+v", result)
	}
	calls := caller.snapshot()
	if len(calls) != 1 || calls[0].method != "memory.ledger_feedback" {
		t.Fatalf("calls = %+v", calls)
	}
	params := calls[0].params.(wire.MemoryLedgerFeedbackParams)
	if params.Contribution != "contribution-a" {
		t.Fatalf("contribution = %q, want manifest id", params.Contribution)
	}
}

func TestMemoryLedgerFeedbackRejectsMismatchedReceipt(t *testing.T) {
	f := newMemoryMethodFixture(t, map[string]string{"provider-a": memorySourceManifest("provider-a", `"ledger_feedback"`)})
	caller := f.caller("provider-a")
	caller.handle = func(context.Context, string, any) (json.RawMessage, error) {
		return feedbackReceipt("other-batch"), nil
	}
	if _, err := f.manager.MemoryLedgerFeedback(t.Context(), "", validFeedbackParams()); !errors.Is(err, ErrMemoryResponseInvalid) {
		t.Fatalf("got %v, want response_invalid", err)
	}
}

func TestMemoryMethodProviderSelectionFailClosed(t *testing.T) {
	manifests := map[string]string{
		"provider-a": memorySourceManifest("provider-a", ""),
		"provider-b": memorySourceManifest("provider-b", ""),
	}
	f := newMemoryMethodFixture(t, manifests)
	a, b := f.caller("provider-a"), f.caller("provider-b")
	a.handle = func(context.Context, string, any) (json.RawMessage, error) { return briefResult("off"), nil }
	b.handle = a.handle

	if _, err := f.manager.MemoryTensionBrief(t.Context(), "", validBriefParams()); !errors.Is(err, ErrMemoryProviderAmbiguous) {
		t.Fatalf("got %v, want provider_ambiguous", err)
	}
	if len(a.snapshot()) != 0 || len(b.snapshot()) != 0 {
		t.Fatal("ambiguous request reached a provider")
	}
	if _, err := f.manager.MemoryTensionBrief(t.Context(), "provider-b", validBriefParams()); err != nil {
		t.Fatal(err)
	}
	if len(a.snapshot()) != 0 || len(b.snapshot()) == 0 {
		t.Fatalf("explicit provider was not used: a=%d b=%d", len(a.snapshot()), len(b.snapshot()))
	}
}

func TestMemoryMethodSkipsProviderWithoutRunningCaller(t *testing.T) {
	f := newMemoryMethodFixture(t, map[string]string{
		"provider-a": memorySourceManifest("provider-a", `"ledger_feedback"`),
		"provider-b": memorySourceManifest("provider-b", `"ledger_feedback"`),
	})
	b := f.caller("provider-b")
	b.handle = func(_ context.Context, _ string, params any) (json.RawMessage, error) {
		return feedbackReceipt(string(params.(wire.MemoryLedgerFeedbackParams).BatchID)), nil
	}
	// provider-a has no caller and is therefore not running.
	if _, err := f.manager.MemoryLedgerFeedback(t.Context(), "", validFeedbackParams()); err != nil {
		t.Fatal(err)
	}
	if len(b.snapshot()) != 1 {
		t.Fatalf("running provider calls = %d, want 1", len(b.snapshot()))
	}
}

func TestMemorySourceMethodsManifestValidation(t *testing.T) {
	valid := []string{
		`{"id":"contribution-a","name":"Memory A"}`,
		`{"id":"contribution-a","name":"Memory A","methods":[]}`,
		`{"id":"contribution-a","name":"Memory A","methods":["tension_brief","future_method"]}`,
	}
	for _, raw := range valid {
		if _, err := extension.Points["memory_sources"].Item(json.RawMessage(raw)); err != nil {
			t.Fatalf("valid item %s: %v", raw, err)
		}
	}
	invalid := []string{
		`{"id":"contribution-a","name":"Memory A","methods":["Bad-Name"]}`,
		`{"id":"contribution-a","name":"Memory A","methods":["tension_brief","tension_brief"]}`,
		`{"id":"contribution-a","name":"Memory A","methods":[""]}`,
	}
	for _, raw := range invalid {
		if _, err := extension.Points["memory_sources"].Item(json.RawMessage(raw)); err == nil {
			t.Fatalf("invalid item accepted: %s", raw)
		}
	}
	source := extension.MemorySource{}
	if !source.SupportsMethod(extension.MemorySourceEntriesMethod) || source.SupportsMethod(extension.MemorySourceTensionBriefMethod) {
		t.Fatalf("empty methods must mean entries only: %+v", source)
	}
	source.Methods = []string{"ledger_feedback"}
	if !source.SupportsMethod(extension.MemorySourceLedgerFeedbackMethod) || source.SupportsMethod(extension.MemorySourceTensionBriefMethod) {
		t.Fatalf("declared methods not honored: %+v", source)
	}
}
