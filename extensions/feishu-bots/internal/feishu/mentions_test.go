package feishu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidOpenID(t *testing.T) {
	valid := []string{
		"ou_a",
		"ou_1234567890abcdef",
		"ou_Alice_01-beta",
		"ou_" + strings.Repeat("a", 125),
	}
	for _, id := range valid {
		if !ValidOpenID(id) {
			t.Errorf("ValidOpenID(%q) = false, want true", id)
		}
	}

	invalid := []string{
		"",
		"ou_",
		"ou_abc def",
		" ou_abc",
		"ou_abc ",
		"on_123456",
		"all",
		"ou_abc><script>",
		"ou_abc\"onclick=1",
		"ou_abc\n",
		"ou_中文",
		"ou_" + strings.Repeat("a", 126),
	}
	for _, id := range invalid {
		if ValidOpenID(id) {
			t.Errorf("ValidOpenID(%q) = true, want false", id)
		}
	}
}

func TestValidChatID(t *testing.T) {
	valid := []string{
		"oc_a",
		"oc_1234567890abcdef",
		"oc_Group_01-beta",
		"oc_" + strings.Repeat("a", 125),
	}
	for _, id := range valid {
		if !ValidChatID(id) {
			t.Errorf("ValidChatID(%q) = false, want true", id)
		}
	}

	invalid := []string{
		"",
		"oc_",
		"ou_123456",
		"oc_abc def",
		" oc_abc",
		"oc_abc ",
		"oc_abc><script>",
		"oc_abc\n",
		"oc_中文",
		"oc_" + strings.Repeat("a", 126),
	}
	for _, id := range invalid {
		if ValidChatID(id) {
			t.Errorf("ValidChatID(%q) = true, want false", id)
		}
	}
}

func TestRenderCardMentions(t *testing.T) {
	baseMap := map[string]string{
		"张三":      "ou_zhangsan",
		"刘森":      "ou_liusen",
		"刘森甲":     "ou_liusenjia",
		"Alice":   "ou_alice",
		"AliceWu": "ou_alicewu",
		"王五":      "ou_wangwu",
		"BadID":   "not_an_open_id",
		"Inject":  "ou_bad><script>",
		"   ":     "ou_blankname",
	}

	cases := []struct {
		name string
		in   string
		m    map[string]string
		want string
	}{
		{
			name: "empty map returns unchanged",
			in:   "请 @张三 跟进",
			m:    nil,
			want: "请 @张三 跟进",
		},
		{
			name: "chinese punctuation boundaries and spaces",
			in:   "待办：\n- @张三：完成接口联调\n- @张三、@王五 与 @张三 评估方案（@张三）。\n- @张三\n- 全角＠张三，也支持",
			m:    baseMap,
			want: "待办：\n- <at id=ou_zhangsan></at>：完成接口联调\n- <at id=ou_zhangsan></at>、<at id=ou_wangwu></at> 与 <at id=ou_zhangsan></at> 评估方案（<at id=ou_zhangsan></at>）。\n- <at id=ou_zhangsan></at>\n- 全角<at id=ou_zhangsan></at>，也支持",
		},
		{
			name: "longest name first for prefix names",
			in:   "由 @刘森甲 牵头，@刘森 协助复核。",
			m:    baseMap,
			want: "由 <at id=ou_liusenjia></at> 牵头，<at id=ou_liusen></at> 协助复核。",
		},
		{
			name: "prefix CJK name does not truncate unknown longer name",
			in:   "由 @刘森乙 负责，@刘森 协助。",
			m:    map[string]string{"刘森": "ou_liusen"},
			want: "由 @刘森乙 负责，<at id=ou_liusen></at> 协助。",
		},
		{
			name: "ASCII prefix name boundary and CJK trailing verb",
			in:   "@AliceWu reviews, @Alice 负责发布, @AliceSmith stays plain, foo@Alice stays email.",
			m:    baseMap,
			want: "<at id=ou_alicewu></at> reviews, <at id=ou_alice></at> 负责发布, @AliceSmith stays plain, foo@Alice stays email.",
		},
		{
			name: "skips fenced code blocks, tilde fences, and inline code",
			in: strings.Join([]string{
				"通知 @张三 查看：",
				"行内代码 `@张三` 和 ``@张三`` 不替换。",
				"```go",
				"// @张三 should stay untouched",
				"const who = \"@刘森甲\"",
				"```",
				"~~~txt",
				"@王五 inside tilde fence",
				"~~~",
				"最后提醒 @张三。",
			}, "\n"),
			m: baseMap,
			want: strings.Join([]string{
				"通知 <at id=ou_zhangsan></at> 查看：",
				"行内代码 `@张三` 和 ``@张三`` 不替换。",
				"```go",
				"// @张三 should stay untouched",
				"const who = \"@刘森甲\"",
				"```",
				"~~~txt",
				"@王五 inside tilde fence",
				"~~~",
				"最后提醒 <at id=ou_zhangsan></at>。",
			}, "\n"),
		},
		{
			name: "skips existing at tags without nesting",
			in:   "已有 <at id=ou_zhangsan>@张三</at> 和 <at id=ou_wangwu></at>，新增 @张三。",
			m:    baseMap,
			want: "已有 <at id=ou_zhangsan>@张三</at> 和 <at id=ou_wangwu></at>，新增 <at id=ou_zhangsan></at>。",
		},
		{
			name: "filters invalid open_ids and keeps unmatched names",
			in:   "联系 @BadID、@Inject 和 @路人甲，同步 @张三。",
			m:    baseMap,
			want: "联系 @BadID、@Inject 和 @路人甲，同步 <at id=ou_zhangsan></at>。",
		},
		{
			name: "bold markdown around mention",
			in:   "- **@张三**：本周五前上线",
			m:    baseMap,
			want: "- **<at id=ou_zhangsan></at>**：本周五前上线",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderCardMentions(tc.in, tc.m)
			if got != tc.want {
				t.Fatalf("RenderCardMentions mismatch:\ngot:  %q\nwant: %q", got, tc.want)
			}
		})
	}
}

