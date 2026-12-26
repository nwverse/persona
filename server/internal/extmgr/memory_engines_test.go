package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/negotiation"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestMemoryEngineFixtureProgram(t *testing.T) {
	mode, id := os.Getenv("PERSONA_TEST_MEMORY_MODE"), os.Getenv("PERSONA_TEST_MEMORY_ID")
	if mode == "" {
		t.Skip("extension subprocess")
	}
	peer := rpc.New("memory-fixture", os.Stdout)
	peer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extension.MInitialize:
			r := extension.InitializeResult{ID: id, Version: "1.0.0", Protocol: extension.Protocol}
			if mode != "v1" {
				r.HostCapabilities = negotiation.Set{{Name: negotiation.MemoryEntriesContract, Methods: []negotiation.Method{{
					Name: extwire.MethodMemoryEntries, Contribution: id, Version: memoryContractVersion,
				}}}}
			}
			return r, nil
		case extension.MPing:
			return struct{}{}, nil
		case extwire.MethodMemoryEntries:
			var p memoryEntriesV2
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			if p.ContractVersion != 0 && mode != "v2" && mode != "retain" {
				return nil, &rpc.Error{Code: "invalid_params", Message: "json: unknown field contract_version"}
			}
			e := wire.MemoryEntry{ID: "shared", Text: "legacy pool", Status: "active"}
			if p.Contribution != id || p.After != "" || p.Limit != 200 {
				return nil, errors.New("incompatible read")
			}
			if p.ContractVersion == memoryContractVersion {
				if p.Query != "" || len(p.Projects) != 0 || p.Dataset != "sample" {
					return nil, errors.New("wrong dataset or undisclosed query")
				}
				e.Text, e.OriginSpace = "scoped v2 pool", p.Space
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				return nil, err
			}
			if flag, ok := fields["include_assistant_only"]; ok {
				if string(flag) != "true" || p.ContractVersion != memoryContractVersion {
					return nil, errors.New("assistant-only flag must be omitted unless enabled on a v2 read")
				}
				e.Text = "assistant-only v2 pool"
			}
			return struct {
				wire.MemoryEntriesResult
				Version int    `json:"contract_version,omitempty"`
				Dataset string `json:"dataset_id,omitempty"`
			}{wire.MemoryEntriesResult{Tagged: true, Entries: []wire.MemoryEntry{e}}, p.ContractVersion, p.Dataset}, nil
		case methodMemoryRetain:
			if mode != "retain" {
				return nil, &rpc.Error{Code: extension.CodeUnknownMethod}
			}
			var p memoryRetainParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			if p.Contribution != id || p.ContractVersion != memoryContractVersion || p.OwnerID != "example-owner" ||
				p.DatasetID != "sample" || p.SpaceID != "main" || p.Scope.Kind != "global" || p.Scope.ID != "main" ||
				p.Space != "main" || p.Visibility != "private" || p.Categories == nil || p.Content == "" || p.SourceRef.Revision == 0 || p.SourceRef.ID == "" || p.SourceRef.Segment == "" || p.OperationID == "" {
				return nil, errors.New("invalid retain envelope")
			}
			return map[string]any{"operation_id": p.OperationID, "status": "complete", "revision": p.SourceRef.Revision, "document_id": "example-document"}, nil
		default:
			return nil, &rpc.Error{Code: extension.CodeUnknownMethod}
		}
	}
	_ = peer.Serve(t.Context(), os.Stdin)
}

