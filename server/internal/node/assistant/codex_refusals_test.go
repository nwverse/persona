package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestCodexHomeMismatchRefusal(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			err := CodexHomeMismatch(i18n.With(context.Background(), lang))
			var re *rpc.Error
			if !errors.As(err, &re) {
				t.Fatalf("err = %T %v, want *rpc.Error", err, err)
			}
			if re.Code != assistantwire.CodeAssistantStartFailed {
				t.Fatalf("code = %q, want %q", re.Code, assistantwire.CodeAssistantStartFailed)
			}
			var data struct {
				Reason    string `json:"reason"`
				Delivered string `json:"delivered"`
				Retryable *bool  `json:"retryable"`
			}
			if err := json.Unmarshal(re.Data, &data); err != nil {
				t.Fatalf("unmarshal data %q: %v", re.Data, err)
			}
			if data.Reason != assistantwire.ReasonCodexHomeMismatch || data.Delivered != "none" || data.Retryable == nil || *data.Retryable {
				t.Fatalf("data = %s, want reason=%s delivered=none retryable=false", re.Data, assistantwire.ReasonCodexHomeMismatch)
			}
			want := i18n.T(lang, "rpc-errors.codex_home_mismatch")
			if re.Message != want || strings.Contains(re.Message, "{") || strings.Contains(re.Message, "/") {
				t.Fatalf("message = %q, want %q without placeholders or paths", re.Message, want)
			}
		})
	}
}
