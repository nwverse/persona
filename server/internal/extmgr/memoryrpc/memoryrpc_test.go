package memoryrpc_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extmgr/memoryrpc"
)

func TestParseTensionBriefAndModeCompatibility(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		max     int
		wantErr error
		mode    string
	}{
		{name: "off", raw: `{"mode":"off","analogies":[]}`, mode: "off"},
		{name: "unknown mode", raw: `{"mode":"future-mode","analogies":[]}`, mode: "future-mode"},
		{name: "missing analogies", raw: `{"mode":"off"}`, wantErr: memoryrpc.ErrResponseInvalid},
		{name: "null analogies", raw: `{"mode":"off","analogies":null}`, wantErr: memoryrpc.ErrResponseInvalid},
		{name: "malformed", raw: `{"mode":`, wantErr: memoryrpc.ErrResponseInvalid},
		{name: "trailing value", raw: `{"analogies":[]} {}`, wantErr: memoryrpc.ErrResponseInvalid},
		{name: "not object", raw: `[]`, wantErr: memoryrpc.ErrResponseInvalid},
		{name: "too many refs", raw: `{"analogies":[{"source_refs":["a","b","c","d"]}]}`, wantErr: memoryrpc.ErrResponseInvalid},
		{name: "ref too many bytes", raw: `{"analogies":[{"source_refs":["` + strings.Repeat("x", 129) + `"]}]}`, wantErr: memoryrpc.ErrResponseInvalid},
		{name: "three refs at byte limit", raw: `{"mode":"off","analogies":[{"source_refs":["` + strings.Repeat("x", 128) + `","b","c"]}]}`, mode: "off"},
		{name: "over final max bytes", raw: `{"mode":"off","analogies":[],"warnings":["` + strings.Repeat("x", 1600) + `"]}`, wantErr: memoryrpc.ErrResponseTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			max := tc.max
			if max == 0 {
				max = memoryrpc.BriefDefaultMaxBytes
			}
			result, err := memoryrpc.ParseTensionBrief(json.RawMessage(tc.raw), max)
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

func TestParseRecallValidation(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		wantErr   error
		wantItems int
	}{
		{name: "empty array", raw: `{"items":[],"total_bytes":0}`, wantItems: 0},
		{name: "single item", raw: `{"items":[{"id":"w-1","text":"Inspect state before editing.","status":"active","kind":"workflow_card","task_type":"open_deliberation"}],"total_bytes":48,"trace_id":"t-1"}`, wantItems: 1},
		{name: "missing items", raw: `{"total_bytes":0}`, wantErr: memoryrpc.ErrResponseInvalid},
		{name: "null items", raw: `{"items":null,"total_bytes":0}`, wantErr: memoryrpc.ErrResponseInvalid},
		{name: "negative total bytes", raw: `{"items":[],"total_bytes":-1}`, wantErr: memoryrpc.ErrResponseInvalid},
		{name: "trailing JSON", raw: `{"items":[],"total_bytes":0} {}`, wantErr: memoryrpc.ErrResponseInvalid},
		{name: "oversized response", raw: `{"items":[],"total_bytes":0,"warnings":["` + strings.Repeat("a", memoryrpc.MaxResponseBytes) + `"]}`, wantErr: memoryrpc.ErrResponseTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := memoryrpc.ParseRecall([]byte(tc.raw))
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("got %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Items) != tc.wantItems {
				t.Fatalf("items = %d, want %d", len(got.Items), tc.wantItems)
			}
		})
	}
}

func TestValidateRecallParamsAndBounds(t *testing.T) {
	valid := wire.MemoryRecallParams{
		Trigger:   wire.MemoryRecallTriggerTurnOpen,
		SessionID: "session-1",
		Query:     "synthetic query",
		TaskType:  "personal_affair",
		MaxBytes:  1400,
	}
	if err := memoryrpc.ValidateRecallParams(valid); err != nil {
		t.Fatalf("valid params rejected: %v", err)
	}

	invalidCases := []struct {
		name   string
		params wire.MemoryRecallParams
	}{
		{name: "bad trigger", params: wire.MemoryRecallParams{Trigger: "unknown"}},
		{name: "long session id", params: wire.MemoryRecallParams{Trigger: wire.MemoryRecallTriggerTurnOpen, SessionID: wire.MemoryBriefSessionID(strings.Repeat("s", 129))}},
		{name: "long query", params: wire.MemoryRecallParams{Trigger: wire.MemoryRecallTriggerTurnOpen, Query: strings.Repeat("q", 1025)}},
		{name: "too many tool scopes", params: wire.MemoryRecallParams{Trigger: wire.MemoryRecallTriggerToolError, ToolScopes: make([]string, 9)}},
		{name: "too many exclude ids", params: wire.MemoryRecallParams{Trigger: wire.MemoryRecallTriggerTurnOpen, ExcludeIds: make([]wire.MemoryRecallItemID, 65)}},
		{name: "max bytes below floor", params: wire.MemoryRecallParams{Trigger: wire.MemoryRecallTriggerTurnOpen, MaxBytes: 64}},
		{name: "max bytes above ceiling", params: wire.MemoryRecallParams{Trigger: wire.MemoryRecallTriggerTurnOpen, MaxBytes: 1401}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := memoryrpc.ValidateRecallParams(tc.params); !errors.Is(err, memoryrpc.ErrRequestInvalid) {
				t.Fatalf("got %v, want request_invalid", err)
			}
		})
	}

	if got := memoryrpc.RecallMaxBytes(wire.MemoryRecallTriggerTurnOpen, 0); got != 1400 {
		t.Fatalf("turn_open default max_bytes = %d, want 1400", got)
	}
	if got := memoryrpc.RecallMaxBytes(wire.MemoryRecallTriggerPhaseShift, 0); got != 600 {
		t.Fatalf("phase_shift default max_bytes = %d, want 600", got)
	}
	if got := memoryrpc.RecallMaxBytes(wire.MemoryRecallTriggerToolError, 0); got != 256 {
		t.Fatalf("tool_error default max_bytes = %d, want 256", got)
	}
	if got := memoryrpc.RecallTimeout(wire.MemoryRecallTriggerToolError, 0); got != 150*time.Millisecond {
		t.Fatalf("tool_error default timeout = %s, want 150ms", got)
	}
}
