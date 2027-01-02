package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAntigravityCompletedStepProxyToolsAndEstimate(t *testing.T) {
	st := map[string]any{"file": "file-hash"}
	sink := newUpsertSink()

	ParseAntigravity(map[string]any{
		"type":          "PLANNER_RESPONSE",
		"status":        "DONE",
		"step_index":    7,
		"created_at":    isoSec(0, 0),
		"model":         "sample-model-high",
		"output_tokens": 123,
		"thinking":      "visible plan",
		"tool_calls":    []any{map[string]any{"name": "One"}, map[string]any{"name": "Two"}},
	}, st, sink.emit)

	ParseAntigravity(map[string]any{
		"type":       "GENERIC",
		"status":     "DONE",
		"created_at": isoSec(5, 0),
	}, st, sink.emit)

	if len(sink.rows) != 1 {
		t.Fatalf("expected 1 upserted row, got %d", len(sink.rows))
	}
	row := sink.orderedRows()[0]
	if row.Model != "sample-model" || row.Effort != "high" || row.At != 1767225600000 {
		t.Fatalf("unexpected row metadata: %+v", row)
	}
	c := row.Counters
	if c.Steps != 1 || c.OutN != 1 || c.Out != 123 || c.VisibleN != 1 || c.Visible != 1 ||
		c.ReasonEstN != 1 || c.ReasonEst != 3 ||
		c.ToolN != 1 || c.Tools != 2 || c.ToolSteps != 1 || c.Multi != 1 || c.Peak != 2 ||
		c.EstimateN != 1 || c.EstimateTokens != 123 || c.EstimateMs != 5000 ||
		c.ReasonN != 0 {
		t.Fatalf("unexpected antigravity counters: %+v", c)
	}
}

func TestAntigravityOmittedThinkingCanceledUserIdleAndTerminalNoIdle(t *testing.T) {
	t.Run("omitted thinking and tools stay in denominator", func(t *testing.T) {
		st := map[string]any{"file": "file-hash"}
		sink := newUpsertSink()
		ParseAntigravity(map[string]any{
			"type":          "PLANNER_RESPONSE",
			"status":        "DONE",
			"step_index":    1,
			"created_at":    isoSec(0, 0),
			"model":         "sample-model-xhigh",
			"output_tokens": 0,
		}, st, sink.emit)
		row := sink.orderedRows()[0]
		if row.Model != "sample-model" || row.Effort != "xhigh" {
			t.Fatalf("unexpected effort split: %s / %s", row.Model, row.Effort)
		}
		c := row.Counters
		if c.VisibleN != 1 || c.Visible != 0 || c.ToolN != 1 || c.Tools != 0 || c.ToolSteps != 0 || c.Multi != 0 || c.Peak != 0 || c.Out != 0 {
			t.Fatalf("unexpected counters: %+v", c)
		}
	})

	t.Run("canceled excluded and user idle not estimated", func(t *testing.T) {
		st := map[string]any{"file": "file-hash"}
		sink := newUpsertSink()
		ParseAntigravity(map[string]any{
			"type":          "PLANNER_RESPONSE",
			"status":        "CANCELED",
			"step_index":    2,
			"created_at":    isoSec(0, 0),
			"model":         "sample-model-high",
			"output_tokens": 9,
			"tool_calls":    []any{},
		}, st, sink.emit)
		if len(sink.rows) != 0 {
			t.Fatalf("canceled record must be excluded")
		}

		ParseAntigravity(map[string]any{
			"type":          "PLANNER_RESPONSE",
			"status":        "DONE",
			"step_index":    3,
			"created_at":    isoSec(10, 0),
			"model":         "sample-model-high",
			"output_tokens": 10,
			"tool_calls":    []any{map[string]any{"name": "Tool"}},
		}, st, sink.emit)
		ParseAntigravity(map[string]any{
			"type":       "USER_INPUT",
			"source":     "USER_EXPLICIT",
			"status":     "DONE",
			"created_at": isoSec(40, 0),
		}, st, sink.emit)
		if sink.orderedRows()[0].Counters.EstimateN != 0 {
			t.Fatalf("user idle gap must not be counted as estimate")
		}
	})

	t.Run("terminal response without tool_calls does not absorb idle time", func(t *testing.T) {
		st := map[string]any{"file": "a"}
		sink := newUpsertSink()
		ParseAntigravity(map[string]any{
			"type":       "PLANNER_RESPONSE",
			"model":      "model-high",
			"step_index": 3,
			"status":     "completed",
			"created_at": isoSec(1, 0),
			"usage":      map[string]any{"output_tokens": 400},
		}, st, sink.emit)
		ParseAntigravity(map[string]any{
			"type":       "GENERIC",
			"created_at": isoSec(55, 0),
		}, st, sink.emit)
		c := sink.orderedRows()[0].Counters
		if c.Out != 400 || c.EstimateMs != 0 {
			t.Fatalf("expected out=400 without estimate_ms, got %+v", c)
		}
	})

	t.Run("same step dedupes key", func(t *testing.T) {
		st := map[string]any{"file": "file-hash"}
		sink := newUpsertSink()
		rec := map[string]any{
			"type":          "PLANNER_RESPONSE",
			"status":        "DONE",
			"step_index":    4,
			"created_at":    isoSec(0, 0),
			"model":         "sample-model-low",
			"output_tokens": 1,
		}
		ParseAntigravity(rec, st, sink.emit)
		ParseAntigravity(rec, st, sink.emit)
		if len(sink.keys) != 2 || len(sink.rows) != 1 {
			t.Fatalf("expected 2 emits collapsing into 1 key, got %d keys / %d rows", len(sink.keys), len(sink.rows))
		}
	})
}

