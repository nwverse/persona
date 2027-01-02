package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	reviewTextLimitForTest = 128 << 10
	largeReviewCollection  = 20000
)

func testSnapshot() wire.ReviewSnapshot {
	return wire.ReviewSnapshot{
		Kind:        wire.ReviewSourceKindPlan,
		ContentHash: "sha256:" + strings.Repeat("a", 64),
		Files:       []wire.ReviewFileReceipt{},
	}
}

func emptyFindingsReview(count int) string {
	var b strings.Builder
	b.WriteString(`{"outcome":"no_blocking_found","summary":"ok","findings":[`)
	for i := 0; i < count; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString("{}")
	}
	b.WriteString(`],"uncovered_scope":["runtime"]}`)
	return b.String()
}

func emptyUncoveredReview(count int) string {
	var b strings.Builder
	b.WriteString(`{"outcome":"no_blocking_found","summary":"ok","findings":[],"uncovered_scope":[`)
	for i := 0; i < count; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`"a"`)
	}
	b.WriteString(`]}`)
	return b.String()
}

func TestReviewReportRejectsOversizedReplyAndReceipts(t *testing.T) {
	input := request{Kind: "plan", PlanID: "plan-1"}
	const good = `{"outcome":"no_blocking_found","summary":"ok","findings":[],"uncovered_scope":["runtime"]}`

	oversized := wire.ReviewRunResult{
		Snapshot: testSnapshot(),
		Text:     `{"outcome":"no_blocking_found","summary":"` + strings.Repeat("a", reviewTextLimitForTest) + `","findings":[],"uncovered_scope":["runtime"]}`,
	}
	if _, err := input.report(oversized, "en"); !errors.Is(err, errUnusableReply) {
		t.Fatalf("oversized reply error = %v, want errUnusableReply", err)
	}

	receipts := make([]wire.ReviewFileReceipt, maxContextFiles+1)
	for i := range receipts {
		receipts[i] = wire.ReviewFileReceipt{Path: fmt.Sprintf("f%d.go", i), Sha256: strings.Repeat("b", 64), BytesRead: 1}
	}
	tooManyFiles := wire.ReviewRunResult{
		Snapshot: wire.ReviewSnapshot{Kind: wire.ReviewSourceKindPlan, ContentHash: testSnapshot().ContentHash, Files: receipts},
		Text:     good,
	}
	if _, err := input.report(tooManyFiles, "en"); err == nil {
		t.Fatal("report accepted more context file receipts than the hub schema allows")
	}

	atLimit := wire.ReviewRunResult{
		Snapshot: wire.ReviewSnapshot{Kind: wire.ReviewSourceKindPlan, ContentHash: testSnapshot().ContentHash, Files: receipts[:maxContextFiles]},
		Text:     good,
	}
	if report, err := input.report(atLimit, "en"); err != nil || len(report.ContextFiles) != maxContextFiles {
		t.Fatalf("report at context file limit = %+v, %v", report, err)
	}
}

func TestParseModelReviewRejectsOversizedCollections(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"too many findings", emptyFindingsReview(largeReviewCollection)},
		{"too many uncovered scope entries", emptyUncoveredReview(largeReviewCollection)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.raw) >= reviewTextLimitForTest {
				t.Fatalf("fixture is %d bytes, must stay under the reply limit", len(tc.raw))
			}
			if _, _, _, _, err := parseModelReview(tc.raw, "en"); err == nil {
				t.Fatal("parseModelReview accepted an oversized collection")
			}
		})
	}

	// A legitimate review with more findings than the prompt's soft cap still parses.
	legit := `{"outcome":"blocking_found","summary":"ok","findings":[` +
		`{"severity":"blocking","title":"one","detail":"d"},` +
		`{"severity":"concern","title":"two","detail":"d"},` +
		`{"severity":"concern","title":"three","detail":"d"},` +
		`{"severity":"note","title":"four","detail":"d"},` +
		`{"severity":"note","title":"five","detail":"d"},` +
		`{"severity":"note","title":"six","detail":"d"}],"uncovered_scope":["runtime"]}`
	outcome, _, findings, _, err := parseModelReview(legit, "en")
	if err != nil || outcome != SecondOpinionBlockingFound || len(findings) != maxFindings {
		t.Fatalf("legitimate review = outcome %q findings %+v err %v", outcome, findings, err)
	}
}

