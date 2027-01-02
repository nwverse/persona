package startfailure

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Only a refusal of ultracode, of a start that asked for it, starts again without it.
func TestUltracodeRefusal(t *testing.T) {
	asked := map[string]any{"ultracode": true}
	for _, c := range []struct {
		name   string
		err    error
		params map[string]any
		want   bool
	}{
		{"unsupported", &rpc.Error{Code: "ultracode_unsupported", Message: "x"}, asked, true},
		{"old node", &rpc.Error{Code: proto.CodeNodeOutdated, Message: "x"}, asked, true},
		{"not asked", &rpc.Error{Code: "ultracode_unsupported", Message: "x"}, map[string]any{}, false},
		{"another refusal", &rpc.Error{Code: "codex_needs_prompt", Message: "x"}, asked, false},
		{"not a refusal", errors.New("connection reset"), asked, false},
		{"no error", nil, asked, false},
	} {
		if _, got := UltracodeRefusal(i18n.En, c.err, c.params); got != c.want {
			t.Errorf("%s: refused %v, want %v", c.name, got, c.want)
		}
	}
}