func TestAntigravityCortexEnumPrefixesAndFinishedStatus(t *testing.T) {
	cases := []struct {
		name   string
		typ    any
		status any
		want   int
	}{
		{"prefixed type and done", "CORTEX_STEP_TYPE_PLANNER_RESPONSE", "CORTEX_STEP_STATUS_DONE", 1},
		{"prefixed type and finished", "CORTEX_STEP_TYPE_PLANNER_RESPONSE", "CORTEX_STEP_STATUS_FINISHED", 1},
		{"bare finished", "PLANNER_RESPONSE", "FINISHED", 1},
		{"bare completed", "PLANNER_RESPONSE", "completed", 1},
		{"empty status", "PLANNER_RESPONSE", "", 1},
		{"missing status", "PLANNER_RESPONSE", nil, 1},
		{"prefixed running excluded", "CORTEX_STEP_TYPE_PLANNER_RESPONSE", "CORTEX_STEP_STATUS_RUNNING", 0},
		{"bare running excluded", "PLANNER_RESPONSE", "RUNNING", 0},
		{"prefixed error excluded", "CORTEX_STEP_TYPE_PLANNER_RESPONSE", "CORTEX_STEP_STATUS_ERROR", 0},
		{"unrelated prefixed type excluded", "CORTEX_STEP_TYPE_CHECKPOINT", "CORTEX_STEP_STATUS_DONE", 0},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := map[string]any{"file": "file-hash"}
			sink := newUpsertSink()
			ParseAntigravity(map[string]any{
				"type":          tc.typ,
				"status":        tc.status,
				"step_index":    i,
				"created_at":    isoSec(0, 0),
				"model":         "sample-model-high",
				"output_tokens": 12,
			}, st, sink.emit)
			if len(sink.rows) != tc.want {
				t.Fatalf("expected %d rows, got %d", tc.want, len(sink.rows))
			}
		})
	}
}

