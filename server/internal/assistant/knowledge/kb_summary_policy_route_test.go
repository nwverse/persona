package knowledge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// PUT on a chat reports summary_policy as ignored only when it does nothing: auto unlocks the summary, off does not apply.
func TestKBChatSummaryPolicyRoute(t *testing.T) {
	s := newKBService(t, newFakeHub())
	e := kbEng(t, s)
	if err := e.Store.PutChat(&kb.Chat{ID: "team-chat", Name: "Team"}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		body, ignored string
		locked        bool
	}{
		{`{"summary":"Plans the launch."}`, "", true},
		{`{"summary_policy":"off"}`, "summary_policy", true},
		{`{"summary_policy":"auto"}`, "", false},
	} {
		r := httptest.NewRequest(http.MethodPut, "/api/v1/kb/chats/team-chat", strings.NewReader(step.body))
		r.Header.Set(assistantwire.RoleHeader, "full")
		w := httptest.NewRecorder()
		serveHTTP(s, w, r)
		var out struct {
			Ignored []kbwire.IgnoredField `json:"ignored"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != http.StatusOK || err != nil {
			t.Fatalf("PUT %s: %d %s (%v)", step.body, w.Code, w.Body, err)
		}
		var ignored []string
		for _, f := range out.Ignored {
			ignored = append(ignored, f.Field)
		}
		c, _ := e.Store.Chat("team-chat")
		if locked := slices.Contains(c.LockedFields, "summary"); strings.Join(ignored, ",") != step.ignored || locked != step.locked {
			t.Fatalf("PUT %s: ignored %v, locked %v: %s", step.body, ignored, locked, w.Body)
		}
	}
}