func TestHTTPReviewRouteRejectsOversizedCollectionsAndReplies(t *testing.T) {
	handler := routes()
	post := func(t *testing.T, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/modules/second-opinion/review", strings.NewReader(string(body)))
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		return out
	}

	t.Run("too many file receipts", func(t *testing.T) {
		var body strings.Builder
		body.WriteString(`{"kind":"plan","plan_id":"plan-1","lang":"en","result":{"snapshot":{"kind":"plan","content_hash":"sha256:` + strings.Repeat("a", 64) + `","files":[`)
		for i := 0; i < largeReviewCollection; i++ {
			if i > 0 {
				body.WriteByte(',')
			}
			body.WriteString("{}")
		}
		body.WriteString(`]},"text":"{\"outcome\":\"no_blocking_found\",\"summary\":\"ok\",\"findings\":[],\"uncovered_scope\":[\"runtime\"]}"}}`)
		if out := post(t, []byte(body.String())); out.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body bytes = %d", out.Code, out.Body.Len())
		}
	})

	t.Run("schema file receipt limit", func(t *testing.T) {
		receipts := make([]wire.ReviewFileReceipt, maxContextFiles+1)
		for i := range receipts {
			receipts[i] = wire.ReviewFileReceipt{Path: fmt.Sprintf("f%d.go", i), Sha256: strings.Repeat("b", 64), BytesRead: 1}
		}
		result := wire.ReviewRunResult{
			Snapshot: wire.ReviewSnapshot{Kind: wire.ReviewSourceKindPlan, ContentHash: testSnapshot().ContentHash, Files: receipts},
			Text:     `{"outcome":"no_blocking_found","summary":"ok","findings":[],"uncovered_scope":["runtime"]}`,
		}
		body, err := json.Marshal(card{Kind: "plan", PlanID: "plan-1", Lang: "en", Result: &result})
		if err != nil {
			t.Fatal(err)
		}
		if out := post(t, body); out.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body bytes = %d", out.Code, out.Body.Len())
		}
	})

	t.Run("oversized reply text", func(t *testing.T) {
		result := wire.ReviewRunResult{
			Snapshot: testSnapshot(),
			Text:     `{"outcome":"no_blocking_found","summary":"` + strings.Repeat("a", reviewTextLimitForTest) + `","findings":[],"uncovered_scope":["runtime"]}`,
		}
		body, err := json.Marshal(card{Kind: "plan", PlanID: "plan-1", Lang: "en", Result: &result})
		if err != nil {
			t.Fatal(err)
		}
		if out := post(t, body); out.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422; body bytes = %d", out.Code, out.Body.Len())
		}
	})

	t.Run("oversized findings collection in reply", func(t *testing.T) {
		result := wire.ReviewRunResult{Snapshot: testSnapshot(), Text: emptyFindingsReview(largeReviewCollection)}
		body, err := json.Marshal(card{Kind: "plan", PlanID: "plan-1", Lang: "en", Result: &result})
		if err != nil {
			t.Fatal(err)
		}
		if out := post(t, body); out.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422; body bytes = %d", out.Code, out.Body.Len())
		}
	})

	t.Run("oversized uncovered scope in reply", func(t *testing.T) {
		result := wire.ReviewRunResult{Snapshot: testSnapshot(), Text: emptyUncoveredReview(largeReviewCollection)}
		body, err := json.Marshal(card{Kind: "plan", PlanID: "plan-1", Lang: "en", Result: &result})
		if err != nil {
			t.Fatal(err)
		}
		if out := post(t, body); out.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422; body bytes = %d", out.Code, out.Body.Len())
		}
	})

	t.Run("legitimate receipt and reply at limit accepted", func(t *testing.T) {
		receipts := make([]wire.ReviewFileReceipt, maxContextFiles)
		for i := range receipts {
			receipts[i] = wire.ReviewFileReceipt{Path: strings.Repeat("a", 508) + fmt.Sprintf("%d.go", i), Sha256: strings.Repeat("b", 64), BytesRead: 1}
		}
		result := wire.ReviewRunResult{
			Snapshot: wire.ReviewSnapshot{Kind: wire.ReviewSourceKindPlan, ContentHash: testSnapshot().ContentHash, Files: receipts},
			Text:     `{"outcome":"no_blocking_found","summary":"ok","findings":[],"uncovered_scope":["runtime"]}`,
		}
		body, err := json.Marshal(card{Kind: "plan", PlanID: "plan-1", Lang: "en", Result: &result})
		if err != nil {
			t.Fatal(err)
		}
		out := post(t, body)
		if out.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", out.Code, out.Body.String())
		}
		var report response
		if err := json.Unmarshal(out.Body.Bytes(), &report); err != nil || len(report.ContextFiles) != maxContextFiles {
			t.Fatalf("report = %+v, err %v", report, err)
		}
	})
}