func TestAntigravityThinkingTokenEstimation(t *testing.T) {
	t.Run("mixed CJK and Latin thinking estimates tokens without polluting ReasonN", func(t *testing.T) {
		st := map[string]any{"file": "file-hash"}
		sink := newUpsertSink()
		// 3 CJK runes (3/1.5 = 2.0) + 4 ASCII runes (4/4 = 1.0) => ceil(3.0) = 3.
		ParseAntigravity(map[string]any{
			"type":          "PLANNER_RESPONSE",
			"status":        "DONE",
			"step_index":    10,
			"created_at":    isoSec(0, 0),
			"model":         "sample-model-high",
			"output_tokens": 50,
			"thinking":      "思考中abcd",
		}, st, sink.emit)
		c := sink.orderedRows()[0].Counters
		if c.VisibleN != 1 || c.Visible != 1 || c.ReasonEstN != 1 || c.ReasonEst != 3 || c.ReasonN != 0 {
			t.Fatalf("unexpected mixed estimation counters: %+v", c)
		}
	})

	t.Run("whitespace-only thinking yields zero visible and zero estimate", func(t *testing.T) {
		st := map[string]any{"file": "file-hash"}
		sink := newUpsertSink()
		ParseAntigravity(map[string]any{
			"type":          "PLANNER_RESPONSE",
			"status":        "DONE",
			"step_index":    11,
			"created_at":    isoSec(1, 0),
			"model":         "sample-model-low",
			"output_tokens": 10,
			"thinking":      "   \n\t  ",
		}, st, sink.emit)
		c := sink.orderedRows()[0].Counters
		if c.VisibleN != 1 || c.Visible != 0 || c.ReasonEstN != 0 || c.ReasonEst != 0 || c.ReasonN != 0 {
			t.Fatalf("unexpected whitespace counters: %+v", c)
		}
	})
}

