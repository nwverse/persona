package reworkescalation

import (
	"encoding/json"
	"testing"
)

func TestParseDefaultsOff(t *testing.T) {
	for _, raw := range [][]byte{nil, []byte(""), []byte("null")} {
		cfg, err := Parse(raw)
		if err != nil {
			t.Fatalf("Parse(%q): %v", raw, err)
		}
		if cfg.Enabled() {
			t.Fatal("master switch must default off")
		}
		if !cfg.IdleFailure() || cfg.TopAction() != TopRetryTop {
			t.Fatalf("unexpected defaults: idle=%v top=%s", cfg.IdleFailure(), cfg.TopAction())
		}
		if got := cfg.Ladder("dev"); len(got) != 3 || got[0] != ActionRetry || got[1] != ActionNext || got[2] != ActionStay {
			t.Fatalf("default ladder = %v", got)
		}
		if !cfg.Counts("repeated_error") || cfg.Counts("external_input") || cfg.Counts("substantive_new") {
			t.Fatalf("default exclusion wrong: %v", cfg.ExcludedKinds())
		}
	}
}

func TestParseFullConfig(t *testing.T) {
	raw := json.RawMessage(`{
		"enabled": true,
		"idle_failure": false,
		"top_action": "owner",
		"excluded_kinds": ["external_input"],
		"ladders": {"dev": ["effort+", "next", "stay"], "review": ["retry"]}
	}`)
	cfg, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Enabled() || cfg.IdleFailure() || cfg.TopAction() != TopOwner {
		t.Fatalf("flags not parsed: %+v", cfg)
	}
	if !cfg.Counts("substantive_new") { // only external_input excluded now
		t.Fatal("substantive_new should count with the custom exclusion list")
	}
	if got := cfg.Ladder("dev"); len(got) != 3 || got[0] != ActionEffortUp {
		t.Fatalf("dev ladder = %v", got)
	}
	if got := cfg.Ladder("review"); len(got) != 1 || got[0] != ActionRetry {
		t.Fatalf("review ladder = %v", got)
	}
	// An unknown tier still gets the default.
	if got := cfg.Ladder("core"); got[1] != ActionNext {
		t.Fatalf("unknown tier should default: %v", got)
	}
}

func TestParseRejectsBadValues(t *testing.T) {
	bad := []string{
		`{"top_action":"nope"}`,
		`{"excluded_kinds":["no_progress"]}`,
		`{"ladders":{"dev":["retry","bogus"]}}`,
		`{"ladders":{"":["retry"]}}`,
		`{not json`,
	}
	for _, b := range bad {
		if _, err := Parse(json.RawMessage(b)); err == nil {
			t.Errorf("expected error for %s", b)
		}
	}
}
