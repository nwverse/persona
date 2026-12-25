package clientop

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestValidateSendControls(t *testing.T) {
	t.Run("steer validation", func(t *testing.T) {
		p := map[string]any{"steer": true}
		if st, code, key := ValidateSendControls(p, true); st != 0 || code != "" || key != "" {
			t.Fatalf("valid steer returned (%d, %q, %q)", st, code, key)
		}
		st, code, key := ValidateSendControls(map[string]any{"steer": "yes"}, true)
		if st != http.StatusBadRequest || code != "invalid_steer" || key != "hub-send.invalid_steer" {
			t.Fatalf("invalid steer returned (%d, %q, %q)", st, code, key)
		}
	})

	t.Run("migrate_auth_mode empty or nil is stripped even when migration is disallowed", func(t *testing.T) {
		for _, val := range []any{nil, "", "   \t "} {
			p := map[string]any{"text": "hi", "migrate_auth_mode": val}
			if st, code, key := ValidateSendControls(p, false); st != 0 || code != "" || key != "" {
				t.Fatalf("empty migrate_auth_mode (%#v) returned (%d, %q, %q)", val, st, code, key)
			}
			if _, exists := p["migrate_auth_mode"]; exists {
				t.Fatalf("empty migrate_auth_mode (%#v) was not deleted: %v", val, p)
			}
		}
	})

	t.Run("valid migrate_auth_mode canonicalizes for owner and forbids non-owner", func(t *testing.T) {
		for _, tc := range []struct {
			in   string
			want string
		}{
			{"oauth", proto.AgyAuthModeOAuth},
			{" OAuth ", proto.AgyAuthModeOAuth},
			{"gemini-api-key", proto.AgyAuthModeGeminiAPIKey},
			{" GEMINI-API-KEY ", proto.AgyAuthModeGeminiAPIKey},
		} {
			p := map[string]any{"text": "hi", "migrate_auth_mode": tc.in}
			if st, code, key := ValidateSendControls(p, true); st != 0 || code != "" || key != "" {
				t.Fatalf("owner migrate %q returned (%d, %q, %q)", tc.in, st, code, key)
			}
			if p["migrate_auth_mode"] != tc.want {
				t.Fatalf("canonicalized mode = %#v, want %q", p["migrate_auth_mode"], tc.want)
			}
			blocked := map[string]any{"text": "hi", "migrate_auth_mode": tc.in}
			st, code, key := ValidateSendControls(blocked, false)
			if st != http.StatusForbidden || code != "forbidden" || key != "hub-send.migrate_forbidden" {
				t.Fatalf("non-owner migrate %q returned (%d, %q, %q)", tc.in, st, code, key)
			}
		}
	})

	t.Run("invalid migrate_auth_mode fails with 400", func(t *testing.T) {
		for _, bad := range []any{true, 42, []string{"oauth"}, "api-key", "native", "corp"} {
			for _, allow := range []bool{true, false} {
				st, code, key := ValidateSendControls(map[string]any{"migrate_auth_mode": bad}, allow)
				if st != http.StatusBadRequest || code != "invalid_migrate_auth_mode" || key != "hub-send.invalid_migrate_auth_mode" {
					t.Fatalf("bad=%#v allow=%v returned (%d, %q, %q)", bad, allow, st, code, key)
				}
			}
		}
	})
}

func TestRapidValidateSendControlsInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		allowMigrate := rapid.Bool().Draw(t, "allowMigrate")
		steerKind := rapid.SampledFrom([]string{"absent", "bool", "bad"}).Draw(t, "steerKind")
		migrateKind := rapid.SampledFrom([]string{"absent", "nil", "blank", "oauth", "gemini-api-key", "bad-string", "bad-type"}).Draw(t, "migrateKind")

		p := map[string]any{"text": "ping"}
		switch steerKind {
		case "bool":
			p["steer"] = rapid.Bool().Draw(t, "steerBool")
		case "bad":
			p["steer"] = rapid.SampledFrom([]any{"true", 1, nil, []any{}}).Draw(t, "steerBad")
		}
		switch migrateKind {
		case "nil":
			p["migrate_auth_mode"] = nil
		case "blank":
			p["migrate_auth_mode"] = rapid.SampledFrom([]string{"", " ", "\t\n"}).Draw(t, "blank")
		case "oauth":
			p["migrate_auth_mode"] = rapid.SampledFrom([]string{"oauth", "OAUTH", " OAuth "}).Draw(t, "oauth")
		case "gemini-api-key":
			p["migrate_auth_mode"] = rapid.SampledFrom([]string{"gemini-api-key", "GEMINI-API-KEY", " Gemini-API-Key "}).Draw(t, "apiKey")
		case "bad-string":
			p["migrate_auth_mode"] = rapid.String().Filter(func(s string) bool {
				trim := strings.ToLower(strings.TrimSpace(s))
				return trim != "" && trim != proto.AgyAuthModeOAuth && trim != proto.AgyAuthModeGeminiAPIKey
			}).Draw(t, "badMode")
		case "bad-type":
			p["migrate_auth_mode"] = rapid.SampledFrom([]any{true, 0, map[string]any{}, []string{}}).Draw(t, "badType")
		}

		st, code, key := ValidateSendControls(p, allowMigrate)
		if steerKind == "bad" {
			if st != http.StatusBadRequest || code != "invalid_steer" || key != "hub-send.invalid_steer" {
				t.Fatalf("bad steer: got (%d, %q, %q)", st, code, key)
			}
			return
		}
		switch migrateKind {
		case "absent", "nil", "blank":
			if st != 0 || code != "" || key != "" {
				t.Fatalf("absent/empty migrate: got (%d, %q, %q)", st, code, key)
			}
			if _, exists := p["migrate_auth_mode"]; exists {
				t.Fatalf("empty migrate_auth_mode left in params: %v", p)
			}
		case "bad-string", "bad-type":
			if st != http.StatusBadRequest || code != "invalid_migrate_auth_mode" || key != "hub-send.invalid_migrate_auth_mode" {
				t.Fatalf("bad migrate (%s): got (%d, %q, %q)", migrateKind, st, code, key)
			}
		case "oauth", "gemini-api-key":
			if !allowMigrate {
				if st != http.StatusForbidden || code != "forbidden" || key != "hub-send.migrate_forbidden" {
					t.Fatalf("disallowed migrate: got (%d, %q, %q)", st, code, key)
				}
			} else {
				if st != 0 || code != "" || key != "" || p["migrate_auth_mode"] != migrateKind {
					t.Fatalf("allowed migrate (%s): got (%d, %q, %q) val=%#v", migrateKind, st, code, key, p["migrate_auth_mode"])
				}
			}
		}
	})
}