func memoryEnginePackage(t *testing.T, id, mode string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	launcher := fmt.Sprintf("#!/bin/sh\nPERSONA_TEST_MEMORY_ID=%s PERSONA_TEST_MEMORY_MODE=%s exec %q -test.run '^TestMemoryEngineFixtureProgram$'\n", id, mode, exe)
	if err := os.WriteFile(filepath.Join(dir, "memory"), []byte(launcher), 0o755); err != nil {
		t.Fatal(err)
	}
	methods := `["ledger_feedback"]`
	if mode == "retain" {
		methods = `["ledger_feedback","retain"]`
	}
	m := fmt.Sprintf(`{"manifest_version":1,"id":%q,"name":%q,"version":"1.0.0","engines":{"plugin_protocol":1},
		"activation_events":["on_startup"],"runtime":{"command":{%q:"memory"}},
		"contributes":{"memory_sources":[{"id":%q,"name":"Memory","methods":%s}]}}`,
		id, id, runtime.GOOS+"-"+runtime.GOARCH, id, methods)
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(m), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func memoryTestBinding(t *testing.T, h *Manager, id string) memoryEngineBinding {
	t.Helper()
	p := h.extensions.reg.SnapshotExact(id)
	if p == nil || p.Record.GrantedDigest == "" || p.Record.InstalledAt.IsZero() {
		t.Fatal("the fixture must have a verified installation and grant")
	}
	return memoryEngineBinding{Extension: id, Contribution: id, Dataset: "sample",
		memoryInstallation: memoryInstallation{p.Record.InstalledAt, p.Record.GrantedDigest},
		Spaces:             []string{""}, MaxBytes: 128, TimeoutMS: 1000}
}

func TestMemoryEngineRollingUpgrade(t *testing.T) {
	for _, tc := range []struct{ mode, text string }{
		{"v1", ""}, {"v2", "scoped v2 pool"}, {"downgrade", ""},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			h, _ := extensionTestHub(t)
			const id = "qa-memory"
			detail := installForTest(t, h, memoryEnginePackage(t, id, tc.mode))
			b := memoryTestBounds()
			b.CallTimeout = time.Second
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if err := h.extensions.get(id).proc.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			// The old host sends the same v1 request even to a new program.
			assertMemoryText(t, h.MemorySourceReads(ctx, b), "legacy pool")
			binding := memoryTestBinding(t, h, id)
			metadata, ok := detail["memory_installation"].(map[string]any)
			if !ok || metadata["permissions_digest"] != binding.PermissionDigest ||
				metadata["installed_at"] != binding.InstalledAt.Format(time.RFC3339Nano) {
				t.Fatal("owner detail did not expose the installation binding")
			}
			cfg := &memoryEngineConfig{Primary: &binding, MaxBytes: binding.MaxBytes}
			h.extensions.memory.replaceEngines(cfg)
			if reads := h.MemorySourceReads(ctx, b); len(reads) != 0 {
				t.Fatalf("scoped grant populated the shared pool: %+v", reads)
			}
			p := wire.MemoryEntriesParams{Query: "private question", Projects: []string{"private-project"}}
			for i, reads := range [][]MemorySourceRead{h.MemorySceneReads(ctx, b, p), h.PrimaryMemorySceneReads(ctx, b, p, false), h.PrimaryMemorySceneReads(ctx, b, p, true), h.MemorySceneReads(ctx, b, p)} {
				if tc.mode != "v2" {
					if len(reads) != 1 || reads[0].Err == nil || len(reads[0].Pages) != 0 {
						t.Fatalf("unexpected legacy fallback: %+v", reads)
					}
					continue
				}
				if i == 2 {
					assertMemoryText(t, reads, "assistant-only v2 pool")
				} else {
					assertMemoryText(t, reads, tc.text)
				}
			}
			p.Space = "ungranted"
			if reads := h.MemorySceneReads(ctx, b, p); len(reads) != 1 || !errors.Is(reads[0].Err, errMemoryReadNotGranted) {
				t.Fatalf("ungranted scene: %+v", reads)
			}
			h.extensions.memory.replaceEngines(nil)
			assertMemoryText(t, h.MemorySourceReads(ctx, b), "legacy pool")
		})
	}
}

func assertMemoryText(t *testing.T, reads []MemorySourceRead, text string) {
	t.Helper()
	if len(reads) != 1 || reads[0].Err != nil || len(reads[0].Pages) != 1 ||
		len(reads[0].Pages[0].Entries) != 1 || reads[0].Pages[0].Entries[0].Text != text {
		t.Fatalf("want %q, got %+v", text, reads)
	}
}

type memoryEngineCaller func(context.Context, string, any, any) error

func (f memoryEngineCaller) Call(ctx context.Context, method string, params, out any) error {
	return f(ctx, method, params, out)
}

func fixtureMemoryAnswer(out any, text string) error {
	raw, err := json.Marshal(wire.MemoryEntriesResult{Tagged: true, Entries: []wire.MemoryEntry{{ID: "same-id", Text: text, Status: "active"}}})
	*out.(*json.RawMessage) = raw
	return err
}

