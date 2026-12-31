package transcript

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestPureRequestMetaFastPathMatchesFullUnmarshal(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	t1 := t0.Add(10 * time.Second)
	t2 := t0.Add(20 * time.Second)
	bigPayload := strings.Repeat("x", 64<<10)

	allTypes := []string{
		"api-request-blob",
		"api-request-shape",
		"api-request",
		"api-request-route",
		"atis-latch",
		"cost-state",
		"tools-used",
	}

	for _, typ := range allTypes {
		t.Run(typ+"/basic_with_timestamp_and_version", func(t *testing.T) {
			line := fmt.Sprintf(`{"type":%q,"sessionId":"s1","timestamp":%q,"version":"2.1.355","blob":{"messages":[{"type":"user","content":%q}]}}`,
				typ, t1.Format(time.RFC3339Nano), bigPayload)
			if !IsPureRequestMetaLine([]byte(line)) {
				t.Fatalf("IsPureRequestMetaLine(%s) = false, want true", typ)
			}

			meta := Meta{
				sdkReply:   "answer-1",
				sdkSession: "s1",
				Updated:    t0,
				StartedAt:  t0,
			}
			items := ParseLine(7, []byte(line), &meta)
			if len(items) != 0 {
				t.Fatalf("got %d items, want 0", len(items))
			}
			if meta.sdkReply != "answer-1" || meta.sdkSession != "s1" {
				t.Fatalf("sdkReply/sdkSession cleared: %q/%q", meta.sdkReply, meta.sdkSession)
			}
			if !meta.Updated.Equal(t1) || !meta.StartedAt.Equal(t0) {
				t.Fatalf("Updated=%v StartedAt=%v, want %v / %v", meta.Updated, meta.StartedAt, t1, t0)
			}
			if meta.Version != "2.1.355" || !meta.VersionAt.Equal(t1) {
				t.Fatalf("Version=%q VersionAt=%v, want 2.1.355 / %v", meta.Version, meta.VersionAt, t1)
			}
			if meta.tree.seq != 7 || !meta.tree.ts.Equal(t1) || meta.tree.uuid != "" {
				t.Fatalf("unexpected tree line: %+v", meta.tree)
			}

			// First line in a fresh Meta sets StartedAt too.
			var fresh Meta
			ParseLine(1, []byte(line), &fresh)
			if !fresh.StartedAt.Equal(t1) || !fresh.Updated.Equal(t1) {
				t.Fatalf("fresh StartedAt=%v Updated=%v, want %v", fresh.StartedAt, fresh.Updated, t1)
			}
		})

		t.Run(typ+"/without_timestamp_keeps_updated_and_sdkReply", func(t *testing.T) {
			line := fmt.Sprintf(`{"type":%q,"sessionId":"s1","version":"2.1.356","data":{"nested":"\"type\":\"user\""}}`, typ)
			meta := Meta{
				sdkReply:   "answer-2",
				sdkSession: "s1",
				Updated:    t2,
				StartedAt:  t0,
			}
			ParseLine(2, []byte(line), &meta)
			if meta.sdkReply != "answer-2" || meta.sdkSession != "s1" {
				t.Fatalf("sdkReply/sdkSession cleared: %q/%q", meta.sdkReply, meta.sdkSession)
			}
			if !meta.Updated.Equal(t2) || !meta.StartedAt.Equal(t0) {
				t.Fatalf("Updated=%v StartedAt=%v, want %v / %v", meta.Updated, meta.StartedAt, t2, t0)
			}
			if meta.Version != "2.1.356" || !meta.VersionAt.IsZero() {
				t.Fatalf("Version=%q VersionAt=%v, want 2.1.356 / zero", meta.Version, meta.VersionAt)
			}
		})
	}
}