func TestRPCCallRejectsOversizedReplyAndCollections(t *testing.T) {
	host := exttest.Start(t, manifest, exttest.Serve(t, Program()))
	var mode atomic.Value
	mode.Store("ok")
	host.Answer("review.run", func(json.RawMessage) (any, error) {
		result := wire.ReviewRunResult{
			Snapshot: testSnapshot(),
			Text:     `{"outcome":"no_blocking_found","summary":"ok","findings":[],"uncovered_scope":["runtime"]}`,
			Provider: "example", Model: "review", Used: 1, Limit: 10, ResetsAt: time.Now().UTC(),
		}
		switch mode.Load().(string) {
		case "many_findings":
			result.Text = emptyFindingsReview(largeReviewCollection)
		case "many_uncovered":
			result.Text = emptyUncoveredReview(largeReviewCollection)
		}
		return result, nil
	})
	invoke := func(t *testing.T, m string) error {
		t.Helper()
		mode.Store(m)
		var out wire.MCPToolCallResult
		return host.Call("mcp_tools.call", wire.MCPToolCallParams{
			Contribution: tool,
			Args:         wire.MCPToolArguments(`{"kind":"plan","plan_id":"plan-rpc"}`),
			ReviewTicket: "0123456789abcdef0123456789abcdef",
		}, &out)
	}
	for _, tc := range []struct {
		mode string
		code string
	}{
		{"many_findings", "review_incomplete"},
		{"many_uncovered", "review_incomplete"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			err := invoke(t, tc.mode)
			var wireErr *ext.Error
			if !errors.As(err, &wireErr) || wireErr.Code != tc.code {
				t.Fatalf("error = %#v, want ext.Error code %q", err, tc.code)
			}
		})
	}
	if err := invoke(t, "ok"); err != nil {
		t.Fatalf("legitimate review failed: %v", err)
	}
}

func TestMaximumLegitimatePayloadsAccepted(t *testing.T) {
	prefix := `{"outcome":"no_blocking_found","summary":"`
	suffix := `","findings":[],"uncovered_scope":["runtime"]}`
	text := prefix + strings.Repeat("a", maxReviewTextBytes-len(prefix)-len(suffix)) + suffix
	if len(text) != maxReviewTextBytes {
		t.Fatalf("text length = %d, want %d", len(text), maxReviewTextBytes)
	}
	input := request{Kind: "plan", PlanID: "plan-1"}
	if report, err := input.report(wire.ReviewRunResult{Snapshot: testSnapshot(), Text: text}, "en"); err != nil || report.Summary == "" {
		t.Fatalf("maximum reply rejected: %+v, %v", report, err)
	}

	paths := make([]string, maxContextFiles)
	for i := range paths {
		paths[i] = fmt.Sprintf(`"%s%d.go"`, strings.Repeat("a", 508), i)
	}
	head := `{"kind":"plan","plan_id":"plan-1","context_files":[` + strings.Join(paths, ",") + `],"focus":"`
	tail := `"}`
	args := head + strings.Repeat("x", maxToolArgsBytes-len(head)-len(tail)) + tail
	if len(args) != maxToolArgsBytes {
		t.Fatalf("args length = %d, want %d", len(args), maxToolArgsBytes)
	}
	svc := &service{lang: "en"}
	_, err := svc.call(t.Context(), wire.MCPToolCallParams{
		Contribution: tool,
		Args:         wire.MCPToolArguments(args),
		ReviewTicket: "0123456789abcdef0123456789abcdef",
	})
	var wireErr *ext.Error
	if !errors.As(err, &wireErr) || wireErr.Code != "permission_denied" {
		t.Fatalf("maximum legitimate args rejected before hub check: %v", err)
	}
}