func TestMemoryEngineSingleDatasetWriter(t *testing.T) {
	h, _ := extensionTestHub(t)
	for _, id := range []string{"qa-primary", "qa-overlay"} {
		installForTest(t, h, memoryEnginePackage(t, id, "v1"))
	}
	primary, overlay := memoryTestBinding(t, h, "qa-primary"), memoryTestBinding(t, h, "qa-overlay")
	primary.Write = true
	cfg := &memoryEngineConfig{Primary: &primary, Supplemental: []memoryEngineBinding{overlay}, MaxBytes: 128}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	cfg.Supplemental[0].Write = true
	if err := cfg.validate(); err == nil {
		t.Fatal("accepted two writers for one dataset")
	}
	cfg.Supplemental[0].Write = false
	raw, err := json.Marshal(map[string]any{"extension_memory_engines": cfg})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "manager.json")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig(t.TempDir(), file)
	if err != nil || loaded.ExtensionMemoryEngines == nil || loaded.ExtensionMemoryEngines.Primary.Dataset != primary.Dataset {
		t.Fatalf("owner config did not load: %v", err)
	}
	h.extensions.memory.replaceEngines(loaded.ExtensionMemoryEngines)
	var called []string
	h.extensions.memory.caller = func(id string) memoryCaller {
		return memoryEngineCaller(func(_ context.Context, method string, params, out any) error {
			called = append(called, id)
			batch := params.(wire.MemoryLedgerFeedbackParams)
			if method != extwire.MethodMemoryLedgerFeedback || batch.Contribution != primary.Contribution {
				return errors.New("wrong feedback target")
			}
			*out.(*json.RawMessage) = json.RawMessage(fmt.Sprintf(`{"batch_id":%q,"accepted":1,"mode":"active"}`, batch.BatchID))
			return nil
		})
	}
	params := validFeedbackParams()
	params.Events[0].OriginSpace = ""
	if _, err := h.MemoryLedgerFeedback(t.Context(), overlay.Extension, params); !errors.Is(err, ErrMemoryProviderMissing) {
		t.Fatalf("overlay received write permission: %v", err)
	}
	if _, err := h.MemoryLedgerFeedback(t.Context(), "", params); err != nil || !slices.Equal(called, []string{primary.Extension}) {
		t.Fatalf("feedback: called %v, err %v", called, err)
	}
	if err := h.extensions.reg.SetEnabled(t.Context(), primary.Extension, false, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.MemoryLedgerFeedback(t.Context(), "", params); !errors.Is(err, ErrMemoryProviderMissing) || len(called) != 1 {
		t.Fatalf("lost writer fell back to the overlay: %v, %v", called, err)
	}
}

func scopedMemoryAnswer(out any, entries ...wire.MemoryEntry) error {
	raw, err := json.Marshal(map[string]any{"contract_version": 2, "dataset_id": "sample", "tagged": true, "has_more": false, "entries": entries})
	*out.(*json.RawMessage) = raw
	return err
}