func TestBuildMarkdownCardPreservesUnescapedAtTags(t *testing.T) {
	cardJSON := BuildMarkdownCard("会议纪要 · Sync", "green", "请 <at id=ou_zhangsan></at> 跟进")
	if !strings.Contains(cardJSON, `<at id=ou_zhangsan></at>`) {
		t.Fatalf("expected literal <at id=ou_zhangsan></at> in card JSON, got: %s", cardJSON)
	}
	if strings.Contains(cardJSON, `\u003cat`) {
		t.Fatalf("card JSON unexpectedly HTML-escaped <at> tag: %s", cardJSON)
	}
}

func TestGetMeetingParticipants(t *testing.T) {
	t.Run("nested meeting.participants with mixed id shapes and bot filtering metadata", func(t *testing.T) {
		var gotPath, gotQuery string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_p", "expire": 7200})
			case "/open-apis/vc/v1/meetings/7000123":
				gotPath = r.URL.Path
				gotQuery = r.URL.RawQuery
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"meeting": map[string]any{
							"id": "7000123",
							"participants": []any{
								map[string]any{"id": "ou_alice", "user_name": "张三", "user_type": 1},
								map[string]any{"id": map[string]any{"open_id": "ou_silent"}, "name": "李四"},
								map[string]any{"open_id": "ou_bot_self", "user_name": "MeetingBot", "sender_type": "bot"},
							},
						},
					},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		c := NewClient("cli_1", "sec_1", "feishu").WithBaseURL(srv.URL)
		got, err := c.GetMeetingParticipants(context.Background(), "7000123")
		if err != nil {
			t.Fatalf("GetMeetingParticipants error: %v", err)
		}
		if gotPath != "/open-apis/vc/v1/meetings/7000123" ||
			!strings.Contains(gotQuery, "with_participants=true") ||
			!strings.Contains(gotQuery, "user_id_type=open_id") {
			t.Fatalf("unexpected request: path=%q query=%q", gotPath, gotQuery)
		}
		if len(got) != 3 {
			t.Fatalf("expected 3 participants, got %+v", got)
		}
		if got[0].Name != "张三" || got[0].OpenID != "ou_alice" || got[0].IsBot {
			t.Fatalf("unexpected participant[0]: %+v", got[0])
		}
		if got[1].Name != "李四" || got[1].OpenID != "ou_silent" || got[1].IsBot {
			t.Fatalf("unexpected participant[1]: %+v", got[1])
		}
		if got[2].Name != "MeetingBot" || got[2].OpenID != "ou_bot_self" || !got[2].IsBot {
			t.Fatalf("unexpected participant[2]: %+v", got[2])
		}
	})

	t.Run("top-level data.participants fallback and API error handling", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_p", "expire": 7200})
			case "/open-apis/vc/v1/meetings/7000456":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"participants": []any{
							map[string]any{"id": "ou_top_1", "user_name": "王五"},
						},
					},
				})
			case "/open-apis/vc/v1/meetings/7000999":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 99991672,
					"msg":  "no permission",
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		c := NewClient("cli_1", "sec_1", "feishu").WithBaseURL(srv.URL)
		got, err := c.GetMeetingParticipants(context.Background(), "7000456")
		if err != nil || len(got) != 1 || got[0].Name != "王五" || got[0].OpenID != "ou_top_1" {
			t.Fatalf("top-level fallback got=%+v err=%v", got, err)
		}
		if _, err := c.GetMeetingParticipants(context.Background(), "7000999"); err == nil {
			t.Fatal("expected error for 99991672 response")
		}
	})
}