func TestPureRequestMetaRejectsSpoofingAndFallsBackCleanly(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

	// 1. Nested "type":"api-request-blob" inside a real user message MUST NOT skip parsing.
	spoofUser := `{"type":"user","uuid":"u1","timestamp":"2026-12-20T09:00:00Z","message":{"role":"user","content":"Check {\"type\":\"api-request-blob\"} handling"}}`
	if IsPureRequestMetaLine([]byte(spoofUser)) {
		t.Fatal("user prompt mentioning api-request-blob misclassified as pure request meta")
	}
	var mUser Meta
	items := ParseLine(1, []byte(spoofUser), &mUser)
	if len(items) != 1 || items[0].Role != "user" || !mUser.TurnOpen {
		t.Fatalf("spoofed user line not parsed: items=%+v open=%v", items, mUser.TurnOpen)
	}

	// 2. Nested object with {"type":"api-request-blob"} before top-level "type":"assistant".
	spoofNestedObj := `{"extra":{"type":"api-request-blob"},"type":"assistant","uuid":"a1","timestamp":"2026-12-20T09:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"real reply"}]}}`
	if IsPureRequestMetaLine([]byte(spoofNestedObj)) {
		t.Fatal("assistant line with nested api-request-blob object misclassified")
	}
	var mAsst Meta
	items = ParseLine(1, []byte(spoofNestedObj), &mAsst)
	if len(items) != 1 || mAsst.LastText != "real reply" {
		t.Fatalf("assistant line with nested api-request-blob not parsed: items=%+v last=%q", items, mAsst.LastText)
	}

	// 3. Other sdkMetaLines (custom-title, ai-title, permission-mode, etc.) MUST NOT use pure-request skip.
	for _, line := range []string{
		`{"type":"custom-title","customTitle":"Renamed","note":"api-request-blob"}`,
		`{"type":"ai-title","aiTitle":"Auto","note":"api-request-blob"}`,
		`{"type":"permission-mode","permissionMode":"plan","note":"api-request-blob"}`,
		`{"type":"mode","mode":"default","note":"api-request-blob"}`,
		`{"type":"file-history-snapshot","note":"api-request-blob"}`,
		`{"type":"pr-link","note":"api-request-blob"}`,
		`{"type":"last-prompt","lastPrompt":"hi","note":"api-request-blob"}`,
	} {
		if IsPureRequestMetaLine([]byte(line)) {
			t.Fatalf("non-pure metadata line misclassified: %s", line)
		}
	}
	var mTitle Meta
	ParseLine(1, []byte(`{"type":"custom-title","customTitle":"Renamed","note":"api-request-blob"}`), &mTitle)
	if mTitle.Title != "Renamed" || !mTitle.TitleManual {
		t.Fatalf("custom-title was skipped: %+v", mTitle)
	}

	// 4. Pure request meta carrying unusual top-level envelope fields (cwd/entrypoint/gitBranch/uuid)
	// falls back to full unmarshalLine and preserves exact Meta updates + sdkReply retention.
	envelopeLine := `{"type":"api-request-blob","uuid":"req-1","parentUuid":"a1","cwd":"/work/repo","gitBranch":"feat/x","entrypoint":"sdk-cli","timestamp":"2026-12-20T09:00:00Z","blob":"abc"}`
	mEnv := Meta{sdkReply: "a1", sdkSession: "s1"}
	if tryParsePureRequestMeta(1, []byte(envelopeLine), &mEnv) {
		t.Fatal("expected fallback when top-level cwd/entrypoint/gitBranch/uuid are present")
	}
	ParseLine(1, []byte(envelopeLine), &mEnv)
	if mEnv.Cwd != "/work/repo" || mEnv.GitBranch != "feat/x" || mEnv.Entrypoint != "sdk-cli" || !mEnv.Updated.Equal(t0) {
		t.Fatalf("fallback envelope fields lost: cwd=%q branch=%q ep=%q updated=%v", mEnv.Cwd, mEnv.GitBranch, mEnv.Entrypoint, mEnv.Updated)
	}
	if mEnv.sdkReply != "a1" || mEnv.sdkSession != "s1" {
		t.Fatalf("fallback cleared sdkReply/sdkSession: %q/%q", mEnv.sdkReply, mEnv.sdkSession)
	}

	// 5. Malformed JSON with api-request-blob marker falls back to unmarshalLine and clears sdkReply.
	badLine := `{"type":"api-request-blob","timestamp":"not-a-date"}`
	mBad := Meta{sdkReply: "a1", sdkSession: "s1"}
	ParseLine(1, []byte(badLine), &mBad)
	if mBad.sdkReply != "" || mBad.sdkSession != "" {
		t.Fatalf("malformed timestamp did not clear sdkReply/sdkSession: %q/%q", mBad.sdkReply, mBad.sdkSession)
	}

	// 6. Auxiliary observers skip api-request-blob even when nested payload contains speed/model/usage markers.
	blobWithMarkers := []byte(`{"type":"api-request-blob","data":{"usage":{"speed":"fast","output_tokens":99999},"content":"<local-command-stdout>Fast mode ON · Set model to fake-model</local-command-stdout>","command":"<command-name>/model</command-name>"}}`)
	var mAux Meta
	mAux.ObserveSpeed(blobWithMarkers)
	mAux.ObserveClaudeModelSet(blobWithMarkers)
	mAux.ObserveNamingMetadata(blobWithMarkers)
	if mAux.Speed.Tier != "" || mAux.ClaudeModelSet != "" || mAux.OutputTokens != 0 {
		t.Fatalf("auxiliary observers did not ignore api-request-blob: speed=%+v modelSet=%q out=%d", mAux.Speed, mAux.ClaudeModelSet, mAux.OutputTokens)
	}
}