func TestAntigravityFailedPlannerWithDoneStatusExcluded(t *testing.T) {
	t.Run("done planner response with error or turn_error does not emit step or arm pending", func(t *testing.T) {
		cases := []struct {
			name string
			rec  map[string]any
		}{
			{
				name: "string error quota exceeded",
				rec: map[string]any{
					"type":          "PLANNER_RESPONSE",
					"status":        "DONE",
					"step_index":    20,
					"created_at":    isoSec(1, 0),
					"model":         "quota-model-high",
					"output_tokens": 444,
					"thinking":      "partial reasoning",
					"error":         "quota exceeded",
					"tool_calls":    []any{map[string]any{"name": "ToolA"}},
				},
			},
			{
				name: "cortex prefixed done with generation error",
				rec: map[string]any{
					"type":          "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
					"status":        "CORTEX_STEP_STATUS_DONE",
					"step_index":    21,
					"created_at":    isoSec(2, 0),
					"model":         "failed-model-medium",
					"output_tokens": 120,
					"error":         "generation failed",
				},
			},
			{
				name: "structured error object",
				rec: map[string]any{
					"type":          "PLANNER_RESPONSE",
					"status":        "DONE",
					"step_index":    22,
					"created_at":    isoSec(3, 0),
					"model":         "verify-model-high",
					"output_tokens": 50,
					"error":         map[string]any{"turn_error": "verification required", "turn_error_kind": "user"},
				},
			},
			{
				name: "structured turn_error object",
				rec: map[string]any{
					"type":          "PLANNER_RESPONSE",
					"status":        "DONE",
					"step_index":    23,
					"created_at":    isoSec(4, 0),
					"model":         "ratelimit-model-high",
					"output_tokens": 30,
					"turn_error":    map[string]any{"turn_error": "rate limit exceeded", "turn_error_kind": "user"},
				},
			},
			{
				name: "string turn_error field",
				rec: map[string]any{
					"type":          "PLANNER_RESPONSE",
					"status":        "DONE",
					"step_index":    24,
					"created_at":    isoSec(5, 0),
					"model":         "ratelimit-model-low",
					"output_tokens": 20,
					"turn_error":    "request aborted",
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				st := map[string]any{"file": "file-hash"}
				sink := newUpsertSink()
				ParseAntigravity(tc.rec, st, sink.emit)
				// Follow with a normal GENERIC step to prove agy_pending was never armed.
				ParseAntigravity(map[string]any{
					"type":       "GENERIC",
					"status":     "DONE",
					"created_at": isoSec(10, 0),
				}, st, sink.emit)
				if len(sink.rows) != 0 {
					t.Fatalf("failed PLANNER_RESPONSE polluted telemetry: %+v", sink.orderedRows())
				}
				if _, armed := st["agy_pending"]; armed {
					t.Fatalf("failed PLANNER_RESPONSE must not arm agy_pending")
				}
			})
		}
	})

	t.Run("empty or success-flag error payloads remain accepted and preserve pending TPS", func(t *testing.T) {
		benignCases := []struct {
			name    string
			errVal  any
			turnVal any
		}{
			{"empty string", "", nil},
			{"whitespace string", "   \t\n", nil},
			{"null error", nil, nil},
			{"empty object", map[string]any{}, nil},
			{"zero numeric code", map[string]any{"code": 0}, nil},
			{"zero json number code with empty message", map[string]any{"code": json.Number("0"), "message": ""}, nil},
			{"ok true flag", map[string]any{"ok": true}, nil},
			{"success true flag", map[string]any{"success": true}, nil},
			{"succeeded true flag", map[string]any{"succeeded": true}, nil},
			{"ok true with zero code and empty details", map[string]any{"ok": true, "code": 0, "message": "", "details": []any{}}, nil},
			{"nested ok true flag", map[string]any{"result": map[string]any{"ok": true}}, nil},
			{"ok status and code strings", map[string]any{"status": "OK", "code": "OK"}, nil},
			{"turn_error with empty text and false flags", nil, map[string]any{"turn_error": "", "turn_error_after_work": false}},
			{"turn_error with success true flag", nil, map[string]any{"success": true}},
		}

		for i, tc := range benignCases {
			t.Run(tc.name, func(t *testing.T) {
				st := map[string]any{"file": "file-hash"}
				sink := newUpsertSink()

				// Arm agy_pending on step 1 to verify the subsequent step with a benign
				// error envelope neither drops itself nor clears step 1's TPS estimate.
				ParseAntigravity(map[string]any{
					"type":          "PLANNER_RESPONSE",
					"status":        "DONE",
					"step_index":    100 + i*2,
					"created_at":    isoSec(1, 0),
					"model":         "sample-model-high",
					"output_tokens": 100,
					"tool_calls":    []any{map[string]any{"name": "Read"}},
				}, st, sink.emit)

				rec2 := map[string]any{
					"type":          "PLANNER_RESPONSE",
					"status":        "DONE",
					"step_index":    101 + i*2,
					"created_at":    isoSec(6, 0),
					"model":         "sample-model-high",
					"output_tokens": 80,
				}
				if tc.errVal != nil {
					rec2["error"] = tc.errVal
				}
				if tc.turnVal != nil {
					rec2["turn_error"] = tc.turnVal
				}
				ParseAntigravity(rec2, st, sink.emit)

				rows := sink.orderedRows()
				if len(rows) != 2 {
					t.Fatalf("benign payload should keep both steps, got %d rows: %+v", len(rows), rows)
				}
				if rows[0].Counters.EstimateN != 1 || rows[0].Counters.EstimateMs != 5000 || rows[0].Counters.EstimateTokens != 100 {
					t.Fatalf("benign payload cleared prior step TPS estimate: %+v", rows[0].Counters)
				}
				if rows[1].Counters.Steps != 1 || rows[1].Counters.Out != 80 {
					t.Fatalf("benign payload dropped or altered current step: %+v", rows[1].Counters)
				}
			})
		}
	})

	t.Run("explicit failure flags and non-zero error details remain excluded and block pending TPS", func(t *testing.T) {
		failureCases := []struct {
			name    string
			errVal  any
			turnVal any
		}{
			{"ok false flag", map[string]any{"ok": false}, nil},
			{"success false flag", map[string]any{"success": false}, nil},
			{"succeeded false flag", map[string]any{"succeeded": false}, nil},
			{"nested ok false flag", map[string]any{"result": map[string]any{"ok": false}}, nil},
			{"ok true overridden by non-zero code", map[string]any{"ok": true, "code": 500}, nil},
			{"ok true overridden by non-empty message", map[string]any{"ok": true, "message": "upstream timeout"}, nil},
			{"failed true flag", map[string]any{"failed": true}, nil},
			{"is_error true flag", map[string]any{"is_error": true}, nil},
			{"non-zero json number code", map[string]any{"code": json.Number("429")}, nil},
			{"top-level boolean true error", true, nil},
			{"turn_error ok false", nil, map[string]any{"ok": false}},
		}

		for i, tc := range failureCases {
			t.Run(tc.name, func(t *testing.T) {
				st := map[string]any{"file": "file-hash"}
				sink := newUpsertSink()

				ParseAntigravity(map[string]any{
					"type":          "PLANNER_RESPONSE",
					"status":        "DONE",
					"step_index":    200 + i*2,
					"created_at":    isoSec(1, 0),
					"model":         "sample-model-high",
					"output_tokens": 100,
					"tool_calls":    []any{map[string]any{"name": "Read"}},
				}, st, sink.emit)

				failedRec := map[string]any{
					"type":          "PLANNER_RESPONSE",
					"status":        "DONE",
					"step_index":    201 + i*2,
					"created_at":    isoSec(9, 0),
					"model":         "quota-model-high",
					"output_tokens": 55,
					"tool_calls":    []any{map[string]any{"name": "Write"}},
				}
				if tc.errVal != nil {
					failedRec["error"] = tc.errVal
				}
				if tc.turnVal != nil {
					failedRec["turn_error"] = tc.turnVal
				}
				ParseAntigravity(failedRec, st, sink.emit)

				rows := sink.orderedRows()
				if len(rows) != 1 {
					t.Fatalf("failure payload must be excluded, got %d rows: %+v", len(rows), rows)
				}
				if rows[0].Counters.EstimateN != 0 || rows[0].Counters.EstimateMs != 0 {
					t.Fatalf("failure payload must block prior step TPS estimate: %+v", rows[0].Counters)
				}
				if _, armed := st["agy_pending"]; armed {
					t.Fatalf("failure payload must not arm agy_pending")
				}
			})
		}
	})

	t.Run("failed planner response blocks pending TPS estimate while generic tool error preserves it", func(t *testing.T) {
		// Case 1: valid planner step followed by a failed DONE planner step must not emit TPS estimate.
		stFailed := map[string]any{"file": "file-hash"}
		sinkFailed := newUpsertSink()
		ParseAntigravity(map[string]any{
			"type":          "PLANNER_RESPONSE",
			"status":        "DONE",
			"step_index":    40,
			"created_at":    isoSec(1, 0),
			"model":         "sample-model-high",
			"output_tokens": 100,
			"thinking":      "checking status",
			"tool_calls":    []any{map[string]any{"name": "Run"}},
		}, stFailed, sinkFailed.emit)
		ParseAntigravity(map[string]any{
			"type":          "PLANNER_RESPONSE",
			"status":        "DONE",
			"step_index":    41,
			"created_at":    isoSec(11, 0),
			"model":         "sample-model-high",
			"output_tokens": 5,
			"error":         "upstream timeout",
		}, stFailed, sinkFailed.emit)
		if len(sinkFailed.rows) != 1 {
			t.Fatalf("expected only the initial valid step, got %d rows", len(sinkFailed.rows))
		}
		if c := sinkFailed.orderedRows()[0].Counters; c.EstimateN != 0 || c.EstimateMs != 0 {
			t.Fatalf("failed PLANNER_RESPONSE must not close pending TPS estimate: %+v", c)
		}

		// Case 2: valid planner step followed by GENERIC tool output with a command error still records step TPS.
		stToolErr := map[string]any{"file": "file-hash"}
		sinkToolErr := newUpsertSink()
		ParseAntigravity(map[string]any{
			"type":          "PLANNER_RESPONSE",
			"status":        "DONE",
			"step_index":    50,
			"created_at":    isoSec(1, 0),
			"model":         "sample-model-high",
			"output_tokens": 100,
			"tool_calls":    []any{map[string]any{"name": "Run"}},
		}, stToolErr, sinkToolErr.emit)
		ParseAntigravity(map[string]any{
			"type":       "GENERIC",
			"status":     "DONE",
			"created_at": isoSec(6, 0),
			"error":      "command exited with status 1",
		}, stToolErr, sinkToolErr.emit)
		if c := sinkToolErr.orderedRows()[0].Counters; c.EstimateN != 1 || c.EstimateMs != 5000 {
			t.Fatalf("GENERIC tool output error should still preserve completed planner step TPS: %+v", c)
		}
	})

	t.Run("cortex prefixed user explicit source blocks pending idle estimate", func(t *testing.T) {
		st := map[string]any{"file": "file-hash"}
		sink := newUpsertSink()
		ParseAntigravity(map[string]any{
			"type":          "PLANNER_RESPONSE",
			"status":        "DONE",
			"step_index":    60,
			"created_at":    isoSec(1, 0),
			"model":         "sample-model-high",
			"output_tokens": 100,
			"tool_calls":    []any{map[string]any{"name": "Ask"}},
		}, st, sink.emit)
		ParseAntigravity(map[string]any{
			"type":       "GENERIC",
			"source":     "CORTEX_STEP_SOURCE_USER_EXPLICIT",
			"status":     "DONE",
			"created_at": isoSec(45, 0),
		}, st, sink.emit)
		if c := sink.orderedRows()[0].Counters; c.EstimateN != 0 || c.EstimateMs != 0 {
			t.Fatalf("CORTEX_STEP_SOURCE_USER_EXPLICIT idle gap must not produce estimate: %+v", c)
		}
	})
}

