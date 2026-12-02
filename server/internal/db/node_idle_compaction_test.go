package db

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

func TestNodeIdleCompactionStateRoundTrip(t *testing.T) {
	d, ctx := open(t), context.Background()
	for _, tc := range []struct {
		name     string
		raw      string
		awaiting bool
	}{
		{"older_node", "", false},
		{"attempted", `{"policy":{"enabled":true,"idle_minutes":30,"context_tokens":300000},"since":"2026-01-02T03:04:05Z","tokens":450000,"attempted":true,"future":{"keep":true}}`, true},
		{"rearmed", `{"policy":{"enabled":false,"idle_minutes":45,"context_tokens":600000},"since":"2026-01-02T04:05:06Z","tokens":90000,"attempted":false}`, false},
		{"cleared", "", true},
		{"null", "null", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := map[string]any{"launcher": "claude", "cwd": "/example/main"}
			if tc.awaiting {
				wire["awaiting_first_message"] = true
			}
			if tc.raw != "" {
				wire["idle_compaction"] = json.RawMessage(tc.raw)
			}
			raw, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			var state NodeSession
			if err := json.Unmarshal(raw, &state); err != nil {
				t.Fatal(err)
			}
			if err := d.PutNodeSession(ctx, "example-machine", "example-main", state); err != nil {
				t.Fatal(err)
			}
			var model json.RawMessage
			if err := d.pool.QueryRow(ctx, `SELECT value FROM settings WHERE key = 'node_model.example-machine.example-main'`).Scan(&model); err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(model, &fields); err != nil {
				t.Fatal(err)
			}
			var want, stored any
			if tc.raw != "" {
				if err := json.Unmarshal([]byte(tc.raw), &want); err != nil {
					t.Fatal(err)
				}
			}
			if len(fields["idle_compaction"]) > 0 {
				if err := json.Unmarshal(fields["idle_compaction"], &stored); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(stored, want) {
				t.Fatalf("stored idle compaction = %s, want %s", fields["idle_compaction"], tc.raw)
			}
			var awaiting bool
			if err := json.Unmarshal(fields["awaiting_first_message"], &awaiting); err != nil {
				t.Fatal(err)
			}
			if awaiting != tc.awaiting {
				t.Fatalf("stored awaiting first message = %v, want %v", awaiting, tc.awaiting)
			}
			sessions, err := d.NodeSessions(ctx, "example-machine")
			if err != nil {
				t.Fatal(err)
			}
			if got := sessions["example-main"].AwaitingFirstMessage; got != tc.awaiting {
				t.Fatalf("loaded awaiting first message = %v, want %v", got, tc.awaiting)
			}
			raw, err = json.Marshal(sessions["example-main"])
			if err != nil {
				t.Fatal(err)
			}
			fields = nil
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			var loaded any
			if len(fields["idle_compaction"]) > 0 {
				if err := json.Unmarshal(fields["idle_compaction"], &loaded); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(loaded, want) {
				t.Fatalf("loaded idle compaction = %s, want %s", fields["idle_compaction"], tc.raw)
			}
			if want == nil && len(fields["idle_compaction"]) > 0 {
				t.Fatal("absent idle compaction must remain omitted on state.load")
			}
		})
	}
}

func TestNodeSessionAgyIdleUncompactableJSONRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"absent", "", ""},
		{"latched", `{"row_updated_at":"2026-11-29T01:00:00Z"}`, `{"row_updated_at":"2026-11-29T01:00:00Z"}`},
		{"zero_updated_at", `{}`, `{}`},
		{"null", "null", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := map[string]any{"launcher": "agy", "cwd": "/example/proj"}
			if tc.raw != "" {
				wire["agy_idle_uncompactable"] = json.RawMessage(tc.raw)
			}
			raw, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			var state NodeSession
			if err := json.Unmarshal(raw, &state); err != nil {
				t.Fatal(err)
			}
			stored := map[string]any{"agy_idle_uncompactable": jsonOrNil(state.AgyIdleUncompactable)}
			modelRaw, err := json.Marshal(stored)
			if err != nil {
				t.Fatal(err)
			}
			var m nodeModel
			if err := json.Unmarshal(modelRaw, &m); err != nil {
				t.Fatal(err)
			}
			got := NodeSession{Launcher: state.Launcher, Cwd: state.Cwd, AgyIdleUncompactable: jsonOrNil(m.AgyIdleUncompactable)}
			outRaw, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(outRaw, &fields); err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if len(fields["agy_idle_uncompactable"]) > 0 {
					t.Fatalf("expected agy_idle_uncompactable omitted, got %s", fields["agy_idle_uncompactable"])
				}
				return
			}
			var gotVal, wantVal any
			if err := json.Unmarshal(fields["agy_idle_uncompactable"], &gotVal); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.want), &wantVal); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(gotVal, wantVal) {
				t.Fatalf("agy_idle_uncompactable = %s, want %s", fields["agy_idle_uncompactable"], tc.want)
			}
		})
	}
}

