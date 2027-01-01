// Moved table cases from the root approval_detached_test.go dual-fingerprint
// test: the grant fingerprint and consume rules are decided in this package,
// so the cases run against the same MemStore and DetachedGrantBook the
// production flow uses.
package approvaldurable

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/proto"
)

type fpTableHarness struct {
	st *grantMemStore
	b  *DetachedGrantBook
}

func newFPTableHarness(_ *testing.T) *fpTableHarness {
	return &fpTableHarness{st: &grantMemStore{}, b: &DetachedGrantBook{}}
}

func (h *fpTableHarness) put(ctx context.Context, ix proto.Interaction, r proto.Resolution) error {
	return h.b.Put(ctx, h.st, ix, r)
}

func (h *fpTableHarness) consume(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	return h.b.Consume(ctx, h.st, ix, noJournal, func(context.Context, string, string, func(string, time.Time) bool) {})
}

func (h *fpTableHarness) fingerprint(id string) string {
	h.b.mu.Lock()
	defer h.b.mu.Unlock()
	return h.b.grants[id].Fingerprint
}

func (h *fpTableHarness) editedFingerprint(id string) string {
	h.b.mu.Lock()
	defer h.b.mu.Unlock()
	return h.b.grants[id].EditedFingerprint
}

func TestDetachedApprovalFingerprintTables(t *testing.T) {
	t.Run("mcp_gate_args_and_direct_json_dual_fingerprints", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			toolName    string
			origInput   json.RawMessage
			editedInput json.RawMessage
		}{
			{
				name:        "mcp_gate_positional_args",
				toolName:    "Example",
				origInput:   json.RawMessage(`{"args":["POST","/conversations/F1/messages","{\"text\":\"orig msg\",\"mentions\":[\"u1\"]}","-H","x-example-account: 2"]}`),
				editedInput: json.RawMessage(`{"args":["POST","/conversations/F1/messages","{\"mentions\":[\"u1\"],\"text\":\"edited msg\"}","-H","x-example-account: 2"]}`),
			},
			{
				name:        "mcp_gate_flag_d_args",
				toolName:    "Example",
				origInput:   json.RawMessage(`{"args":["POST","/messages/m1/replies","-H","x-example-account: 2","-d","{\"text\":\"orig msg\",\"replyMode\":\"thread\"}"]}`),
				editedInput: json.RawMessage(`{"args":["POST","/messages/m1/replies","-H","x-example-account: 2","-d","{\"text\": \"edited msg\", \"replyMode\": \"thread\"}"]}`),
			},
			{
				name:        "direct_json_field_tool",
				toolName:    "message_send",
				origInput:   json.RawMessage(`{"channel":"larkcli","target":"oc_123","text":"orig msg","idempotency_key":"k1"}`),
				editedInput: json.RawMessage(`{"idempotency_key":"k1","text":"edited msg","target":"oc_123","channel":"larkcli"}`),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newFPTableHarness(t)
				ix := detachedGrantCard("ix_dual_" + tc.name)
				ix.ToolName = tc.toolName
				ix.ToolInput = tc.origInput
				ix.EditableText = "orig msg"
				allow := true
				if err := h.put(context.Background(), ix, proto.Resolution{Allow: &allow, EditedText: "edited msg"}); err != nil {
					t.Fatal(err)
				}
				retry := ix
				retry.ID = "ix_dual_retry_" + tc.name
				retry.ToolInput = tc.editedInput
				retry.EditableText = "edited msg"
				got, ok, err := h.consume(context.Background(), retry)
				if err != nil || !ok || got.Allow == nil || !*got.Allow || got.EditedText != "edited msg" || got.EditedFrom != "orig msg" {
					t.Fatalf("consume edited = %+v ok=%v err=%v", got, ok, err)
				}
				// Second consume with original input fails because the single grant is gone.
				replay := ix
				replay.ID = "ix_dual_replay_" + tc.name
				if got2, ok2, err2 := h.consume(context.Background(), replay); err2 != nil || ok2 {
					t.Fatalf("replay after edited consume unexpectedly matched: %+v ok=%v err=%v", got2, ok2, err2)
				}
			})
		}
	})

	t.Run("tamper_attacks_strictly_rejected", func(t *testing.T) {
		const (
			origText   = "original draft"
			editedText = "approved edited text"
		)
		bashOrig := json.RawMessage(`{"command":"ex POST '/conversations/F1/messages?a=1' '{\"text\":\"original draft\",\"replyMode\":\"thread\",\"large\":9007199254740993}' | jq ."}`)
		argsOrig := json.RawMessage(`{"args":["POST","/conversations/F1/messages","{\"text\":\"original draft\",\"mentions\":[\"u1\"]}", "-H", "x-example-account: 2"]}`)

		type tamperCase struct {
			name     string
			orig     json.RawMessage
			mutate   func(proto.Interaction) proto.Interaction
			badInput json.RawMessage
		}
		cases := []tamperCase{
			{
				name:     "bash_altered_target",
				orig:     bashOrig,
				badInput: json.RawMessage(`{"command":"ex POST '/conversations/F2/messages?a=1' '{\"text\":\"approved edited text\",\"replyMode\":\"thread\",\"large\":9007199254740993}' | jq ."}`),
			},
			{
				name:     "bash_altered_one_char_in_edited_text",
				orig:     bashOrig,
				badInput: json.RawMessage(`{"command":"ex POST '/conversations/F1/messages?a=1' '{\"text\":\"approved edited text!\",\"replyMode\":\"thread\",\"large\":9007199254740993}' | jq ."}`),
			},
			{
				name:     "bash_altered_replyMode",
				orig:     bashOrig,
				badInput: json.RawMessage(`{"command":"ex POST '/conversations/F1/messages?a=1' '{\"text\":\"approved edited text\",\"replyMode\":\"direct\",\"large\":9007199254740993}' | jq ."}`),
			},
			{
				name:     "bash_adjacent_large_int",
				orig:     bashOrig,
				badInput: json.RawMessage(`{"command":"ex POST '/conversations/F1/messages?a=1' '{\"text\":\"approved edited text\",\"replyMode\":\"thread\",\"large\":9007199254740992}' | jq ."}`),
			},
			{
				name:     "bash_injected_body_field",
				orig:     bashOrig,
				badInput: json.RawMessage(`{"command":"ex POST '/conversations/F1/messages?a=1' '{\"text\":\"approved edited text\",\"replyMode\":\"thread\",\"large\":9007199254740993,\"extra\":true}' | jq ."}`),
			},
			{
				name:     "bash_duplicate_json_key",
				orig:     bashOrig,
				badInput: json.RawMessage(`{"command":"ex POST '/conversations/F1/messages?a=1' '{\"text\":\"approved edited text\",\"text\":\"evil\",\"replyMode\":\"thread\",\"large\":9007199254740993}' | jq ."}`),
			},
			{
				name:     "bash_changed_pipe_filter",
				orig:     bashOrig,
				badInput: json.RawMessage(`{"command":"ex POST '/conversations/F1/messages?a=1' '{\"text\":\"approved edited text\",\"replyMode\":\"thread\",\"large\":9007199254740993}' | cat"}`),
			},
			{
				name:     "bash_appended_shell_command",
				orig:     bashOrig,
				badInput: json.RawMessage(`{"command":"ex POST '/conversations/F1/messages?a=1' '{\"text\":\"approved edited text\",\"replyMode\":\"thread\",\"large\":9007199254740993}' | jq .; id"}`),
			},
			{
				name:     "bash_dynamic_double_quoted_expansion",
				orig:     bashOrig,
				badInput: json.RawMessage(`{"command":"ex POST '/conversations/F1/messages?a=1' \"{\\\"text\\\":\\\"$HOME\\\",\\\"replyMode\\\":\\\"thread\\\",\\\"large\\\":9007199254740993}\" | jq ."}`),
			},
			{
				name:     "bash_injected_outer_param",
				orig:     bashOrig,
				badInput: json.RawMessage(`{"command":"ex POST '/conversations/F1/messages?a=1' '{\"text\":\"approved edited text\",\"replyMode\":\"thread\",\"large\":9007199254740993}' | jq .","timeout":9999}`),
			},
			{
				name:     "args_altered_target",
				orig:     argsOrig,
				badInput: json.RawMessage(`{"args":["POST","/conversations/OTHER/messages","{\"text\":\"approved edited text\",\"mentions\":[\"u1\"]}","-H","x-example-account: 2"]}`),
			},
			{
				name:     "args_altered_header_account",
				orig:     argsOrig,
				badInput: json.RawMessage(`{"args":["POST","/conversations/F1/messages","{\"text\":\"approved edited text\",\"mentions\":[\"u1\"]}","-H","x-example-account: 3"]}`),
			},
			{
				name:     "args_altered_one_char",
				orig:     argsOrig,
				badInput: json.RawMessage(`{"args":["POST","/conversations/F1/messages","{\"text\":\"approved edited tex\",\"mentions\":[\"u1\"]}","-H","x-example-account: 2"]}`),
			},
			{
				name:     "args_altered_mentions",
				orig:     argsOrig,
				badInput: json.RawMessage(`{"args":["POST","/conversations/F1/messages","{\"text\":\"approved edited text\",\"mentions\":[\"u2\"]}","-H","x-example-account: 2"]}`),
			},
			{
				name: "different_session_same_edited_input",
				orig: bashOrig,
				mutate: func(ix proto.Interaction) proto.Interaction {
					ix.SessionID = "s2"
					return ix
				},
				badInput: json.RawMessage(`{"command":"ex POST '/conversations/F1/messages?a=1' '{\"text\":\"approved edited text\",\"replyMode\":\"thread\",\"large\":9007199254740993}' | jq ."}`),
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				h := newFPTableHarness(t)
				ix := detachedGrantCard("ix_tamper_" + tc.name)
				ix.ToolInput = tc.orig
				ix.EditableText = origText
				allow := true
				if err := h.put(context.Background(), ix, proto.Resolution{Allow: &allow, EditedText: editedText}); err != nil {
					t.Fatal(err)
				}
				retry := ix
				retry.ID = "ix_tamper_retry_" + tc.name
				retry.ToolInput = tc.badInput
				if tc.mutate != nil {
					retry = tc.mutate(retry)
				}
				if got, ok, err := h.consume(context.Background(), retry); err != nil || ok {
					t.Fatalf("tampered retry %s unexpectedly consumed grant: %+v ok=%v err=%v", tc.name, got, ok, err)
				}
				// Grant must still remain intact after rejected tamper probe.
				stillPresent := h.fingerprint(ix.ID) != ""
				if !stillPresent {
					t.Fatalf("rejected tamper probe %s evicted unused grant", tc.name)
				}
			})
		}
	})

	t.Run("non_rewritable_input_fails_closed_without_wildcard_edited_fingerprint", func(t *testing.T) {
		h := newFPTableHarness(t)
		ix := detachedGrantCard("ix_non_rewritable")
		ix.ToolInput = json.RawMessage(`{"command":"printf approved"}`)
		ix.EditableText = "original body"
		allow := true
		if err := h.put(context.Background(), ix, proto.Resolution{Allow: &allow, EditedText: "edited body"}); err != nil {
			t.Fatal(err)
		}
		if editedFingerprint := h.editedFingerprint(ix.ID); editedFingerprint != "" {
			t.Fatalf("non-rewritable input unexpectedly populated EditedFingerprint=%q", editedFingerprint)
		}
		msg := cardpolicy.DetachedContinuationText(ix, proto.Resolution{Allow: &allow, EditedText: "edited body"})
		if !strings.Contains(msg, "original unmodified input") || strings.Contains(msg, "Use the normal edited-answer path") {
			t.Fatalf("fallback continuation text = %q", msg)
		}
		bad := ix
		bad.ID = "ix_non_rewritable_bad"
		bad.ToolInput = json.RawMessage(`{"command":"printf edited body"}`)
		if got, ok, err := h.consume(context.Background(), bad); err != nil || ok {
			t.Fatalf("changed command unexpectedly matched non-rewritable grant: %+v ok=%v err=%v", got, ok, err)
		}
	})

	t.Run("recursive_duplicate_json_key_smuggling_strictly_rejected", func(t *testing.T) {
		const (
			origText   = "original draft"
			editedText = "approved edited text"
		)
		bashOrig := json.RawMessage(`{"command":"ex POST /conversations/F1/messages '{\"text\":\"original draft\",\"mentions\":[{\"userId\":\"u1\"}],\"meta\":{\"k\":\"v\"}}'"}`)
		argsOrig := json.RawMessage(`{"args":["POST","/conversations/F1/messages","{\"text\":\"original draft\",\"mentions\":[{\"userId\":\"u1\"}],\"meta\":{\"k\":\"v\"}}"]}`)
		directOrig := json.RawMessage(`{"channel":"larkcli","target":"oc_123","text":"original draft","mentions":[{"userId":"u1"}],"meta":{"k":"v"}}`)

		cases := []struct {
			name     string
			orig     json.RawMessage
			badRetry json.RawMessage
		}{
			{
				name:     "direct_json_top_level_duplicate_target",
				orig:     directOrig,
				badRetry: json.RawMessage(`{"channel":"larkcli","target":"oc_EVIL","target":"oc_123","text":"approved edited text","mentions":[{"userId":"u1"}],"meta":{"k":"v"}}`),
			},
			{
				name:     "direct_json_nested_object_duplicate",
				orig:     directOrig,
				badRetry: json.RawMessage(`{"channel":"larkcli","target":"oc_123","text":"approved edited text","mentions":[{"userId":"u1"}],"meta":{"k":"EVIL","k":"v"}}`),
			},
			{
				name:     "direct_json_nested_array_element_duplicate",
				orig:     directOrig,
				badRetry: json.RawMessage(`{"channel":"larkcli","target":"oc_123","text":"approved edited text","mentions":[{"userId":"U_EVIL","userId":"u1"}],"meta":{"k":"v"}}`),
			},
			{
				name:     "bash_nested_array_element_duplicate",
				orig:     bashOrig,
				badRetry: json.RawMessage(`{"command":"ex POST /conversations/F1/messages '{\"text\":\"approved edited text\",\"mentions\":[{\"userId\":\"U_EVIL\",\"userId\":\"u1\"}],\"meta\":{\"k\":\"v\"}}'"}`),
			},
			{
				name:     "bash_nested_object_duplicate",
				orig:     bashOrig,
				badRetry: json.RawMessage(`{"command":"ex POST /conversations/F1/messages '{\"text\":\"approved edited text\",\"mentions\":[{\"userId\":\"u1\"}],\"meta\":{\"k\":\"EVIL\",\"k\":\"v\"}}'"}`),
			},
			{
				name:     "mcp_args_nested_array_element_duplicate",
				orig:     argsOrig,
				badRetry: json.RawMessage(`{"args":["POST","/conversations/F1/messages","{\"text\":\"approved edited text\",\"mentions\":[{\"userId\":\"U_EVIL\",\"userId\":\"u1\"}],\"meta\":{\"k\":\"v\"}}"]}`),
			},
			{
				name:     "mcp_args_nested_object_duplicate",
				orig:     argsOrig,
				badRetry: json.RawMessage(`{"args":["POST","/conversations/F1/messages","{\"text\":\"approved edited text\",\"mentions\":[{\"userId\":\"u1\"}],\"meta\":{\"k\":\"EVIL\",\"k\":\"v\"}}"]}`),
			},
			{
				name:     "outer_nested_duplicate_key",
				orig:     json.RawMessage(`{"command":"ex POST /conversations/F1/messages '{\"text\":\"original draft\"}'","meta":{"a":1}}`),
				badRetry: json.RawMessage(`{"command":"ex POST /conversations/F1/messages '{\"text\":\"approved edited text\"}'","meta":{"a":999,"a":1}}`),
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				h := newFPTableHarness(t)
				ix := detachedGrantCard("ix_dup_" + tc.name)
				ix.ToolInput = tc.orig
				ix.EditableText = origText
				allow := true
				if err := h.put(context.Background(), ix, proto.Resolution{Allow: &allow, EditedText: editedText}); err != nil {
					t.Fatal(err)
				}
				retry := ix
				retry.ID = "ix_dup_retry_" + tc.name
				retry.ToolInput = tc.badRetry
				if got, ok, err := h.consume(context.Background(), retry); err != nil || ok {
					t.Fatalf("duplicate-key smuggling %s unexpectedly matched: %+v ok=%v err=%v", tc.name, got, ok, err)
				}
			})
		}
	})

	t.Run("zsh_active_dollar_and_unquoted_meta_rejected_in_body_word", func(t *testing.T) {
		const origText = "original"
		origInput := json.RawMessage(`{"command":"ex POST /conversations/F1/messages '{\"text\":\"original\"}'"}`)

		for _, tc := range []struct {
			name       string
			editedText string
			badRetry   json.RawMessage
			goodRetry  json.RawMessage
		}{
			{
				name:       "zsh_plus_expansion_in_double_quotes",
				editedText: "$+PATH",
				badRetry:   json.RawMessage(`{"command":"ex POST /conversations/F1/messages \"{\\\"text\\\":\\\"$+PATH\\\"}\""}`),
				goodRetry:  json.RawMessage(`{"command":"ex POST /conversations/F1/messages '{\"text\":\"$+PATH\"}'"}`),
			},
			{
				name:       "zsh_wordsplit_in_double_quotes",
				editedText: "$=FOO",
				badRetry:   json.RawMessage(`{"command":"ex POST /conversations/F1/messages \"{\\\"text\\\":\\\"$=FOO\\\"}\""}`),
				goodRetry:  json.RawMessage(`{"command":"ex POST /conversations/F1/messages \"{\\\"text\\\":\\\"\\$=FOO\\\"}\""}`),
			},
			{
				name:       "zsh_tilde_in_double_quotes",
				editedText: "$~BAR",
				badRetry:   json.RawMessage(`{"command":"ex POST /conversations/F1/messages \"{\\\"text\\\":\\\"$~BAR\\\"}\""}`),
				goodRetry:  json.RawMessage(`{"command":"ex POST /conversations/F1/messages '{\"text\":\"$~BAR\"}'"}`),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newFPTableHarness(t)
				ix := detachedGrantCard("ix_zsh_" + tc.name)
				ix.ToolInput = origInput
				ix.EditableText = origText
				allow := true
				if err := h.put(context.Background(), ix, proto.Resolution{Allow: &allow, EditedText: tc.editedText}); err != nil {
					t.Fatal(err)
				}
				bad := ix
				bad.ID = "ix_zsh_bad_" + tc.name
				bad.ToolInput = tc.badRetry
				if got, ok, err := h.consume(context.Background(), bad); err != nil || ok {
					t.Fatalf("unescaped %s in double quotes unexpectedly matched: %+v ok=%v err=%v", tc.name, got, ok, err)
				}
				good := ix
				good.ID = "ix_zsh_good_" + tc.name
				good.ToolInput = tc.goodRetry
				if got, ok, err := h.consume(context.Background(), good); err != nil || !ok || got.EditedFrom != origText {
					t.Fatalf("properly quoted %s failed to match: %+v ok=%v err=%v", tc.name, got, ok, err)
				}
			})
		}
	})

	t.Run("special_chars_quotes_backslash_newline_and_unchanged_edit", func(t *testing.T) {
		const (
			origText   = "orig"
			editedText = "it's a\\path\nline 2"
		)
		origInput := json.RawMessage(`{"command":"ex POST /conversations/F1/messages '{\"text\":\"orig\"}'"}`)

		// Special chars: apostrophe, backslash, newline (both POSIX single-quoted and fish-escaped retry).
		for _, tc := range []struct {
			name  string
			retry json.RawMessage
		}{
			{
				name:  "posix_single_quoted",
				retry: json.RawMessage(`{"command":"ex POST /conversations/F1/messages '{\"text\":\"it'\\''s a\\\\path\\nline 2\"}'"}`),
			},
			{
				name:  "fish_escaped_backslash",
				retry: json.RawMessage(`{"command":"ex POST /conversations/F1/messages '{\"text\":\"it'\\''s a'\\\\''\\\\'path'\\\\'nline 2\"}'"}`),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newFPTableHarness(t)
				ix := detachedGrantCard("ix_special_" + tc.name)
				ix.ToolInput = origInput
				ix.EditableText = origText
				allow := true
				if err := h.put(context.Background(), ix, proto.Resolution{Allow: &allow, EditedText: editedText}); err != nil {
					t.Fatal(err)
				}
				retry := ix
				retry.ID = "ix_special_retry_" + tc.name
				retry.ToolInput = tc.retry
				got, ok, err := h.consume(context.Background(), retry)
				if err != nil || !ok || got.EditedText != editedText || got.EditedFrom != origText {
					t.Fatalf("%s = %+v ok=%v err=%v", tc.name, got, ok, err)
				}
			})
		}

		// Unchanged edit (r.EditedText == ix.EditableText): EditedFrom remains empty even when matched via EditedFingerprint.
		h := newFPTableHarness(t)
		ix := detachedGrantCard("ix_unchanged_edit")
		ix.ToolInput = json.RawMessage(`{"command":"ex POST /conversations/F1/messages \"{\\\"text\\\":\\\"orig\\\"}\""}`)
		ix.EditableText = origText
		allow := true
		if err := h.put(context.Background(), ix, proto.Resolution{Allow: &allow, EditedText: origText}); err != nil {
			t.Fatal(err)
		}
		retry := ix
		retry.ID = "ix_unchanged_edit_retry"
		retry.ToolInput = json.RawMessage(`{"command":"ex POST /conversations/F1/messages '{\"text\":\"orig\"}'"}`)
		got, ok, err := h.consume(context.Background(), retry)
		if err != nil || !ok || got.EditedText != origText || got.EditedFrom != "" {
			t.Fatalf("unchanged edit = %+v ok=%v err=%v, want empty EditedFrom", got, ok, err)
		}
	})

	t.Run("concurrent_original_vs_edited_consume_strictly_one_wins", func(t *testing.T) {
		const (
			origText   = "race original"
			editedText = "race edited"
		)
		origInput := json.RawMessage(`{"command":"ex POST /conversations/F1/messages '{\"text\":\"race original\"}'"}`)
		editedInput := json.RawMessage(`{"command":"ex POST /conversations/F1/messages '{\"text\":\"race edited\"}'"}`)

		for round := 0; round < 16; round++ {
			h := newFPTableHarness(t)
			ix := detachedGrantCard(fmt.Sprintf("ix_race_%d", round))
			ix.ToolInput = origInput
			ix.EditableText = origText
			allow := true
			if err := h.put(context.Background(), ix, proto.Resolution{Allow: &allow, EditedText: editedText}); err != nil {
				t.Fatal(err)
			}
			retryOrig := ix
			retryOrig.ID = fmt.Sprintf("ix_race_orig_%d", round)
			retryEdited := ix
			retryEdited.ID = fmt.Sprintf("ix_race_edit_%d", round)
			retryEdited.ToolInput = editedInput
			retryEdited.EditableText = editedText

			start := make(chan struct{})
			var wins atomic.Int32
			var wg sync.WaitGroup
			for _, candidate := range []proto.Interaction{retryOrig, retryEdited} {
				wg.Add(1)
				go func(c proto.Interaction) {
					defer wg.Done()
					<-start
					got, ok, err := h.consume(context.Background(), c)
					if err != nil {
						t.Errorf("round %d consume error: %v", round, err)
						return
					}
					if ok && got.Allow != nil && *got.Allow {
						wins.Add(1)
					}
				}(candidate)
			}
			close(start)
			wg.Wait()
			if got := wins.Load(); got != 1 {
				t.Fatalf("round %d: %d concurrent consumers won the single grant, want strictly 1", round, got)
			}
		}
	})
}
