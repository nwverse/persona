package hub

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestTaskWorkspaceRelayFollowsTheSelectedManager(t *testing.T) {
	h, srv := healthIntakeHub(t)
	answer := func(status int) func(string, json.RawMessage) (any, error) {
		return func(method string, raw json.RawMessage) (any, error) {
			if method != assistantwire.MethodHTTP {
				return map[string]any{}, nil
			}
			var req assistantwire.HTTPRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				t.Error(err)
			}
			if role := http.Header(req.Header).Get(assistantwire.RoleHeader); role != roleFull {
				t.Errorf("relayed role = %q, want %q", role, roleFull)
			}
			body, err := json.Marshal(struct {
				Reached bool   `json:"reached_manager"`
				Query   string `json:"query"`
			}{Reached: true, Query: req.Query})
			return assistantwire.HTTPResponse{Status: status, Body: body}, err
		}
	}
	connectGuardManager(t, h, srv.URL, assistantwire.AssistantID, answer(http.StatusNotFound))
	const enabled = "workspace-manager"
	connectGuardManager(t, h, srv.URL, enabled, answer(http.StatusOK))
	mux := srv.Config.Handler
	for _, suffix := range []string{"/health", "/capabilities", "/board"} {
		path := assistantwire.TaskWorkspacePath + suffix
		if scope := extwire.RouteScopes["GET "+path]; scope != "" {
			t.Errorf("GET %s opens to extension scope %q", path, scope)
		}
		if code, _ := call(t, mux, http.MethodGet, path, "", ""); code != http.StatusUnauthorized {
			t.Errorf("unauthenticated %s = %d, want 401", path, code)
		}
		if code, out := call(t, mux, http.MethodGet, path, h.cfg.Token, ""); code != http.StatusNotFound || out["reached_manager"] != true {
			t.Errorf("module off on the default manager for %s: %d %v", path, code, out)
		}
		if code, out := call(t, mux, http.MethodGet, path+"?manager="+enabled, h.cfg.Token, ""); code != http.StatusOK || out["reached_manager"] != true {
			t.Errorf("module on for the selected manager for %s: %d %v", path, code, out)
		}
	}
	const filters = "direction=dir_release&repository=repo_web&stale=true"
	path := assistantwire.TaskWorkspacePath + "/board"
	code, out := call(t, mux, http.MethodGet, path+"?manager="+enabled+"&"+filters, h.cfg.Token, "")
	raw, _ := out["query"].(string)
	query, err := url.ParseQuery(raw)
	if code != http.StatusOK || err != nil || query.Get("direction") != "dir_release" ||
		query.Get("repository") != "repo_web" || query.Get("stale") != "true" {
		t.Fatalf("relayed board filters = %d %v (%v)", code, out, err)
	}
}
