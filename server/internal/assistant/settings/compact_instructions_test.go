package settings

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type compactStore struct{ values map[string]any }

func (s *compactStore) Setting(_ context.Context, key string, out any) (bool, error) {
	v, ok := s.values[key]
	if !ok {
		return false, nil
	}
	switch p := out.(type) {
	case *string:
		if sv, ok := v.(string); ok {
			*p = sv
			return true, nil
		}
	case *int:
		if iv, ok := v.(int); ok {
			*p = iv
			return true, nil
		}
	}
	// Mirror db.DB.Setting's JSON decode for blob-shaped targets.
	raw, err := json.Marshal(v)
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return false, err
	}
	return true, nil
}

func (s *compactStore) PutSetting(_ context.Context, key string, value any) error {
	s.values[key] = value
	return nil
}

func TestCompactReadDefaults(t *testing.T) {
	v := ReadCompact(context.Background(), &compactStore{values: map[string]any{}})
	if v.Mode != CompactInstructionsModeDefault || v.Custom != "" {
		t.Fatalf("bad defaults: %+v", v)
	}
	if got := ReadCompact(context.Background(), nil); got.Mode != "default" || got.Custom != "" {
		t.Fatalf("nil store must yield defaults: %+v", got)
	}
	got := CompactInstructions(context.Background(), &compactStore{values: map[string]any{}})
	if got == nil || *got != "" {
		t.Fatalf("default compact instructions = %v, want non-nil empty string", got)
	}
}

func TestCompactPrepareAndPersist(t *testing.T) {
	ctx := context.Background()
	st := &compactStore{values: map[string]any{}}

	mode, err := PrepareCompactSet(ctx, st, CompactInstructionsModeKey, json.RawMessage(`"none"`))
	if err != nil || !mode.changed || mode.after != "none" {
		t.Fatalf("prepare mode: %+v err=%v", mode, err)
	}
	if err := PersistCompactSet(ctx, st, mode); err != nil {
		t.Fatal(err)
	}
	if got := ReadCompact(ctx, st).Mode; got != "none" {
		t.Fatalf("persisted mode=%q", got)
	}

	if _, err := PrepareCompactSet(ctx, st, CompactInstructionsModeKey, json.RawMessage(`"bogus"`)); err == nil {
		t.Fatal("bogus mode must be rejected")
	}
	if _, err := PrepareCompactSet(ctx, st, RetiredCompactSummaryMaxBytesKey, json.RawMessage(`4096`)); err == nil {
		t.Fatal("retired key must not be prepared as an active write")
	}
	custom, err := PrepareCompactSet(ctx, st, CompactInstructionsCustomKey, json.RawMessage(`"  RULE  "`))
	if err != nil || custom.After() != "RULE" {
		t.Fatalf("custom trim: %+v err=%v", custom, err)
	}
}

func TestCompactReadLegacyBlobFallback(t *testing.T) {
	// Only the old monolithic assistant blob carries the choice: it must still read back as none.
	st := &compactStore{values: map[string]any{
		"assistant": map[string]any{"compact_instructions_mode": "none"},
	}}
	if got := ReadCompact(context.Background(), st); got.Mode != CompactInstructionsModeNone {
		t.Fatalf("legacy-only mode = %q, want none (full %+v)", got.Mode, got)
	}
}

func TestCompactReadNewKeyWinsOverLegacyBlob(t *testing.T) {
	st := &compactStore{values: map[string]any{
		CompactInstructionsModeKey: "custom",
		"assistant":                map[string]any{"compact_instructions_mode": "none"},
	}}
	if got := ReadCompact(context.Background(), st); got.Mode != CompactInstructionsModeCustom {
		t.Fatalf("new key mode = %q, want custom", got.Mode)
	}
}