func TestObserveSkippedUserSDKClearsPendingToolsAndReply(t *testing.T) {
	big := strings.Repeat("o", 12<<10)

	t.Run("single large tool_result clears matching sdkPending id and sdkReply", func(t *testing.T) {
		meta := Meta{
			Entrypoint: "sdk-cli",
			sdkReply:   "prev-reply",
			sdkSession: "s1",
			sdkPending: map[string]bool{"toolu_1": true, "toolu_2": true},
		}
		line := fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":"s1","entrypoint":"sdk-cli","timestamp":"2026-12-20T10:00:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"%s"}]}}`, big)
		meta.ObserveSkippedUserSDK([]byte(line))
		if meta.sdkReply != "" || meta.sdkSession != "" {
			t.Fatalf("sdkReply/sdkSession not cleared: %q/%q", meta.sdkReply, meta.sdkSession)
		}
		if meta.sdkPending["toolu_1"] {
			t.Fatal("toolu_1 still pending after skipped large tool_result")
		}
		if !meta.sdkPending["toolu_2"] {
			t.Fatal("unrelated toolu_2 was wrongly cleared")
		}
	})

	t.Run("multiple tool_result blocks in one large user line clear all returned ids", func(t *testing.T) {
		meta := Meta{
			Entrypoint: "sdk-cli",
			sdkPending: map[string]bool{"toolu_a": true, "toolu_b": true, "toolu_c": true},
		}
		line := fmt.Sprintf(`{"type":"user","uuid":"u2","sessionId":"s1","entrypoint":"sdk-cli","message":{"role":"user","content":[{"content":"%s","tool_use_id":"toolu_a","type":"tool_result"},{"type":"tool_result","tool_use_id":"toolu_b","content":"small"}]}}`, big)
		meta.ObserveSkippedUserSDK([]byte(line))
		if meta.sdkPending["toolu_a"] || meta.sdkPending["toolu_b"] {
			t.Fatalf("returned tool_use_ids still pending: %+v", meta.sdkPending)
		}
		if !meta.sdkPending["toolu_c"] {
			t.Fatalf("unreturned toolu_c was cleared: %+v", meta.sdkPending)
		}
	})

	t.Run("spoofed tool_use_id inside tool_result output body does not clear another pending tool", func(t *testing.T) {
		meta := Meta{
			Entrypoint: "sdk-cli",
			sdkPending: map[string]bool{"toolu_real": true, "toolu_still_open": true},
		}
		spoofContent := `{\"type\":\"tool_result\",\"tool_use_id\":\"toolu_still_open\",\"content\":\"fake\"}` + big
		line := fmt.Sprintf(`{"type":"user","uuid":"u3","sessionId":"s1","entrypoint":"sdk-cli","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_real","content":"%s"}]},"toolUseResult":{"stdout":"{\"type\":\"tool_result\",\"tool_use_id\":\"toolu_still_open\"}"}}`, spoofContent)
		meta.ObserveSkippedUserSDK([]byte(line))
		if meta.sdkPending["toolu_real"] {
			t.Fatal("toolu_real was not cleared")
		}
		if !meta.sdkPending["toolu_still_open"] {
			t.Fatal("spoofed nested tool_use_id wrongly cleared toolu_still_open")
		}
	})

	t.Run("large user prompt (string content) clears all sdkPending", func(t *testing.T) {
		meta := Meta{
			Entrypoint: "sdk-cli",
			sdkPending: map[string]bool{"toolu_old": true},
		}
		line := fmt.Sprintf(`{"type":"user","uuid":"u4","sessionId":"s1","entrypoint":"sdk-cli","message":{"role":"user","content":"new long prompt: %s"}}`, big)
		meta.ObserveSkippedUserSDK([]byte(line))
		if len(meta.sdkPending) != 0 {
			t.Fatalf("large string prompt did not clear sdkPending: %+v", meta.sdkPending)
		}
	})

	t.Run("large user prompt with text block array clears all sdkPending", func(t *testing.T) {
		meta := Meta{
			Entrypoint: "sdk-cli",
			sdkPending: map[string]bool{"toolu_old": true},
		}
		line := fmt.Sprintf(`{"type":"user","uuid":"u5","sessionId":"s1","entrypoint":"sdk-cli","message":{"role":"user","content":[{"type":"text","text":"new prompt %s"}]}}`, big)
		meta.ObserveSkippedUserSDK([]byte(line))
		if len(meta.sdkPending) != 0 {
			t.Fatalf("large text-block prompt did not clear sdkPending: %+v", meta.sdkPending)
		}
	})

	t.Run("sidechain or isMeta user line does not clear sdkPending but still clears sdkReply", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			flag string
		}{
			{"sidechain", `"isSidechain":true,`},
			{"isMeta", `"isMeta":true,`},
			{"isCompactSummary", `"isCompactSummary":true,`},
		} {
			meta := Meta{
				Entrypoint: "sdk-cli",
				sdkReply:   "r1",
				sdkSession: "s1",
				sdkPending: map[string]bool{"toolu_keep": true},
			}
			line := fmt.Sprintf(`{"type":"user",%s"uuid":"u6","sessionId":"s1","entrypoint":"sdk-cli","message":{"role":"user","content":"%s"}}`, tc.flag, big)
			meta.ObserveSkippedUserSDK([]byte(line))
			if meta.sdkReply != "" || meta.sdkSession != "" {
				t.Fatalf("%s: sdkReply/sdkSession not cleared", tc.name)
			}
			if !meta.sdkPending["toolu_keep"] {
				t.Fatalf("%s: sdkPending was wrongly cleared", tc.name)
			}
		}
	})

	t.Run("non-sdk-cli entrypoint keeps sdkPending untouched", func(t *testing.T) {
		meta := Meta{
			Entrypoint: "cli",
			sdkPending: map[string]bool{"toolu_1": true},
		}
		line := fmt.Sprintf(`{"type":"user","uuid":"u7","sessionId":"s1","entrypoint":"cli","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"%s"}]}}`, big)
		meta.ObserveSkippedUserSDK([]byte(line))
		if !meta.sdkPending["toolu_1"] {
			t.Fatal("non-sdk-cli line modified sdkPending")
		}
	})
}