func TestReviewIDLimitMatchesHubRuneBound(t *testing.T) {
	id := strings.Repeat("\u00e9", maxReviewIDRunes)
	if !validReviewID(id) || !(request{Kind: "plan", PlanID: id}).valid() {
		t.Fatal("rejected opaque ID with 128 runes accepted by the hub schema")
	}
	if validReviewID(strings.Repeat("\u00e9", maxReviewIDRunes+1)) {
		t.Fatal("accepted opaque ID with 129 runes")
	}
}

func TestHTTPReviewRouteCollectionLimitMatchesDecoderCaseFolding(t *testing.T) {
	handler := routes()
	for _, key := range []string{"files", "Files", "File\u017f"} {
		for _, count := range []int{maxContextFiles, maxContextFiles + 1} {
			items := make([]string, count)
			for i := range items {
				items[i] = "{}"
			}
			var body strings.Builder
			body.WriteString(`{"kind":"plan","plan_id":"plan-1","lang":"en","result":{"snapshot":{"kind":"plan","content_hash":"sha256:` + strings.Repeat("a", 64) + `","` + key + `":[` + strings.Join(items, ",") + `]},"text":"{\"outcome\":\"no_blocking_found\",\"summary\":\"ok\",\"findings\":[],\"uncovered_scope\":[\"runtime\"]}"}}`)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/modules/second-opinion/review", strings.NewReader(body.String()))
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, req)
			if count <= maxContextFiles {
				if out.Code != http.StatusOK {
					t.Fatalf("key %q count %d: status = %d, want 200: %s", key, count, out.Code, out.Body.String())
				}
				var report response
				if err := json.Unmarshal(out.Body.Bytes(), &report); err != nil || len(report.ContextFiles) != count {
					t.Fatalf("key %q count %d: report = %+v, err %v", key, count, report, err)
				}
			} else if out.Code != http.StatusBadRequest {
				t.Fatalf("key %q count %d: status = %d, want 400; body bytes = %d", key, count, out.Code, out.Body.Len())
			}
		}
	}
}

func TestRPCCallCollectionLimitMatchesDecoderCaseFolding(t *testing.T) {
	host := exttest.Start(t, manifest, exttest.Serve(t, Program()))
	host.Answer("review.run", func(json.RawMessage) (any, error) {
		return wire.ReviewRunResult{
			Snapshot: testSnapshot(),
			Text:     `{"outcome":"no_blocking_found","summary":"ok","findings":[],"uncovered_scope":["runtime"]}`,
			Provider: "example", Model: "review", Used: 1, Limit: 10, ResetsAt: time.Now().UTC(),
		}, nil
	})
	invoke := func(key string, count int) error {
		paths := make([]string, count)
		for i := range paths {
			paths[i] = fmt.Sprintf(`"f%d.go"`, i)
		}
		args := `{"kind":"plan","plan_id":"plan-1","` + key + `":[` + strings.Join(paths, ",") + `]}`
		var out wire.MCPToolCallResult
		return host.Call("mcp_tools.call", wire.MCPToolCallParams{
			Contribution: tool,
			Args:         wire.MCPToolArguments(args),
			ReviewTicket: "0123456789abcdef0123456789abcdef",
		}, &out)
	}
	for _, key := range []string{"context_files", "Context_Files", "Context_File\u017f"} {
		for _, count := range []int{maxContextFiles, maxContextFiles + 1} {
			err := invoke(key, count)
			if count <= maxContextFiles {
				if err != nil {
					t.Fatalf("key %q count %d: unexpected error: %v", key, count, err)
				}
				continue
			}
			var wireErr *ext.Error
			if !errors.As(err, &wireErr) || wireErr.Code != "invalid_params" {
				t.Fatalf("key %q count %d: error = %#v, want invalid_params", key, count, err)
			}
		}
	}
}
