package github

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
	"github.com/nwverse/persona-extensions/extensions/github/internal/readtools"
)

func discussionServer(t *testing.T, change func(*Connector, int, http.ResponseWriter) bool) (*Connector, *atomic.Int32) {
	t.Helper()
	machine := &machine{tokens: []string{oldToken, newToken}}
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Computer", machine.fetch)
	c.scopesKnown, c.scopes = true, []string{"notifications"}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		step := int(calls.Add(1))
		raw, err := io.ReadAll(r.Body)
		if err != nil || r.Method != http.MethodPost || r.URL.RequestURI() != "/graphql" || !readOnlyGraphQL(raw) ||
			r.Header.Get("Authorization") != "Bearer "+oldToken {
			t.Error("unexpected write, endpoint or account")
			w.WriteHeader(403)
			return
		}
		var payload struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		if change != nil && change(c, step, w) {
			return
		}
		comment := map[string]any{
			"id": "comment1", "fullDatabaseId": "5000000001", "createdAt": "2028-01-01T00:00:00Z",
			"updatedAt": "2028-01-01T00:00:00Z", "author": map[string]any{"login": "private-viewer"}, "isMinimized": false,
		}
		data := map[string]any{"viewer": map[string]any{"id": "viewer1", "login": "private-viewer"}}
		switch {
		case strings.HasPrefix(payload.Query, "query ReviewThreadIndex"):
			if payload.Variables["owner"] != "example-org" || payload.Variables["name"] != "example-repo" ||
				payload.Variables["number"] != 17.0 || strings.Contains(payload.Query, "bodyText") || strings.Contains(payload.Query, "example-repo") {
				t.Error("invalid thread scope or inline input")
			}
			comments := map[string]any{"nodes": []any{comment}, "totalCount": 1}
			row := map[string]any{
				"id": "discussion1", "subjectType": "FILE", "path": "sample.go", "isResolved": false, "isOutdated": false, "diffSide": "RIGHT",
				"opening": comments, "latest": comments,
			}
			data["repository"] = map[string]any{"nameWithOwner": "example-org/example-repo", "id": "repo1",
				"pullRequest": map[string]any{
					"number": 17, "id": "pull1", "headRefOid": strings.Repeat("a", 40), "baseRefOid": strings.Repeat("b", 40),
					"state": "OPEN", "author": map[string]any{"login": "private-author"},
					"reviewThreads": map[string]any{"nodes": []any{row}, "totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false}},
				}}
		case strings.HasPrefix(payload.Query, "query ReviewThreadExcerpts"):
			if !strings.Contains(payload.Query, "bodyText") || fmt.Sprint(payload.Variables["ids"]) != "[comment1]" {
				t.Error("wrong excerpt request")
			}
			comment["bodyText"] = "Untrusted note " + oldToken
			data["nodes"] = []any{comment}
		default:
			t.Error("unexpected query")
			w.WriteHeader(400)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)
	c.api = srv.URL
	return c, &calls
}

const discussionExample = `{"repo":"example-org/example-repo","number":17,"section":"current","include_excerpts":true}`

func TestGitHubDiscussionCatalogAndAssistantShareOneReadRoute(t *testing.T) {
	c, calls := discussionServer(t, nil)
	text, err := c.Call(t.Context(), readtools.ReviewThreadsTool, json.RawMessage(discussionExample))
	if err != nil || !json.Valid([]byte(text)) || strings.Contains(text, "private-") || strings.Contains(text, oldToken) ||
		!strings.Contains(text, "Untrusted note [token]") || !strings.Contains(text, "#discussion_r5000000001") {
		t.Fatal(err, text)
	}
	other, err := c.CatalogCall(t.Context(), "review_threads", json.RawMessage(discussionExample))
	if err != nil || other != text || calls.Load() != 6 || len(c.Actions()) != 0 {
		t.Fatal(err, other, calls.Load())
	}
	for _, name := range []string{readtools.ReviewThreadsTool, "review_threads/more", "review_threads_apply"} {
		if _, err := c.CatalogCall(t.Context(), name, json.RawMessage(comparisonArgs)); !errors.Is(err, connector.ErrUnknownCatalogTool) {
			t.Fatal(name, err)
		}
	}
}

func TestDiscussionScopeChangesAndQuotaStopAllFurtherReads(t *testing.T) {
	for _, at := range []int{1, 2, 3} {
		c, calls := discussionServer(t, func(c *Connector, n int, _ http.ResponseWriter) bool {
			if at == n {
				c.resetAuthState()
			}
			return false
		})
		text, err := c.Call(t.Context(), readtools.ReviewThreadsTool, json.RawMessage(discussionExample))
		if !errors.Is(err, ErrAccountChanged) || text != "" || int(calls.Load()) != at {
			t.Fatal(at, calls.Load(), err, text)
		}
	}
	c, calls := discussionServer(t, func(_ *Connector, _ int, w http.ResponseWriter) bool {
		w.Header().Set("X-RateLimit-Resource", "graphql")
		w.Header().Set("X-RateLimit-Remaining", "5")
		w.Header().Set("X-RateLimit-Limit", "5000")
		return false
	})
	text, err := c.CatalogCall(t.Context(), "review_threads", json.RawMessage(discussionExample))
	if text != "" || !errors.Is(err, errLowCheckQuota) || calls.Load() != 1 {
		t.Fatal(text, err, calls.Load())
	}
	c, calls = discussionServer(t, nil)
	c.mu.Lock()
	c.rateLow, c.rateReset = true, time.Now().Add(time.Minute)
	c.mu.Unlock()
	if _, err := c.Call(t.Context(), readtools.ReviewThreadsTool, json.RawMessage(comparisonArgs)); !errors.Is(err, errLowCheckQuota) || calls.Load() != 0 {
		t.Fatal(err)
	}
}

func TestDiscussionGraphQLErrorsDoNotEchoPartialDataOrMessages(t *testing.T) {
	for _, status := range []int{200, 403, 500} {
		c, calls := discussionServer(t, func(_ *Connector, n int, w http.ResponseWriter) bool {
			if n != 2 {
				return false
			}
			w.WriteHeader(status)
			fmt.Fprint(w, `{"data":{"nodes":[{"bodyText":"private comment"}]},"errors":[{"message":"private failure"}],"message":"private issue"}`)
			return true
		})
		text, err := c.Call(t.Context(), readtools.ReviewThreadsTool, json.RawMessage(discussionExample))
		if err == nil || text != "" || strings.Contains(err.Error(), "private") || calls.Load() != 2 {
			t.Fatal(status, err, text, calls.Load())
		}
	}
}