func TestMemoryEngineGrantDisableAndUninstallCancelReads(t *testing.T) {
	for _, change := range []string{"grant", "disable", "uninstall", "generation"} {
		t.Run(change, func(t *testing.T) {
			h, _ := extensionTestHub(t)
			const id = "qa-memory"
			pkg := memoryEnginePackage(t, id, "v2")
			installForTest(t, h, pkg)
			if err := h.extensions.get(id).proc.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			m := &h.extensions.memory
			binding := memoryTestBinding(t, h, id)
			binding.TimeoutMS = 4000
			cfg := &memoryEngineConfig{Primary: &binding, MaxBytes: binding.MaxBytes}
			m.replaceEngines(cfg)
			var generation atomic.Uint64
			generation.Store(1)
			m.procGen = func(*hubExtension) uint64 { return generation.Load() }
			entered, canceled := make(chan struct{}), make(chan struct{})
			m.caller = func(string) memoryCaller {
				return memoryEngineCaller(func(ctx context.Context, _ string, _, out any) error {
					close(entered)
					<-ctx.Done()
					close(canceled)
					return fixtureMemoryAnswer(out, "late reply")
				})
			}
			bounds := memoryTestBounds()
			bounds.CallTimeout = 4 * time.Second
			done := make(chan []MemorySourceRead, 1)
			go func() { done <- h.MemorySceneReads(t.Context(), bounds, wire.MemoryEntriesParams{}) }()
			waitMemorySignal(t, entered, "provider entry")
			switch change {
			case "grant":
				revoked := binding
				revoked.Spaces = nil
				m.replaceEngines(&memoryEngineConfig{Primary: &revoked, MaxBytes: cfg.MaxBytes})
			case "disable":
				if err := h.extensions.reg.SetEnabled(t.Context(), id, false, "test"); err != nil {
					t.Fatal(err)
				}
			case "uninstall":
				if err := h.extensions.reg.Uninstall(t.Context(), id, true, "test"); err != nil {
					t.Fatal(err)
				}
			case "generation":
				generation.Add(1)
				h.MemorySourcesGeneration()
			}
			waitMemorySignal(t, canceled, "provider cancellation")
			select {
			case reads := <-done:
				if len(reads) != 1 || !errors.Is(reads[0].Err, errMemorySourceChanged) || len(reads[0].Pages) != 0 {
					t.Fatalf("late answer escaped the fence: %+v", reads)
				}
			case <-time.After(time.Second):
				t.Fatal("canceled recall did not finish")
			}
			if change == "uninstall" {
				installForTest(t, h, pkg)
				if reads := h.MemorySceneReads(t.Context(), bounds, wire.MemoryEntriesParams{}); len(reads) != 1 || !errors.Is(reads[0].Err, errMemoryReadNotGranted) {
					t.Fatalf("reinstall reused the old grant: %+v", reads)
				}
			}
		})
	}
}

func waitMemorySignal(t *testing.T, c <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
	}
}

func TestPrimaryMemorySearchBudgetFollowsProviderRank(t *testing.T) {
	read := MemorySourceRead{Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
		{ID: "old-rule", Rank: 900, Standing: true, Status: "active", Text: "old rule"},
		{ID: "decision", Rank: 1000, Status: "active", Text: "decision"},
	}}}}
	used := trimMemoryEngineRead(&read, "", len("decision"), false)
	if used != len("decision") {
		t.Fatalf("read consumed %d bytes", used)
	}
	assertMemoryText(t, []MemorySourceRead{read}, "decision")
}