func TestAntigravityScannerExcludesFailedDonePlannerConcurrently(t *testing.T) {
	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	home := t.TempDir()
	agyPath := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv-err", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(agyPath), 0o700); err != nil {
		t.Fatalf("mkdir agy: %v", err)
	}
	lines := []string{
		`{"type":"PLANNER_RESPONSE","status":"DONE","step_index":1,"created_at":"2026-12-27T12:00:00Z","model":"sample-model-high","output_tokens":200,"thinking":"valid plan","tool_calls":[{"name":"Read"}]}`,
		`{"type":"GENERIC","status":"DONE","step_index":2,"created_at":"2026-12-27T12:00:04Z"}`,
		`{"type":"PLANNER_RESPONSE","status":"DONE","error":"quota exceeded","step_index":3,"created_at":"2026-12-27T12:00:10Z","model":"quota-model-high","output_tokens":444,"thinking":"aborted thought"}`,
		`{"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","turn_error":{"turn_error":"rate limit exceeded"},"step_index":4,"created_at":"2026-12-27T12:00:15Z","model":"quota-model-low","output_tokens":50}`,
	}
	if err := os.WriteFile(agyPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}
	_ = os.Chtimes(agyPath, now, now)

	w := newNodeWorker(home, filepath.Join(t.TempDir(), "node-agy"), configSpec{Timezone: "UTC"})
	w.now = func() time.Time { return now }

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			method := "sync"
			if idx%2 == 1 {
				method = "snapshot"
			}
			res, err := w.rpc(context.Background(), method, []byte(`{"timezone":"UTC"}`))
			if err != nil {
				t.Errorf("rpc(%s): %v", method, err)
				return
			}
			snap := res.(*Snapshot)
			if len(snap.Rows) != 1 {
				t.Errorf("rpc(%s) rows = %+v, want only 1 valid row", method, snap.Rows)
				return
			}
			r := snap.Rows[0]
			if r.Model != "sample-model" || r.Effort != "high" || r.Steps != 1 || r.Out != 200 || r.EstimateN != 1 || r.EstimateMs != 4000 {
				t.Errorf("rpc(%s) unexpected row: %+v", method, r)
			}
		}(g)
	}
	wg.Wait()
}