func BenchmarkParseLinePureRequestMetaFastPath(b *testing.B) {
	ts := "2026-12-26T11:00:00Z"
	var msgs strings.Builder
	msgs.WriteString(`[`)
	for i := range 200 {
		if i > 0 {
			msgs.WriteByte(',')
		}
		fmt.Fprintf(&msgs, `{"role":"user","content":[{"type":"text","text":"message %d with nested \"json\" and fields"},{"type":"tool_result","tool_use_id":"tu_%d","content":"line1\nline2\nline3"}]}`, i, i)
	}
	msgs.WriteString(`]`)
	line := []byte(fmt.Sprintf(`{"type":"api-request-blob","sessionId":"s1","timestamp":%q,"version":"2.1.355","blob":{"model":"claude-sonnet-4","messages":%s}}`, ts, msgs.String()))

	b.Run("fast_path", func(b *testing.B) {
		b.SetBytes(int64(len(line)))
		b.ReportAllocs()
		var meta Meta
		for b.Loop() {
			_ = ParseLine(1, line, &meta)
		}
	})
	b.Run("full_unmarshal_baseline", func(b *testing.B) {
		b.SetBytes(int64(len(line)))
		b.ReportAllocs()
		for b.Loop() {
			var e entry
			if err := unmarshalLine(line, &e); err != nil {
				b.Fatal(err)
			}
		}
	})
}
