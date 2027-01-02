package extension

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

func larkChannelManifest(t *testing.T, channels []any) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"manifest_version": 1, "id": "lark", "name": "Lark", "version": "0.1.0",
		"engines": map[string]any{"persona": fmt.Sprintf(">=%d", acceptsMentionsFromBuild), "extension_protocol": 1},
		"runtime": map[string]any{
			"command": map[string]string{"linux-amd64": "lark"}, "rpc": "stdio",
		},
		"activation_events": []string{"on_startup"},
		"contributes":       map[string]any{"channel": channels},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// ChannelAcceptsMentionsFrom parses the channel contribution trust lists from an embedded manifest,
// keyed by channel id, and omits channels that declare none.
func TestChannelAcceptsMentionsFrom(t *testing.T) {
	raw := larkChannelManifest(t, []any{
		map[string]any{"id": "feishu", "name": "Lark", "kind": "im",
			"accepts_mentions_from": []string{"larkx"}, "capabilities": map[string]any{}},
		map[string]any{"id": "other", "name": "Other", "kind": "im", "capabilities": map[string]any{}},
	})
	got, err := ChannelAcceptsMentionsFrom(raw)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string][]string{"feishu": {"larkx"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("map = %#v, want %#v", got, want)
	}

	// The returned slices are independent copies.
	got["feishu"][0] = "mutated"
	again, err := ChannelAcceptsMentionsFrom(raw)
	if err != nil {
		t.Fatal(err)
	}
	if again["feishu"][0] != "larkx" {
		t.Fatalf("the helper aliased its parsed manifest: %#v", again)
	}

	// A valid manifest without any channel contribution yields an empty, non-nil map.
	emptyRaw, err := json.Marshal(map[string]any{
		"manifest_version": 1, "id": "x", "name": "X", "version": "1.0.0",
		"engines": map[string]any{"extension_protocol": 1},
		"runtime": map[string]any{
			"command": map[string]string{"linux-amd64": "x"}, "rpc": "stdio",
		},
		"activation_events": []string{"on_startup"},
		"contributes": map[string]any{
			"ui": []any{map[string]any{"id": "status", "title": "Status", "placement": "extension_page"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	empty, err := ChannelAcceptsMentionsFrom(emptyRaw)
	if err != nil {
		t.Fatal(err)
	}
	if len(empty) != 0 {
		t.Fatalf("expected no channels, got %#v", empty)
	}

	// Invalid JSON is reported, not silently ignored.
	if _, err := ChannelAcceptsMentionsFrom([]byte(`{not json`)); err == nil {
		t.Fatal("invalid manifest accepted")
	}
}
