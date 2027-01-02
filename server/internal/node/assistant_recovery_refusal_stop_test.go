//go:build !node_shard || node_assistant

package node

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/proto"
)

// A refused turn ends on a model_refusal_no_fallback row plus Claude Code's synthetic refusal reply; Persona never replays it automatically.
const (
	refusalStopPrompt = `{"type":"user","uuid":"u1","timestamp":"2026-01-01T12:00:00Z","isSidechain":false,"message":{"role":"user","content":"Sample request"}}`
	refusalStopRow    = `{"type":"system","subtype":"model_refusal_no_fallback","uuid":"r1","parentUuid":"u1","timestamp":"2026-01-01T12:00:01Z","isSidechain":false,"trigger":"refusal","originalModel":"primary-model","apiRefusalCategory":"synthetic-policy","apiRefusalExplanation":"Upstream refused the request","refusedUserMessageUuid":"u1"}`
	refusalStopText   = "API Error: Opus 5.5's safeguards flagged this message"
	// The newer frontier refusal banner names no safeguard and asks for a new session; its synthetic reply says refusal in stop_details instead of stop_reason.
	refusalFrontierText = "API Error: Opus 5.5 can't help with this. Start a new session to continue."
)

func refusalStopReply(extra string) string {
	return refusalReplyLine(extra, refusalStopText, `"stop_reason":"refusal",`)
}

func refusalFrontierReply(extra string) string {
	return refusalReplyLine(extra, refusalFrontierText,
		`"stop_reason":"end_turn","stop_details":{"type":"refusal","category":"frontier_llm","explanation":"Upstream refused the request"},`)
}

func refusalReplyLine(extra, text, stop string) string {
	return `{"type":"assistant","uuid":"e","parentUuid":"r1","timestamp":"2026-01-01T12:00:02Z","isSidechain":false,` + extra +
		`"message":{"id":"m-e","model":"<synthetic>","role":"assistant",` + stop +
		`"usage":{"input_tokens":0,"output_tokens":0},"content":[{"type":"text","text":"` + text + `"}]}}`
}

func TestAssistantDoesNotRecoverARefusalStopWithoutFallback(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, tc := range []struct {
		name, extra, text string
		reply             func(string) string
		recorded          bool
	}{
		{"an API error record without a code", `"isApiErrorMessage":true,`, refusalStopText, refusalStopReply, true},
		{"an API error record with a request error", `"isApiErrorMessage":true,"error":"invalid_request","apiErrorStatus":400,`, refusalStopText, refusalStopReply, true},
		{"a plain synthetic reply", ``, refusalStopText, refusalStopReply, false},
		{"the frontier banner", `"isApiErrorMessage":true,"error":"invalid_request","apiErrorStatus":400,`, refusalFrontierText, refusalFrontierReply, true},
		{"the frontier banner, no record", ``, refusalFrontierText, refusalFrontierReply, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := assistantNode(t)
			path := writeRefusalTranscript(t, n, id, refusalStopPrompt, refusalStopRow, tc.reply(tc.extra))
			st, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			m := metadata.Read(path, st)
			if m.Tail().ModelFallback != nil || m.Failure().Code == proto.TurnErrorModelFallbackUnavailable {
				t.Fatalf("a stop without fallback read as a fallback: %+v, code %q", m.Tail().ModelFallback, m.Failure().Code)
			}
			kinds := n.claudeResultKinds(id)
			if slices.Contains(kinds, assistantrecovery.RecordKind) != tc.recorded || len(kinds) > 0 && kinds[0] == proto.TurnErrorUsageLimit {
				t.Fatalf("the refusal's record read as %v", kinds)
			}
			if assistantrecovery.Recoverable(true, tc.text, kinds) {
				t.Fatalf("a safeguards refusal must not be recovered (kinds %v)", kinds)
			}
		})
	}
}

// Claude Code's own fallback to a model the gateway does not serve ends in a 404 that stays the user's to fix (model_fallback_unavailable, #2203).
func TestAssistantLeavesAnUnservedFallbackToTheUser(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	const missing = "API Error: 404 fallback-model is not available"
	n := assistantNode(t)
	fallback := strings.ReplaceAll(refusalStopRow, "model_refusal_no_fallback", "model_refusal_fallback")
	fallback = strings.ReplaceAll(fallback, `"originalModel"`, `"scope":"session","fallbackModel":"fallback-model","originalModel"`)
	notFound := `{"type":"assistant","uuid":"e","parentUuid":"r1","timestamp":"2026-01-01T12:00:02Z","isSidechain":false,"isApiErrorMessage":true,` +
		`"error":"model_not_found","apiErrorStatus":404,"message":{"id":"m-e","model":"<synthetic>","role":"assistant",` +
		`"content":[{"type":"text","text":"` + missing + `"}]}}`
	path := writeRefusalTranscript(t, n, id, refusalStopPrompt, fallback, notFound)
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if m := metadata.Read(path, st); m.Failure().Code != proto.TurnErrorModelFallbackUnavailable {
		t.Fatalf("the unserved fallback's 404: code %q", m.Failure().Code)
	}
	if kinds := n.claudeResultKinds(id); assistantrecovery.Recoverable(true, missing, kinds) {
		t.Fatalf("the unserved fallback's 404 is replayed (kinds %v)", kinds)
	}
}