func TestMemoryEnginePriorityAndBudgetIgnoreCompletionOrder(t *testing.T) {
	h, _ := extensionTestHub(t)
	for _, id := range []string{"qa-primary", "qa-overlay"} {
		installForTest(t, h, memoryEnginePackage(t, id, "v2"))
		if err := h.extensions.get(id).proc.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	primary, overlay := memoryTestBinding(t, h, "qa-primary"), memoryTestBinding(t, h, "qa-overlay")
	primary.MaxBytes, overlay.MaxBytes = 8, 8
	m := &h.extensions.memory
	m.procGen = func(*hubExtension) uint64 { return 1 }
	m.replaceEngines(&memoryEngineConfig{Primary: &primary, Supplemental: []memoryEngineBinding{overlay}, MaxBytes: 13})
	overlayAnswered := make(chan struct{})
	m.caller = func(id string) memoryCaller {
		return memoryEngineCaller(func(ctx context.Context, _ string, _, out any) error {
			var entries []wire.MemoryEntry
			if id == primary.Extension {
				select {
				case <-overlayAnswered:
				case <-ctx.Done():
					return ctx.Err()
				}
				entries = []wire.MemoryEntry{
					{ID: "oversized", Text: "too long for the budget", Status: "active", Rank: 99},
					{ID: "same-id", Text: "primary", Status: "active", Rank: 3},
					{ID: "wrong-space", Text: "x", Status: "active", OriginSpace: "elsewhere", Rank: 99},
				}
			} else {
				entries = []wire.MemoryEntry{
					{ID: "later", Text: "extra", Status: "active"},
					{ID: "same-id", Text: "second", Status: "active", Rank: 3},
				}
				defer close(overlayAnswered)
			}
			return scopedMemoryAnswer(out, entries...)
		})
	}
	bounds := memoryTestBounds()
	bounds.CallTimeout = time.Second
	reads := h.MemorySceneReads(t.Context(), bounds, wire.MemoryEntriesParams{})
	if len(reads) != 2 || reads[0].Extension != primary.Extension || reads[1].Extension != overlay.Extension {
		t.Fatalf("provider ordering: %+v", reads)
	}
	assertMemoryText(t, reads[:1], "primary")
	assertMemoryText(t, reads[1:], "second")
}

func TestMemoryEngineTimeoutBackoffAndHalfOpen(t *testing.T) {
	h, _ := extensionTestHub(t)
	for _, id := range []string{"qa-primary", "qa-overlay"} {
		installForTest(t, h, memoryEnginePackage(t, id, "v2"))
		if err := h.extensions.get(id).proc.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	primary, overlay := memoryTestBinding(t, h, "qa-primary"), memoryTestBinding(t, h, "qa-overlay")
	primary.TimeoutMS = 40
	m := &h.extensions.memory
	m.procGen = func(*hubExtension) uint64 { return 1 }
	m.replaceEngines(&memoryEngineConfig{Primary: &primary, Supplemental: []memoryEngineBinding{overlay}, MaxBytes: 128})
	now := time.Now()
	m.now = func() time.Time { return now }
	var primaryCalls atomic.Int32
	probe, release := make(chan struct{}), make(chan struct{})
	m.caller = func(id string) memoryCaller {
		return memoryEngineCaller(func(ctx context.Context, _ string, _, out any) error {
			if id == overlay.Extension {
				return scopedMemoryAnswer(out, wire.MemoryEntry{ID: "same-id", Text: "available", Status: "active"})
			}
			switch primaryCalls.Add(1) {
			case 1, 2:
				<-ctx.Done()
				return ctx.Err()
			case 3:
				return errors.New("still down")
			case 4:
				close(probe)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return scopedMemoryAnswer(out, wire.MemoryEntry{ID: "same-id", Text: "recovered", Status: "active"})
		})
	}
	bounds := memoryTestBounds()
	bounds.CallTimeout = time.Second
	read := func() []MemorySourceRead {
		return h.MemorySceneReads(t.Context(), bounds, wire.MemoryEntriesParams{})
	}
	for i := 0; i < 2; i++ {
		reads := read()
		if len(reads) != 2 || !errors.Is(reads[0].Err, context.DeadlineExceeded) {
			t.Fatalf("slow provider escaped its timeout: %+v", reads)
		}
		assertMemoryText(t, reads[1:], "available")
	}
	if reads := read(); !errors.Is(reads[0].Err, errMemorySourceBackoff) || primaryCalls.Load() != 2 {
		t.Fatalf("circuit failed to open: %+v, calls=%d", reads, primaryCalls.Load())
	}
	now = now.Add(time.Second)
	if reads := read(); reads[0].Err == nil || primaryCalls.Load() != 3 {
		t.Fatalf("expected failed probe: %+v", reads)
	}
	now = now.Add(time.Second)
	if reads := read(); !errors.Is(reads[0].Err, errMemorySourceBackoff) || primaryCalls.Load() != 3 {
		t.Fatalf("failure did not increase backoff: %+v", reads)
	}
	now = now.Add(time.Second)
	done := make(chan []MemorySourceRead, 1)
	go func() { done <- read() }()
	waitMemorySignal(t, probe, "half-open probe")
	if reads := read(); !errors.Is(reads[0].Err, errMemorySourceBackoff) || primaryCalls.Load() != 4 {
		t.Fatalf("admitted a second half-open probe: %+v", reads)
	}
	close(release)
	assertMemoryText(t, (<-done)[:1], "recovered")
	assertMemoryText(t, read()[:1], "recovered")
}

func TestMemoryPoolRejectsOutOfOrderCacheWrites(t *testing.T) {
	h, _ := extensionTestHub(t)
	installForTest(t, h, memoryEnginePackage(t, "qa-memory", "v1"))
	m := &h.extensions.memory
	m.procGen = func(*hubExtension) uint64 { return 1 }
	var calls atomic.Int32
	first, release := make(chan struct{}), make(chan struct{})
	m.caller = func(string) memoryCaller {
		return memoryEngineCaller(func(ctx context.Context, _ string, _, out any) error {
			if calls.Add(1) == 1 {
				close(first)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
				return fixtureMemoryAnswer(out, "older")
			}
			return fixtureMemoryAnswer(out, "newer")
		})
	}
	bounds := memoryTestBounds()
	bounds.CallTimeout = 3 * time.Second
	done := make(chan []MemorySourceRead, 1)
	go func() { done <- h.MemorySourceReads(t.Context(), bounds) }()
	waitMemorySignal(t, first, "first pool call")
	assertMemoryText(t, h.MemorySourceReads(t.Context(), bounds), "newer")
	close(release)
	assertMemoryText(t, <-done, "older")
	m.mu.Lock()
	m.targetedPending = true
	m.mu.Unlock()
	assertMemoryText(t, h.MemorySourceReads(t.Context(), bounds), "newer")
	if calls.Load() != 2 {
		t.Fatalf("pool reuse unexpectedly made another request: %d", calls.Load())
	}
}

func TestRetiredMemoryReadCannotReplaceCurrentLease(t *testing.T) {
	var tracker memorySourcesTracker
	hp := &hubExtension{}
	key := memorySourceKey{"example", "memory"}
	current, err := tracker.beginRead(key, hp, 2, 1, nil, false, false, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tracker.beginRead(key, hp, 1, 1, nil, false, false, func() bool { return false }); !errors.Is(err, errMemorySourceChanged) {
		t.Fatalf("retired process acquired a lease: %v", err)
	}
	if current.ctx.Err() != nil {
		t.Fatal("retired process canceled the current lease")
	}
}

func TestMemoryEngineRejectsUnexpectedDataset(t *testing.T) {
	capabilities := negotiation.Set{{Name: negotiation.MemoryEntriesContract, Methods: []negotiation.Method{{
		Name: extwire.MethodMemoryEntries, Contribution: "memory", Version: memoryContractVersion,
	}}}}
	calls := 0
	caller := memoryEngineCaller(func(_ context.Context, _ string, _ any, out any) error {
		calls++
		*out.(*json.RawMessage) = json.RawMessage(`{"contract_version":2,"dataset_id":"foreign","entries":[],"has_more":false,"tagged":true}`)
		return nil
	})
	binding := memoryEngineBinding{Contribution: "memory", Dataset: "allowed"}
	var read MemorySourceRead
	readMemoryEngine(t.Context(), caller, capabilities, memoryTestBounds(), binding, memorySceneRead{}, &read)
	if read.Err == nil || len(read.Pages) != 0 || calls != 1 {
		t.Fatalf("wrong dataset admitted or downgraded: %+v, calls=%d", read, calls)
	}
}

func TestPrimaryExcludesLegacyMemoryReads(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx, b := t.Context(), memoryTestBounds()
	for id, mode := range map[string]string{"qa-primary": "v2", "qa-secondary": "v1"} {
		installForTest(t, h, memoryEnginePackage(t, id, mode))
		if err := h.extensions.get(id).proc.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	primary := memoryTestBinding(t, h, "qa-primary")
	other := memoryTestBinding(t, h, "qa-secondary")
	m := &h.extensions.memory
	cfg := &memoryEngineConfig{Supplemental: []memoryEngineBinding{other}, MaxBytes: 256}
	m.replaceEngines(cfg)
	if rows := h.MemorySourceReads(ctx, b); len(rows) != 2 {
		t.Fatalf("missing automatic discovery: %+v", rows)
	} else {
		assertMemoryText(t, rows[1:], "legacy pool")
	}
	m.replaceEngines(&memoryEngineConfig{Primary: &primary, Supplemental: cfg.Supplemental, MaxBytes: 256})
	if rows := h.MemorySourceReads(ctx, b); len(rows) != 0 {
		t.Fatal(rows)
	}
	rows := h.MemorySceneReads(ctx, b, wire.MemoryEntriesParams{Query: "delivery"})
	if len(rows) != 2 || !errors.Is(rows[1].Err, errMemoryReadNotGranted) || len(rows[1].Pages) != 0 {
		t.Fatalf("unscoped read: %+v", rows)
	}
	assertMemoryText(t, rows[:1], "scoped v2 pool")
	for _, method := range []string{extension.MemorySourceRecallMethod, extension.MemorySourceTensionBriefMethod} {
		if _, err := h.extensions.memoryMethodTargets(other.Extension, method); !errors.Is(err, ErrMemoryProviderMissing) {
			t.Fatalf("legacy method %s: %v", method, err)
		}
	}
}

func TestMemoryAudienceAndTopic(t *testing.T) {
	for _, tc := range []struct {
		space, project, scope string
		private               bool
	}{
		{"", "", "owner", true}, {"", "atlas", "worker", false}, {"team", "atlas", "space:team", false}, {"guest-abc", "", "guest:abc", false},
	} {
		p := wire.MemoryEntriesParams{Space: tc.space}
		if tc.project != "" {
			p.Projects = []string{tc.project}
		}
		client := memoryV2Caller{dataset: "example", includeAssistantOnly: tc.private, answerMost: 4096, memoryCaller: memoryEngineCaller(func(_ context.Context, _ string, params, out any) error {
			req := params.(memoryEntriesV2)
			if req.Scope != tc.scope || req.Topic != "" || req.Project != tc.project || req.Space != tc.space || req.Visibility != map[bool]string{true: "private", false: "shared"}[tc.private] {
				t.Fatal(req)
			}
			*out.(*json.RawMessage) = json.RawMessage(`{"contract_version":2,"dataset_id":"example","tagged":true,"entries":[]}`)
			return nil
		})}
		var answer json.RawMessage
		if err := client.Call(t.Context(), extwire.MethodMemoryEntries, p, &answer); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMemoryLabelIsolation(t *testing.T) {
	raw := json.RawMessage(`{"tagged":true,"has_more":false,"entries":[
 {"id":"global","space":"main","visibility":"shared"},
 {"id":"work","project":"atlas","topic":"delivery","visibility":"shared_with_workers"},
 {"id":"elsewhere","project":"other","topic":"atlas","visibility":"shared"},
 {"id":"other-space","space":"team","visibility":"shared"},
 {"id":"private","visibility":"private"},
 {"id":"old","visibility":"assistant_only"},
 {"id":"old-owner","visibility":"owner_only"},
 {"id":"sensitive","categories":["health"],"visibility":"shared"},
 {"id":"unknown","visibility":"future"}]}`)
	for _, tc := range []struct {
		space, project string
		owner          bool
		want           string
	}{
		{"", "atlas", false, "global work"}, {"main", "", false, "global"}, {"", "atlas", true, "global work private old old-owner"}, {"team", "", false, "other-space"},
	} {
		p := wire.MemoryEntriesParams{Space: tc.space}
		if tc.project != "" {
			p.Projects = []string{tc.project}
		}
		page, err := decodeMemoryPage(raw, 4096, nil, &p, tc.owner)
		var ids []string
		for _, entry := range page.Entries {
			if mainSpace(entry.OriginSpace) == mainSpace(tc.space) {
				ids = append(ids, entry.ID)
			}
		}
		if err != nil || strings.Join(ids, " ") != tc.want {
			t.Fatalf("%+v: %v %v", tc, ids, err)
		}
	}
}

func TestLegacyProjectSummaryCannotBecomeShared(t *testing.T) {
	raw := json.RawMessage(`{"tagged":true,"has_more":false,"entries":[
 {"id":"old","source_ref":"project:atlas"},
 {"id":"private","source_ref":"project:atlas","project":"atlas","visibility":"owner_only"},
 {"id":"other","source_ref":"project:other","project":"atlas","visibility":"shared"},
 {"id":"work","source_ref":"project:atlas","project":"atlas","visibility":"shared"}]}`)
	page, err := decodeMemoryPage(raw, 4096, nil, &wire.MemoryEntriesParams{Projects: []string{"atlas"}}, false)
	if err != nil || len(page.Entries) != 1 || page.Entries[0].ID != "work" {
		t.Fatal(page, err)
	}
}

func TestLegacyMemoryPageIgnoresV2Labels(t *testing.T) {
	raw := json.RawMessage(`{"tagged":true,"has_more":false,"entries":[{"id":"a","source_ref":"project:atlas","project":"atlas","space":"blue","origin_space":"main","visibility":"team"},{"id":"b","visibility":["legacy"],"project":true}]}`)
	page, err := memoryPageOf(raw, 4096)
	if err != nil || len(page.Entries) != 2 || page.Entries[0].OriginSpace != "main" {
		t.Fatalf("legacy page: %+v %v", page, err)
	}
}
