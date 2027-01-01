package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const agyReviewModel = "gemini-4-neon-high"

func finishedClaudeWorker() proto.Session {
	return proto.Session{
		SessionID: arWorkerSess, MachineID: "box", Cwd: arWorktree, WorkspaceCwd: arWorktree,
		RepoRoot: arRepoRoot, Worktree: arWorktree, Launcher: "claude", Agent: "claude",
		Model: "claude-opus-5-5", Status: proto.StatusDone, LastText: "Done, tests pass.",
		UpdatedAt: time.Now().UTC(),
	}
}

func (h *autoReviewHub) listAgy(sandboxed bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.launchers = []proto.Launcher{
		{Name: "claude", Agent: "claude", Source: "builtin"},
		{Name: "agy", Agent: "agy", Source: proto.HostAgy, EnforceReadonly: sandboxed},
		{Name: "agy@work", Agent: "agy", ProfileID: "work", Source: proto.AgyProfileSource, QuotaScope: "agy-profile:work", EnforceReadonly: sandboxed},
	}
}

func (h *autoReviewHub) copies() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.snapshots
}

func TestAutoReviewAntigravityStartsWithoutHardReadonlySandbox(t *testing.T) {
	for _, c := range []struct {
		name       string
		sandboxed  bool
		agyPrimary bool
	}{
		{name: "configured reviewer without sandbox flag starts normally", agyPrimary: true, sandboxed: false},
		{name: "configured reviewer with sandbox flag starts without enforce_readonly", agyPrimary: true, sandboxed: true},
		{name: "fallback without sandbox flag replaces same-model reviewer", sandboxed: false},
		{name: "fallback with sandbox flag replaces same-model reviewer", sandboxed: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc, st, hub := newAutoReviewEnv(t, finishedClaudeWorker(), []models.TierCandidate{{Launcher: "agy", Model: agyReviewModel}}, nil)
			hub.listAgy(c.sandboxed)
			if c.agyPrimary {
				st.seedSetting(models.ModelRecordKey(models.PurposeReviewCode), models.ModelRecord{
					Binding: assistantwire.ModelBinding{Provider: "launcher.agy", Model: agyReviewModel},
				})
			}
			triggerDoneCheck(t, svc, arTodoID)
			var ar map[string]any
			waitAutoReview(t, hub, "the review to start", func() bool {
				ar, _ = st.persistedAutoReview(arTodoID)
				sid, _ := ar["session_id"].(string)
				return sid != "" || ar["state"] == "failed"
			})
			starts, copies := hub.snapshotStarts(), hub.copies()
			if len(starts) != 1 || copies != 1 {
				t.Fatalf("starts %v, copies %d: want one of each (review=%+v)", starts, copies, ar)
			}
			if starts[0]["launcher"] != "agy" || starts[0]["enforce_readonly"] != nil {
				t.Fatalf("start %v: want agy without enforce_readonly", starts[0])
			}
		})
	}
}

func TestSessionReviewAntigravityStartsWithoutHardReadonlySandbox(t *testing.T) {
	for _, c := range []struct {
		launcher  string
		sandboxed bool
	}{{"agy", false}, {"agy", true}, {"agy@work", false}, {"agy@work", true}} {
		t.Run(fmt.Sprintf("%s sandboxed=%v", c.launcher, c.sandboxed), func(t *testing.T) {
			svc, _, hub := newAutoReviewEnv(t, finishedClaudeWorker(), nil, nil)
			hub.listAgy(c.sandboxed)
			path := "/api/v1/sessions/box/" + arWorkerSess + "/review"
			menu := httptest.NewRecorder()
			svc.ServeHTTP(menu, httptest.NewRequest(http.MethodGet, path, nil))
			var state assistantwire.SessionReviewStateResponse
			if err := json.Unmarshal(menu.Body.Bytes(), &state); err != nil || menu.Code != http.StatusOK {
				t.Fatalf("review state: %d %s (%v)", menu.Code, menu.Body, err)
			}
			if !slices.ContainsFunc(state.Reviewers, func(o assistantwire.SessionReviewOption) bool { return o.Launcher == c.launcher }) {
				t.Fatalf("reviewers %+v: want %s offered", state.Reviewers, c.launcher)
			}
			w := httptest.NewRecorder()
			body := strings.NewReader(fmt.Sprintf(`{"launcher":%q,"model":%q}`, c.launcher, agyReviewModel))
			svc.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, body))
			starts, copies := hub.snapshotStarts(), hub.copies()
			if w.Code != http.StatusOK || copies != 1 || len(starts) != 1 {
				t.Fatalf("answer %d %s, copies %d, starts %v: want one of each", w.Code, w.Body, copies, starts)
			}
			if starts[0]["launcher"] != c.launcher || starts[0]["enforce_readonly"] != nil {
				t.Fatalf("start %v: want %s without enforce_readonly", starts[0], c.launcher)
			}
		})
	}
}