func TestNodeAgyIdleUncompactableStateRoundTrip(t *testing.T) {
	d, ctx := open(t), context.Background()
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"older_node", ""},
		{"latched", `{"row_updated_at":"2026-11-29T01:00:00Z"}`},
		{"zero_updated_at", `{}`},
		{"cleared", ""},
		{"null", "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := map[string]any{"launcher": "agy", "cwd": "/example/proj"}
			if tc.raw != "" {
				wire["agy_idle_uncompactable"] = json.RawMessage(tc.raw)
			}
			raw, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			var state NodeSession
			if err := json.Unmarshal(raw, &state); err != nil {
				t.Fatal(err)
			}
			if err := d.PutNodeSession(ctx, "example-machine", "example-agy", state); err != nil {
				t.Fatal(err)
			}
			var model json.RawMessage
			if err := d.pool.QueryRow(ctx, `SELECT value FROM settings WHERE key = 'node_model.example-machine.example-agy'`).Scan(&model); err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(model, &fields); err != nil {
				t.Fatal(err)
			}
			var want, stored any
			if tc.raw != "" {
				if err := json.Unmarshal([]byte(tc.raw), &want); err != nil {
					t.Fatal(err)
				}
			}
			if len(fields["agy_idle_uncompactable"]) > 0 {
				if err := json.Unmarshal(fields["agy_idle_uncompactable"], &stored); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(stored, want) {
				t.Fatalf("stored agy_idle_uncompactable = %s, want %s", fields["agy_idle_uncompactable"], tc.raw)
			}
			sessions, err := d.NodeSessions(ctx, "example-machine")
			if err != nil {
				t.Fatal(err)
			}
			got, ok := sessions["example-agy"]
			if !ok {
				t.Fatal("missing node session after PutNodeSession")
			}
			out, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			fields = nil
			if err := json.Unmarshal(out, &fields); err != nil {
				t.Fatal(err)
			}
			var loaded any
			if len(fields["agy_idle_uncompactable"]) > 0 {
				if err := json.Unmarshal(fields["agy_idle_uncompactable"], &loaded); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(loaded, want) {
				t.Fatalf("loaded agy_idle_uncompactable = %s, want %s", fields["agy_idle_uncompactable"], tc.raw)
			}
			if want == nil && len(fields["agy_idle_uncompactable"]) > 0 {
				t.Fatal("absent agy_idle_uncompactable must remain omitted on state.load")
			}
		})
	}
}

func TestNodeAgyIdleRetryStateRoundTrip(t *testing.T) {
	d, ctx := open(t), context.Background()
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"older_node", ""},
		{"latched", `{"last_attempt":"2026-12-01T01:00:00Z","failures":3,"until":"2026-12-03T01:00:00Z","scope":"agy/agy","quota_failures":2,"quota_failed_at":"2026-12-01T01:00:00Z","cooldown_until":"2026-12-01T01:30:00Z","probe_until":"2026-12-01T01:45:00Z","recovered_at":"2026-12-01T01:46:00Z","starts":["2026-12-01T01:00:00Z"]}`},
		{"zero_updated_at", `{}`},
		{"cleared", ""},
		{"null", "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := map[string]any{"launcher": "agy", "cwd": "/example/proj", "guest_room_id": "example-room", "segment_operation": "example-operation"}
			if tc.raw != "" {
				wire["agy_idle_retry"] = json.RawMessage(tc.raw)
			}
			raw, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			var state NodeSession
			if err := json.Unmarshal(raw, &state); err != nil {
				t.Fatal(err)
			}
			if err := d.PutNodeSession(ctx, "example-machine", "example-agy", state); err != nil {
				t.Fatal(err)
			}
			var model json.RawMessage
			if err := d.pool.QueryRow(ctx, `SELECT value FROM settings WHERE key = 'node_model.example-machine.example-agy'`).Scan(&model); err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(model, &fields); err != nil {
				t.Fatal(err)
			}
			var want, stored any
			if tc.raw != "" {
				if err := json.Unmarshal([]byte(tc.raw), &want); err != nil {
					t.Fatal(err)
				}
			}
			if len(fields["agy_idle_retry"]) > 0 {
				if err := json.Unmarshal(fields["agy_idle_retry"], &stored); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(stored, want) {
				t.Fatalf("stored agy_idle_retry = %s, want %s", fields["agy_idle_retry"], tc.raw)
			}
			sessions, err := d.NodeSessions(ctx, "example-machine")
			if err != nil {
				t.Fatal(err)
			}
			got, ok := sessions["example-agy"]
			if !ok {
				t.Fatal("missing node session after PutNodeSession")
			}
			if got.SegmentOperation != "example-operation" {
				t.Fatalf("segment operation lost beside retry state: %q", got.SegmentOperation)
			}
			if got.GuestRoomID != "example-room" {
				t.Fatalf("guest room lost beside retry state: %q", got.GuestRoomID)
			}
			out, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			fields = nil
			if err := json.Unmarshal(out, &fields); err != nil {
				t.Fatal(err)
			}
			var loaded any
			if len(fields["agy_idle_retry"]) > 0 {
				if err := json.Unmarshal(fields["agy_idle_retry"], &loaded); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(loaded, want) {
				t.Fatalf("loaded agy_idle_retry = %s, want %s", fields["agy_idle_retry"], tc.raw)
			}
			if want == nil && len(fields["agy_idle_retry"]) > 0 {
				t.Fatal("absent agy_idle_retry must remain omitted on state.load")
			}
		})
	}
}