func TestCompactReadLegacyBlobIgnoresRetiredMaxBytes(t *testing.T) {
	st := &compactStore{values: map[string]any{
		RetiredCompactSummaryMaxBytesKey: 2048,
		"assistant": map[string]any{
			"compact_instructions_mode":   "custom",
			"compact_instructions_custom": "use my rules",
			"compact_summary_max_bytes":   8192,
		},
	}}
	got := ReadCompact(context.Background(), st)
	if got.Mode != "custom" || got.Custom != "use my rules" {
		t.Fatalf("legacy fields not read: %+v", got)
	}

	stDefault := &compactStore{values: map[string]any{
		RetiredCompactSummaryMaxBytesKey: 4096,
		"assistant":                      map[string]any{"compact_summary_max_bytes": 16384},
	}}
	if ptr := CompactInstructions(context.Background(), stDefault); ptr == nil || *ptr != "" {
		t.Fatalf("stored size ceiling must have no effect, got %v", ptr)
	}
}

func TestCompactModesDelivery(t *testing.T) {
	for mode, want := range map[string]string{"": "", "default": "", "none": "", "custom": "owner text"} {
		st := &compactStore{values: map[string]any{CompactInstructionsModeKey: mode, CompactInstructionsCustomKey: "owner text"}}
		got := CompactInstructions(t.Context(), st)
		if got == nil || *got != want {
			t.Fatalf("mode %q: got %v want %q", mode, got, want)
		}
	}
}

func TestRetiredCompactSummaryMaxBytesToolNoError(t *testing.T) {
	cases := []struct {
		lang       i18n.Lang
		wantSubstr string
	}{
		{lang: i18n.En, wantSubstr: "retired"},
		{lang: i18n.ZhHans, wantSubstr: "已停用"},
		{lang: i18n.Ja, wantSubstr: "廃止"},
	}

	req, isBatch, err := ParseBatchRequest(json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.compact_summary_max_bytes","value":8192}]}`))
	if err != nil || !isBatch {
		t.Fatalf("ParseBatchRequest = (%v, %v)", isBatch, err)
	}
	hooks := NewBatchHooks(nil, nil, nil, nil, nil, nil, func(context.Context, string, string, json.RawMessage, i18n.Lang) (PreparedSetting, error) {
		t.Fatal("retired key should not reach prepareSetting")
		return PreparedSetting{}, nil
	})

	for _, tc := range cases {
		t.Run(string(tc.lang), func(t *testing.T) {
			want := i18n.T(tc.lang, "assistant-settings_tool.retired_compact_summary_max_bytes")
			if !strings.Contains(want, tc.wantSubstr) {
				t.Fatalf("localized retired notice for %s = %q, want substring %q", tc.lang, want, tc.wantSubstr)
			}

			h := &catalogHost{FakeBase: platformtest.NewBase(t)}
			h.SetHello(assistantwire.Hello{Locale: string(tc.lang)})

			for _, raw := range []string{
				`{"action":"get","key":"assistant.compact_summary_max_bytes"}`,
				`{"action":"set","key":"assistant.compact_summary_max_bytes","value":8192}`,
			} {
				res := RunTool(t.Context(), h, assistantwire.ToolCall{Name: ToolName}, json.RawMessage(raw),
					func(context.Context, assistantwire.ToolCall, BatchRequest) proto.ToolResult {
						t.Fatal("single call unexpectedly entered batch")
						return proto.ToolResult{}
					},
					func(context.Context, assistantwire.ToolCall, ToolInput) (proto.ToolResult, bool) {
						t.Fatal("retired key should not reach managed setter")
						return proto.ToolResult{}, false
					},
				)
				if res.IsError || len(res.Content) == 0 || res.Content[0].Text != want {
					t.Fatalf("%s (%s) => %+v, want non-error %q", raw, tc.lang, res, want)
				}
			}

			plan, err := PrepareBatch(t.Context(), req, tc.lang, hooks)
			if err != nil || len(plan.entries) != 0 || len(plan.skipped) != 1 || plan.skipped[0] != want {
				t.Fatalf("PrepareBatch (%s) = (%+v, %v), want 0 entries and 1 skip %q", tc.lang, plan, err, want)
			}
		})
	}
}
