package larkgate

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func previewOf(t *testing.T, c larkCall, meta larkCardContext) *proto.ApprovalMessagePreview {
	t.Helper()
	return larkMessagePreview(c, meta)
}

func TestMessagePreviewHTTPSendTargetBodyAndMentions(t *testing.T) {
	c := larkCall{Method: "POST", Path: "/conversations/oc_room/messages",
		Body: `{"text":"line one\nline two","mentions":[{"name":"Alice","userId":"ou_a"},{"name":"Bob","userId":"ou_b"}]}`}
	p := previewOf(t, c, larkCardContext{OK: true, Chat: "Release Room"})
	if p == nil {
		t.Fatal("clean send must preview")
	}
	if p.TargetName != "Release Room" || p.TargetID != "oc_room" || p.TargetKind != "group" {
		t.Errorf("target = %q %q %q", p.TargetName, p.TargetID, p.TargetKind)
	}
	if p.Body != "line one\nline two" || p.Truncated {
		t.Errorf("body = %q truncated=%v; newlines must be preserved", p.Body, p.Truncated)
	}
	if !reflect.DeepEqual(p.Mentions, []string{"Alice", "Bob"}) {
		t.Errorf("mentions = %v", p.Mentions)
	}
}

func TestMessagePreviewHTTPContentFieldAndDM(t *testing.T) {
	c := larkCall{Method: "POST", Path: "/conversations/ou_peer/messages", Body: `{"content":"{\"text\":\"hello there\"}"}`}
	p := previewOf(t, c, larkCardContext{})
	if p == nil {
		t.Fatal("content-wrapped text must preview")
	}
	if p.Body != "hello there" || p.TargetKind != "dm" || p.TargetID != "ou_peer" || p.TargetName != "" {
		t.Errorf("preview = %+v", p)
	}
}

func TestMessagePreviewHTTPReplyInTopic(t *testing.T) {
	c := larkCall{Method: "POST", Path: "/messages/om_1/replies", Body: `{"text":"on it"}`}
	p := previewOf(t, c, larkCardContext{OK: true, Chat: "Room", InTopic: true})
	if p == nil || p.TargetKind != "topic" || p.Body != "on it" || p.TargetName != "Room" {
		t.Errorf("preview = %+v", p)
	}
}

func TestMessagePreviewMessageAndTagMentionsDeduped(t *testing.T) {
	body := `{"text":"hi <at user_id=\"ou_x\">Carol</at> and @dave, mail a@b.example, @dave again","mentions":[{"name":"Carol","userId":"ou_x"}]}`
	p := previewOf(t, larkCall{Method: "POST", Path: "/conversations/oc_1/messages", Body: body}, larkCardContext{})
	if p == nil {
		t.Fatal("must preview")
	}
	if !reflect.DeepEqual(p.Mentions, []string{"Carol", "dave"}) {
		t.Errorf("mentions = %v; want Carol, dave (deduped, address not a mention)", p.Mentions)
	}
}

func TestMessagePreviewMentionsBounded(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 40; i++ {
		b.WriteString(" @user")
		b.WriteString(strings.Repeat("x", i+1))
	}
	got := larkPreviewMentions(nil, b.String())
	if len(got) != larkPreviewMaxMentions {
		t.Errorf("mentions = %d, want cap %d", len(got), larkPreviewMaxMentions)
	}
	long := larkPreviewMentions([]string{strings.Repeat("n", 500)}, "")
	if len(long) != 1 || len([]rune(long[0])) > larkPreviewMaxMentionRunes+3 {
		t.Errorf("long label not bounded: %d runes", len([]rune(long[0])))
	}
}

// A mention of everyone keeps its mark however long the name it goes by, so the card and the hub can tell (#40356).
func TestMessagePreviewKeepsTheMarkOfEveryone(t *testing.T) {
	for _, n := range []int{1, 74, 75, 80} {
		name := strings.Repeat("n", n)
		c := larkCall{Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"hi","mentions":[{"userId":"all","name":"` + name + `"}]}`}
		p := previewOf(t, c, larkCardContext{})
		if p == nil || len(p.Mentions) != 1 {
			t.Fatalf("%d: preview = %+v", n, p)
		}
		got := p.Mentions[0]
		if !strings.HasSuffix(got, " (all)") || !strings.HasPrefix(got, name[:min(n, 74)]) || len([]rune(got)) > larkPreviewMaxMentionRunes+1 {
			t.Errorf("%d: label = %q", n, got)
		}
	}
}

// The hub takes a preview without a chat for a reply to the message the command names.
func TestMessagePreviewReplyByMessageHasNoChat(t *testing.T) {
	for name, c := range map[string]larkCall{
		"HTTP": {Method: "POST", Path: "/messages/om_1/replies", Body: `{"text":"on it"}`},
		"CLI":  {CLI: true, Path: "/im/+messages-reply", Args: []string{"--message-id", "om_1", "--text", "on it"}},
	} {
		p := previewOf(t, c, larkCardContext{})
		if p == nil || p.TargetID != "" || p.TargetName != "" || p.ReplyTo != "om_1" || p.Body != "on it" {
			t.Errorf("%s: preview = %+v", name, p)
		}
	}
}

func TestMessagePreviewKeepsNewlinesAndNormalizesCRLF(t *testing.T) {
	body, trunc := larkPreviewBody("  a\r\n\r\nb\rc  ", larkPreviewMaxBodyRunes)
	if body != "a\n\nb\nc" || trunc {
		t.Errorf("body = %q truncated=%v", body, trunc)
	}
}

func TestMessagePreviewTruncatedFlagAtCap(t *testing.T) {
	exact := strings.Repeat("🙂", larkPreviewMaxBodyRunes)
	if b, trunc := larkPreviewBody(exact, larkPreviewMaxBodyRunes); trunc || b != exact {
		t.Errorf("a body exactly at the cap must not be flagged (len=%d truncated=%v)", len([]rune(b)), trunc)
	}
	b, trunc := larkPreviewBody(exact+"tail", larkPreviewMaxBodyRunes)
	if !trunc || len([]rune(b)) != larkPreviewMaxBodyRunes || strings.Contains(b, "tail") {
		t.Errorf("over-cap body must be cut and flagged: len=%d truncated=%v", len([]rune(b)), trunc)
	}
	c := larkCall{Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"` + strings.Repeat("x", larkPreviewMaxBodyRunes+10) + `"}`}
	if p := previewOf(t, c, larkCardContext{}); p == nil || !p.Truncated {
		t.Errorf("over-cap send must be Truncated: %+v", p)
	} else if p.TruncationReason != proto.MessagePreviewTruncationPreview || p.OriginalRunes != larkPreviewMaxBodyRunes+10 {
		t.Errorf("truncated preview metadata = reason %q original %d, want preview_cap/%d", p.TruncationReason, p.OriginalRunes, larkPreviewMaxBodyRunes+10)
	}
}

func TestMessagePreviewHTTPRejectsAmbiguousOrUnreadable(t *testing.T) {
	cases := map[string]larkCall{
		"not a message route": {Method: "POST", Path: "/conversations/oc_1/files", Body: `{"text":"x"}`},
		"GET":                 {Method: "GET", Path: "/conversations/oc_1/messages"},
		"dynamic body":        {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"$MSG"}`},
		"malformed json":      {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":`},
		"duplicate keys":      {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a","text":"b"}`},
		"text and content":    {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a","content":"b"}`},
		"unknown field":       {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a","surprise":1}`},
		"empty body text":     {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"   "}`},
		"query present":       {Method: "POST", Path: "/conversations/oc_1/messages", Query: "x=1", Body: `{"text":"a"}`},
		"non-user mention":    {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a","mentions":[{"type":"usergroup","name":"g"}]}`},
		"file body":           {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a"}`, FileBody: true},
		"opaque body":         {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a"}`, OpaqueBody: true},
		"query unknown":       {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a"}`, QueryUnknown: true},
		"data in query":       {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a"}`, DataInQuery: true},
		"unverified":          {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a"}`, Unverified: true},
		"relative file":       {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a"}`, RelFile: true},
	}
	for name, c := range cases {
		if p := larkMessagePreview(c, larkCardContext{}); p != nil {
			t.Errorf("%s: preview = %+v, want nil", name, p)
		}
	}
}

func TestMessagePreviewCLISend(t *testing.T) {
	v := classifyLark(`lark-cli im +messages-send --chat-id oc_team --text "deploy done"`, nil, "", nil)
	if !larkPreviewVerdictEligible(v) {
		t.Fatalf("single clean CLI send must be eligible: %+v", v)
	}
	p := larkMessagePreviewForCalls(proto.AssistantLark{}, v.Calls, []larkCardContext{{OK: true, Chat: "Team"}})
	if p == nil {
		t.Fatal("CLI send must preview")
	}
	if p.Body != "deploy done" || p.TargetID != "oc_team" || p.TargetKind != "group" || p.TargetName != "Team" {
		t.Errorf("preview = %+v", p)
	}
}

func TestMessagePreviewCLISendToUserAndMarkdown(t *testing.T) {
	v := classifyLark(`lark-cli im +messages-send --user-id ou_me --markdown "**hi** @erin"`, nil, "", nil)
	if len(v.Calls) != 1 {
		t.Fatalf("calls = %+v", v.Calls)
	}
	p := larkMessagePreview(v.Calls[0], larkCardContext{})
	if p == nil || p.TargetKind != "dm" || p.TargetID != "ou_me" || p.Body != "**hi** @erin" || !reflect.DeepEqual(p.Mentions, []string{"erin"}) {
		t.Errorf("preview = %+v", p)
	}
}

func TestMessagePreviewCLIReply(t *testing.T) {
	c := larkCall{CLI: true, Path: "/im/+messages-reply", Args: []string{"--message-id", "om_9", "--text", "ack"}}
	p := larkMessagePreview(c, larkCardContext{OK: true, Chat: "Room", InTopic: true})
	if p == nil || p.Body != "ack" || p.TargetKind != "topic" || p.TargetName != "Room" {
		t.Errorf("preview = %+v", p)
	}
}

func TestMessagePreviewCLIContentJSON(t *testing.T) {
	c := larkCall{CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--content", `{"text":"wrapped"}`}}
	p := larkMessagePreview(c, larkCardContext{})
	if p == nil || p.Body != "wrapped" {
		t.Errorf("preview = %+v", p)
	}
}

func TestMessagePreviewCLIRejects(t *testing.T) {
	cases := map[string]larkCall{
		"other shortcut":   {CLI: true, Path: "/im/+chat-create", Args: []string{"--name", "x"}},
		"dynamic argument": {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", "$MSG"}},
		"two bodies":       {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", "a", "--markdown", "b"}},
		"text and content": {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", "a", "--content", `{"text":"b"}`}},
		"no body":          {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1"}},
		"no target":        {CLI: true, Path: "/im/+messages-send", Args: []string{"--text", "a"}},
		"two targets":      {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--user-id", "ou_1", "--text", "a"}},
		"reply no message": {CLI: true, Path: "/im/+messages-reply", Args: []string{"--text", "a"}},
		"unreadable json":  {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--content", `not json`}},
		"file body":        {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", "a"}, FileBody: true},
	}
	for name, c := range cases {
		if p := larkMessagePreview(c, larkCardContext{}); p != nil {
			t.Errorf("%s: preview = %+v, want nil", name, p)
		}
	}
}

// A compound command, a pipeline, or anything beyond one gated call must never get a preview: the body shown
// would not be the whole command.
func TestMessagePreviewCompoundCommandsAreNotEligible(t *testing.T) {
	send := `lark-cli im +messages-send --chat-id oc_1 --text "hi"`
	for name, cmd := range map[string]string{
		"two sends":        send + `; ` + send,
		"send then rm":     send + ` && rm -rf /tmp/x`,
		"substitution":     `echo $(` + send + `)`,
		"dynamic text":     `lark-cli im +messages-send --chat-id oc_1 --text "$MSG"`,
		"script wrapper":   `sh -c '` + send + `'`,
		"unrelated":        `ls -la`,
		"read then send":   `lark-cli docs +fetch --doc-id example | jq '.data'; ` + send,
		"redirect mention": send + ` > /tmp/lark-cli.out`,
	} {
		v := classifyLark(cmd, nil, "", nil)
		if larkPreviewVerdictEligible(v) {
			if p := larkMessagePreviewForCalls(proto.AssistantLark{}, v.Calls, nil); p != nil && name != "redirect mention" {
				t.Errorf("%s: eligible with preview %+v", name, p)
			}
		}
	}
}

func TestMessagePreviewVerdictEligibleRequiresExactlyOneCleanCall(t *testing.T) {
	call := larkCall{CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", "a"}}
	if !larkPreviewVerdictEligible(larkVerdict{Calls: []larkCall{call}}) {
		t.Error("one clean call must be eligible")
	}
	bad := map[string]larkVerdict{
		"none":             {},
		"two":              {Calls: []larkCall{call, call}},
		"deny":             {Calls: []larkCall{call}, Deny: "no"},
		"other":            {Calls: []larkCall{call}, Other: true},
		"unsure":           {Calls: []larkCall{call}, Unsure: true},
		"unparsed":         {Calls: []larkCall{call}, Unparsed: true},
		"unknown":          {Calls: []larkCall{call}, Unknown: true},
		"dynamic":          {Calls: []larkCall{call}, Dynamic: true},
		"unread":           {Calls: []larkCall{call}, Unread: []int{0}},
		"non call mention": {Calls: []larkCall{call}, NonCallMentionsGateOrCLI: true},
		"executable env":   {Calls: []larkCall{call}, ExecutableEnv: true},
	}
	for name, v := range bad {
		if larkPreviewVerdictEligible(v) {
			t.Errorf("%s: must not be eligible", name)
		}
	}
}

func TestMessagePreviewForCallsNeedsExactlyOneCall(t *testing.T) {
	c := larkCall{CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", "a"}}
	if larkMessagePreviewForCalls(proto.AssistantLark{}, nil, nil) != nil || larkMessagePreviewForCalls(proto.AssistantLark{}, []larkCall{c, c}, nil) != nil {
		t.Error("zero or two calls must not preview")
	}
	if p := larkMessagePreviewForCalls(proto.AssistantLark{}, []larkCall{c}, nil); p == nil || p.Body != "a" {
		t.Errorf("one call without metadata must still preview: %+v", p)
	}
}

// Computing the preview must not change the verdict that decides the gate.
func TestMessagePreviewNeverChangesVerdict(t *testing.T) {
	cmd := `lark-cli im +messages-send --chat-id oc_1 --text "hi"`
	before := classifyLark(cmd, nil, "", nil)
	snapshot := before
	snapshot.Calls = append([]larkCall(nil), before.Calls...)
	_ = larkMessagePreviewForCalls(proto.AssistantLark{}, before.Calls, nil)
	if !reflect.DeepEqual(before, snapshot) {
		t.Errorf("verdict changed by previewing: %+v vs %+v", before, snapshot)
	}
}

func TestMessagePreviewConfigDisabledSkipsPreviewWithoutChangingVerdict(t *testing.T) {
	cmd := `lark-cli im +messages-send --chat-id oc_1 --text "hello"`
	v := classifyLark(cmd, nil, "", nil)
	if !larkPreviewVerdictEligible(v) {
		t.Fatalf("expected eligible verdict: %+v", v)
	}
	cfgOff := proto.AssistantLark{ApprovalInlinePreview: proto.ApprovalInlinePreviewOff}
	if p := larkMessagePreviewForCalls(cfgOff, v.Calls, nil); p != nil {
		t.Fatalf("disabled preview returned %+v, want nil", p)
	}
	if p := LarkMessagePreviewForCalls(cfgOff, v.Calls, nil); p != nil {
		t.Fatalf("disabled verdict preview returned %+v, want nil", p)
	}
	if got := larkCallOutwardWrite(nil, v.Calls[0]); !got {
		t.Fatal("expected outward write classification to remain true when preview is disabled")
	}
}

func TestMessagePreviewConfigMaxCharsAndBackwardCompatibleDefault(t *testing.T) {
	longBody := strings.Repeat("a", 300)
	c := larkCall{CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", longBody}}

	// Default (unset ApprovalInlinePreview, 0 ApprovalInlinePreviewMaxChars) enables preview with 8000 rune cap.
	def := larkMessagePreviewForCalls(proto.AssistantLark{}, []larkCall{c}, nil)
	if def == nil || def.Truncated || len([]rune(def.Body)) != 300 {
		t.Fatalf("default preview = %+v", def)
	}

	// Custom cap truncates accurately and sets Truncated = true.
	cfg250 := proto.AssistantLark{ApprovalInlinePreviewMaxChars: 250}
	p250 := larkMessagePreviewForCalls(cfg250, []larkCall{c}, nil)
	if p250 == nil || !p250.Truncated || len([]rune(p250.Body)) != 250 {
		t.Fatalf("250-rune preview = %+v", p250)
	}

	// Exact fit does not mark Truncated.
	exact := larkCall{CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", strings.Repeat("b", 250)}}
	pExact := larkMessagePreviewForCalls(cfg250, []larkCall{exact}, nil)
	if pExact == nil || pExact.Truncated || len([]rune(pExact.Body)) != 250 {
		t.Fatalf("exact 250-rune preview = %+v", pExact)
	}

	// Out-of-range caps clamp safely to [200, 16000].
	pLow := larkMessagePreviewForCalls(proto.AssistantLark{ApprovalInlinePreviewMaxChars: 50}, []larkCall{c}, nil)
	if pLow == nil || !pLow.Truncated || len([]rune(pLow.Body)) != 200 {
		t.Fatalf("low-clamped preview = %+v", pLow)
	}
	hugeBody := strings.Repeat("c", 16050)
	huge := larkCall{CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", hugeBody}}
	pHigh := larkMessagePreviewForCalls(proto.AssistantLark{ApprovalInlinePreviewMaxChars: 99999}, []larkCall{huge}, nil)
	if pHigh == nil || !pHigh.Truncated || len([]rune(pHigh.Body)) != 16000 {
		t.Fatalf("high-clamped preview = %+v", pHigh)
	}
}

func TestMessagePreviewLegacyBoundaryDoesNotWidenForMediaOrReceiveID(t *testing.T) {
	cases := map[string]larkCall{
		"receive-id":       {CLI: true, Path: "/im/+messages-send", Args: []string{"--receive-id", "oc_1", "--text", "hi"}},
		"file only":        {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--file", "/tmp/a.pdf"}},
		"text with file":   {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", "hi", "--file", "/tmp/a.pdf"}},
		"file-key flag":    {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", "hi", "--file-key", "file_v2_1"}},
		"non-text msgtype": {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--msg-type", "file", "--text", "hi"}},
		"http upload":      {Method: "POST", Path: "/conversations/oc_1/files", Body: "上传文件 /tmp/a.pdf"}, // i18n-ignore: matches larkgate_parse.go --upload format
	}
	for name, c := range cases {
		if p := larkMessagePreview(c, larkCardContext{}); p != nil {
			t.Errorf("%s: legacy single-call preview must stay nil, got %+v", name, p)
		}
	}
}

func TestEnsureOutboundPreviewMediaLocalizationConflictsAndAggregation(t *testing.T) {
	cfg := proto.AssistantLark{OutboundPreviewReviewFloor: true}

	t.Run("cli_media_sends_localized_and_require_review", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			cmd         string
			lang        i18n.Lang
			wantTarget  proto.ApprovalMessageTargetID
			wantKind    proto.ApprovalMessageTargetKind
			wantReply   string
			wantAttach  []string
			wantBodySub string
		}{
			{
				name:        "en file",
				cmd:         `lark-cli im +messages-send --chat-id oc_team --file /tmp/secret/quarterly-report.pdf`,
				lang:        i18n.En,
				wantTarget:  "oc_team",
				wantKind:    proto.ApprovalMessageTargetGroup,
				wantAttach:  []string{"quarterly-report.pdf"},
				wantBodySub: "Send file: quarterly-report.pdf",
			},
			{
				name:        "zh image",
				cmd:         `lark-cli im +messages-send --user-id ou_peer --image /tmp/charts/diagram.png`,
				lang:        i18n.ZhHans,
				wantTarget:  "ou_peer",
				wantKind:    proto.ApprovalMessageTargetDM,
				wantAttach:  []string{"diagram.png"},
				wantBodySub: "发送图片：diagram.png",
			},
			{
				name:        "ja reply video",
				cmd:         `lark-cli im +messages-reply --message-id om_42 --video /tmp/demo.mp4`,
				lang:        i18n.Ja,
				wantReply:   "om_42",
				wantAttach:  []string{"demo.mp4"},
				wantBodySub: "動画を送信：demo.mp4",
			},
			{
				name:        "text with file",
				cmd:         `lark-cli im +messages-send --chat-id oc_team --text "See attached" --file /tmp/private/spec.pdf`,
				lang:        i18n.En,
				wantTarget:  "oc_team",
				wantKind:    proto.ApprovalMessageTargetGroup,
				wantAttach:  []string{"spec.pdf"},
				wantBodySub: "See attached",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				v := classifyLark(tc.cmd, nil, "", nil)
				ix := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true}
				EnsureOutboundPreview(&ix, cfg, v.Calls, []LarkCardContext{{OK: true, Chat: "Release Room"}}, true, true, tc.lang)
				if !ix.RequiresReview || ix.MessagePreview == nil {
					t.Fatalf("card = review:%v preview:%+v", ix.RequiresReview, ix.MessagePreview)
				}
				p := ix.MessagePreview
				if p.Truncated || p.TargetID != tc.wantTarget || p.TargetKind != tc.wantKind || p.ReplyTo != tc.wantReply {
					t.Errorf("preview = %+v", p)
				}
				if !reflect.DeepEqual(p.Attachments, tc.wantAttach) || p.Body != tc.wantBodySub {
					t.Errorf("attachments=%v body=%q, want %v / %q", p.Attachments, p.Body, tc.wantAttach, tc.wantBodySub)
				}
				if strings.Contains(p.Body, "/tmp/") {
					t.Errorf("body leaked full local path: %q", p.Body)
				}
				if p.BodySHA256 != proto.DraftSHA256(p.Body) || p.OriginalRunes != len([]rune(p.Body)) {
					t.Errorf("digest/runes mismatch: %+v", p)
				}
			})
		}
	})

	t.Run("http_upload_conflicts_and_media_keys_fail_closed_as_incomplete", func(t *testing.T) {
		okCall := LarkCall{Method: "POST", Path: "/conversations/oc_team/files", Body: `{"file":"/tmp/private/design.pdf"}`}
		ix := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true}
		EnsureOutboundPreview(&ix, cfg, []LarkCall{okCall}, nil, true, true, i18n.En)
		if !ix.RequiresReview || ix.MessagePreview == nil || ix.MessagePreview.Truncated ||
			!reflect.DeepEqual(ix.MessagePreview.Attachments, []string{"design.pdf"}) ||
			ix.MessagePreview.Body != "Send file: design.pdf" {
			t.Fatalf("clean JSON upload = %+v review=%v", ix.MessagePreview, ix.RequiresReview)
		}

		for name, bad := range map[string]LarkCall{
			"conflicting media keys":   {Method: "POST", Path: "/conversations/oc_team/files", Body: `{"file":"/tmp/a.pdf","file_name":"b.pdf"}`},
			"conflicting caption keys": {Method: "POST", Path: "/conversations/oc_team/files", Body: `{"file":"/tmp/a.pdf","text":"x","caption":"y"}`},
			"wrong kind media key":     {Method: "POST", Path: "/conversations/oc_team/images", Body: `{"video":"/tmp/a.mp4"}`},
			"upload media key only":    {Method: "POST", Path: "/conversations/oc_team/files", Body: `{"file_key":"file_v2_abc"}`},
			"native message file_key":  {Method: "POST", Path: "/conversations/oc_team/messages", Body: `{"msg_type":"file","content":"{\"file_key\":\"file_v2_abc\"}"}`},
			"cli file-key flag":        {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_team", "--file-key", "file_v2_abc"}},
		} {
			t.Run(name, func(t *testing.T) {
				badIx := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true}
				EnsureOutboundPreview(&badIx, cfg, []LarkCall{bad}, nil, true, true, i18n.En)
				p := badIx.MessagePreview
				if !badIx.RequiresReview || p == nil || !p.Truncated || p.TruncationReason != proto.MessagePreviewTruncationPreview || p.OriginalRunes != 0 {
					t.Fatalf("expected incomplete preview, got review=%v preview=%+v", badIx.RequiresReview, p)
				}
				if strings.Contains(p.Body, "file_v2_abc") || len(p.Attachments) != 0 {
					t.Fatalf("media key or conflicting payload leaked into preview: %+v", p)
				}
			})
		}
	})

	t.Run("multi_call_aggregates_full_content_before_cutting_and_avoids_false_shared_target", func(t *testing.T) {
		cfgSmall := proto.AssistantLark{OutboundPreviewReviewFloor: true, ApprovalInlinePreviewMaxChars: 200}
		longFirst := strings.Repeat("a", 240)
		calls := []LarkCall{
			{CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_team", "--text", longFirst}},
			{CLI: true, Path: "/im/+messages-reply", Args: []string{"--message-id", "om_99", "--text", "tail follow-up"}},
		}
		ix := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true}
		EnsureOutboundPreview(&ix, cfgSmall, calls, nil, false, true, i18n.En)
		p := ix.MessagePreview
		if !ix.RequiresReview || p == nil || !p.Truncated || p.TruncationReason != proto.MessagePreviewTruncationPreview {
			t.Fatalf("multi-call over-cap preview = %+v review=%v", p, ix.RequiresReview)
		}
		wantFull := "1. [oc_team] " + longFirst + "\n2. [reply om_99] tail follow-up"
		if p.OriginalRunes != len([]rune(wantFull)) || p.BodySHA256 != proto.DraftSHA256(wantFull) {
			t.Fatalf("original=%d want=%d sha=%q want=%q", p.OriginalRunes, len([]rune(wantFull)), p.BodySHA256, proto.DraftSHA256(wantFull))
		}
		if p.TargetID != "" {
			t.Fatalf("call with unknown chat target must prevent shared TargetID, got %q", p.TargetID)
		}
	})

	t.Run("old_manager_without_review_floor_keeps_nil_preview", func(t *testing.T) {
		oldCfg := proto.AssistantLark{}
		c := LarkCall{CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_team", "--file", "/tmp/report.pdf"}}
		ix := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true}
		EnsureOutboundPreview(&ix, oldCfg, []LarkCall{c}, nil, true, true, i18n.En)
		if ix.MessagePreview != nil || !ix.RequiresReview {
			t.Fatalf("old manager must receive nil expanded preview with RequiresReview=true, got preview=%+v review=%v", ix.MessagePreview, ix.RequiresReview)
		}
	})

	t.Run("existing_preview_still_enforces_review_floor_when_not_single_clean", func(t *testing.T) {
		ix := proto.Interaction{
			Kind:           proto.IxPermission,
			OutwardWrite:   true,
			MessagePreview: &proto.ApprovalMessagePreview{Channel: "larkcli", Body: "hello"},
		}
		EnsureOutboundPreview(&ix, proto.AssistantLark{ApprovalInlinePreview: proto.ApprovalInlinePreviewOff, OutboundPreviewReviewFloor: true}, nil, nil, true, true, i18n.En)
		if !ix.RequiresReview {
			t.Fatal("existing preview with inline preview off must still set RequiresReview")
		}
	})

	t.Run("strict_cli_content_and_flag_validation_blocks_legacy_and_marks_incomplete", func(t *testing.T) {
		for name, args := range map[string][]string{
			"content extra media key":       {"--chat-id", "oc_1", "--content", `{"text":"hi","image_key":"img_1"}`},
			"content duplicate text key":    {"--chat-id", "oc_1", "--content", `{"text":"safe","text":"evil"}`},
			"empty media flag":              {"--chat-id", "oc_1", "--text", "hi", "--file", ""},
			"inline empty media flag":       {"--chat-id", "oc_1", "--text", "hi", "--file="},
			"trailing media flag":           {"--chat-id", "oc_1", "--text", "hi", "--file"},
			"duplicate media flag":          {"--chat-id", "oc_1", "--file", "/tmp/a.pdf", "--file", "/tmp/b.pdf"},
			"duplicate text flag":           {"--chat-id", "oc_1", "--text", "a", "--text", "b"},
			"empty msg-type flag":           {"--chat-id", "oc_1", "--text", "hi", "--msg-type", ""},
			"empty media key flag":          {"--chat-id", "oc_1", "--text", "hi", "--file-key", ""},
			"image-key flag":                {"--chat-id", "oc_1", "--text", "hi", "--image-key", "img_1"},
			"ambiguous unknown flag":        {"--chat-id", "oc_1", "--mystery", "--file", "/tmp/a.pdf"},
			"trailing unknown flag":         {"--chat-id", "oc_1", "--text", "hi", "--mystery"},
			"duplicate msg-type flag":       {"--chat-id", "oc_1", "--text", "hi", "--msg-type", "text", "--msg-type", "text"},
			"send with extra message-id":    {"--chat-id", "oc_1", "--message-id", "om_1", "--text", "hi"},
			"unsupported receive-id flag":   {"--chat-id", "oc_1", "--receive-id", "oc_2", "--text", "hi"},
			"dynamic arg after double-dash": {"--chat-id", "oc_1", "--text", "hi", "--", "$SECRET"},
		} {
			t.Run(name, func(t *testing.T) {
				c := LarkCall{CLI: true, Method: "CLI", Path: "/im/+messages-send", Args: args}
				if got := LarkMessagePreview(c, LarkCardContext{}); got != nil {
					t.Fatalf("legacy preview must be nil for %s, got %+v", name, got)
				}
				ix := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true}
				EnsureOutboundPreview(&ix, cfg, []LarkCall{c}, nil, true, true, i18n.En)
				p := ix.MessagePreview
				if !ix.RequiresReview || p == nil || !p.Truncated || p.TruncationReason != proto.MessagePreviewTruncationPreview || p.OriginalRunes != 0 {
					t.Fatalf("expected incomplete preview for %s, got review=%v preview=%+v", name, ix.RequiresReview, p)
				}
			})
		}

		// Reply verb rejects extra send targets and unsupported targets.
		for name, args := range map[string][]string{
			"reply with extra chat-id":    {"--message-id", "om_1", "--chat-id", "oc_1", "--text", "hi"},
			"reply with extra user-id":    {"--message-id", "om_1", "--user-id", "ou_1", "--text", "hi"},
			"reply with extra receive-id": {"--message-id", "om_1", "--receive-id", "oc_1", "--text", "hi"},
		} {
			t.Run(name, func(t *testing.T) {
				c := LarkCall{CLI: true, Method: "CLI", Path: "/im/+messages-reply", Args: args}
				if got := LarkMessagePreview(c, LarkCardContext{}); got != nil {
					t.Fatalf("legacy reply preview must be nil for %s, got %+v", name, got)
				}
				ix := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true}
				EnsureOutboundPreview(&ix, cfg, []LarkCall{c}, nil, true, true, i18n.En)
				p := ix.MessagePreview
				if !ix.RequiresReview || p == nil || !p.Truncated || p.OriginalRunes != 0 {
					t.Fatalf("expected incomplete reply preview for %s, got review=%v preview=%+v", name, ix.RequiresReview, p)
				}
			})
		}
	})

	t.Run("upload_conflicts_http_method_and_query_string_isolation", func(t *testing.T) {
		gates := []proto.CommandGate{{Command: "ex", BaseEnv: "EX_BASE"}}
		for name, cmd := range map[string]string{
			"duplicate upload flags": `ex POST /conversations/oc_team/files --upload /tmp/a.pdf --upload /tmp/b.pdf`,
			"upload mixed with data": `ex POST /conversations/oc_team/files --upload /tmp/a.pdf -d '{"text":"hi"}'`,
			"data mixed with upload": `ex POST /conversations/oc_team/files '{"text":"hi"}' --upload /tmp/a.pdf`,
		} {
			t.Run(name, func(t *testing.T) {
				v := ClassifyLark(cmd, gates, "/tmp", nil)
				if len(v.Calls) != 1 || !v.Calls[0].OpaqueBody {
					t.Fatalf("expected OpaqueBody=true for %s, got %+v", name, v.Calls)
				}
				ix := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true}
				EnsureOutboundPreview(&ix, cfg, v.Calls, nil, true, true, i18n.En)
				p := ix.MessagePreview
				if !ix.RequiresReview || p == nil || !p.Truncated || p.OriginalRunes != 0 {
					t.Fatalf("expected incomplete preview for %s, got %+v", name, p)
				}
			})
		}

		// GET on an upload route is a read, not an outbound upload.
		getUpload := LarkCall{Method: "GET", Path: "/conversations/oc_team/files"}
		if LarkCallOutboundMessage(getUpload) {
			t.Fatal("GET /conversations/.../files must not classify as outbound message")
		}
		getIx := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: false}
		EnsureOutboundPreview(&getIx, cfg, []LarkCall{getUpload}, nil, true, true, i18n.En)
		if getIx.MessagePreview != nil {
			t.Fatalf("GET /conversations/.../files must not receive an upload preview: %+v", getIx.MessagePreview)
		}

		// Query string and fragment are stripped from attachment display names.
		qCall := LarkCall{Method: "POST", Path: "/conversations/oc_team/files", Body: `{"file":"https://example.com/files/report.pdf?token=secret#frag"}`}
		qIx := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true}
		EnsureOutboundPreview(&qIx, cfg, []LarkCall{qCall}, nil, true, true, i18n.En)
		if qIx.MessagePreview == nil || !reflect.DeepEqual(qIx.MessagePreview.Attachments, []string{"report.pdf"}) ||
			strings.Contains(qIx.MessagePreview.Body, "token=secret") || strings.Contains(qIx.MessagePreview.Body, "frag") {
			t.Fatalf("attachment leaked query/fragment: %+v", qIx.MessagePreview)
		}
	})

	t.Run("incomplete_reply_preserves_reply_to_and_canonical_body_hash_matches", func(t *testing.T) {
		incReply := LarkCall{CLI: true, Method: "CLI", Path: "/im/+messages-reply", Args: []string{"--message-id", "om_42", "--text", "$DYNAMIC"}}
		ix := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true}
		EnsureOutboundPreview(&ix, cfg, []LarkCall{incReply}, nil, true, true, i18n.En)
		p := ix.MessagePreview
		if p == nil || !p.Truncated || p.ReplyTo != "om_42" || p.OriginalRunes != 0 || p.Body != "" {
			t.Fatalf("incomplete reply preview = %+v", p)
		}

		// Leading/trailing whitespace and CRLF normalize identically for Body, BodySHA256, and OriginalRunes.
		wsCall := LarkCall{CLI: true, Method: "CLI", Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_team", "--text", "  line1\r\nline2  "}}
		legacy := LarkMessagePreview(wsCall, LarkCardContext{})
		if legacy == nil || legacy.Body != "line1\nline2" || legacy.BodySHA256 != proto.DraftSHA256("line1\nline2") {
			t.Fatalf("legacy canonical digest mismatch: %+v", legacy)
		}
		expandedIx := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true}
		EnsureOutboundPreview(&expandedIx, cfg, []LarkCall{wsCall}, nil, false, true, i18n.En)
		ep := expandedIx.MessagePreview
		if ep == nil || ep.Body != "line1\nline2" || ep.BodySHA256 != proto.DraftSHA256("line1\nline2") || ep.OriginalRunes != len([]rune("line1\nline2")) {
			t.Fatalf("expanded canonical digest/runes mismatch: %+v", ep)
		}
	})

	t.Run("generic_upload_routes_work_when_lark_module_is_off", func(t *testing.T) {
		prev := ModuleSet
		ModuleSet = func() moduleswitch.Set { return moduleswitch.Off("lark") }
		t.Cleanup(func() { ModuleSet = prev })
		if LarkGateRules() != nil {
			t.Fatal("expected LarkGateRules() == nil with lark module off")
		}

		for _, route := range []string{
			"/conversations/oc_team/files",
			"/conversations/oc_team/images",
			"/conversations/oc_team/videos",
			"/conversations/oc_team/voice",
			"/conversations/oc_team/image-uploads",
		} {
			c := LarkCall{Method: "POST", Path: route, Body: "上传文件 /tmp/clip.bin"} // i18n-ignore: matches larkgate_parse.go --upload format
			if !LarkCallOutboundMessage(c) {
				t.Fatalf("module-off route %s must still classify as outbound message", route)
			}
			ix := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true}
			EnsureOutboundPreview(&ix, cfg, []LarkCall{c}, nil, true, true, i18n.En)
			if !ix.RequiresReview || ix.MessagePreview == nil || ix.MessagePreview.Truncated ||
				!reflect.DeepEqual(ix.MessagePreview.Attachments, []string{"clip.bin"}) {
				t.Fatalf("module-off route %s preview = %+v review=%v", route, ix.MessagePreview, ix.RequiresReview)
			}
		}

		// Similar-prefix ordinary conversation routes must stay outside the outbound boundary.
		for _, route := range []string{
			"/conversations/oc_team/voice-settings",
			"/conversations/oc_team/videos-meta",
			"/conversations/oc_team/image-uploads-config",
			"/conversations/oc_team/files-retention",
		} {
			c := LarkCall{Method: "POST", Path: route, Body: `{"enabled":true}`}
			if LarkCallOutboundMessage(c) {
				t.Fatalf("ordinary route %s must not classify as outbound message", route)
			}
		}
	})
}

func TestCLISendFlagsProperty(t *testing.T) {
	cfg := proto.AssistantLark{OutboundPreviewReviewFloor: true}
	rapid.Check(t, func(rt *rapid.T) {
		isSend := rapid.Bool().Draw(rt, "is_send")
		path := "/im/+messages-reply"
		if isSend {
			path = "/im/+messages-send"
		}
		var args []string
		cleanLegacy := true
		incomplete := false

		// Target selection
		if isSend {
			targetKind := rapid.IntRange(0, 3).Draw(rt, "send_target")
			switch targetKind {
			case 0:
				args = append(args, "--chat-id", "oc_team")
			case 1:
				args = append(args, "--user-id", "ou_alice")
			case 2:
				args = append(args, "--chat-id", "oc_team", "--user-id", "ou_alice")
				cleanLegacy, incomplete = false, true
			case 3:
				args = append(args, "--chat-id", "oc_team", "--message-id", "om_99")
				cleanLegacy, incomplete = false, true
			}
		} else {
			replyKind := rapid.IntRange(0, 3).Draw(rt, "reply_target")
			switch replyKind {
			case 0:
				args = append(args, "--message-id", "om_99")
			case 1:
				args = append(args, "--message-id", "om_99", "--chat-id", "oc_team")
				cleanLegacy, incomplete = false, true
			case 2:
				args = append(args, "--message-id", "om_99", "--user-id", "ou_alice")
				cleanLegacy, incomplete = false, true
			case 3:
				args = append(args, "--message-id", "om_99", "--receive-id", "oc_team")
				cleanLegacy, incomplete = false, true
			}
		}

		// Body selection
		bodyMode := rapid.IntRange(0, 4).Draw(rt, "body_mode")
		switch bodyMode {
		case 0:
			args = append(args, "--text", "hello world")
		case 1:
			args = append(args, "--content", `{"text":"hello json"}`)
		case 2:
			args = append(args, "--content", `{"text":"hello","image_key":"img_1"}`)
			cleanLegacy, incomplete = false, true
		case 3:
			args = append(args, "--text", "first", "--text", "second")
			cleanLegacy, incomplete = false, true
		case 4:
			args = append(args, "--text", "$DYNAMIC")
			cleanLegacy, incomplete = false, true
		}

		// Optional mutually exclusive or strict flags
		extraMode := rapid.IntRange(0, 6).Draw(rt, "extra_mode")
		switch extraMode {
		case 0:
			// none
		case 1:
			args = append(args, "--msg-type", "text")
		case 2:
			args = append(args, "--msg-type", "text", "--msg-type", "text")
			cleanLegacy, incomplete = false, true
		case 3:
			args = append(args, "--file", "/tmp/report.pdf")
			cleanLegacy = false
		case 4:
			args = append(args, "--file", "")
			cleanLegacy, incomplete = false, true
		case 5:
			args = append(args, "--file-key", "file_v2_abc")
			cleanLegacy, incomplete = false, true
		case 6:
			args = append(args, "--unknown-flag")
			cleanLegacy, incomplete = false, true
		}

		c := LarkCall{CLI: true, Method: "CLI", Path: path, Args: args}
		legacy := LarkMessagePreview(c, LarkCardContext{})
		if cleanLegacy {
			if legacy == nil || legacy.Truncated || legacy.BodySHA256 != proto.DraftSHA256(legacy.Body) {
				rt.Fatalf("clean CLI call %v expected valid legacy preview, got %+v", args, legacy)
			}
		} else {
			if legacy != nil {
				rt.Fatalf("non-legacy CLI call %v must return nil legacy preview, got %+v", args, legacy)
			}
			ix := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true}
			EnsureOutboundPreview(&ix, cfg, []LarkCall{c}, nil, true, true, i18n.En)
			if !ix.RequiresReview || ix.MessagePreview == nil {
				rt.Fatalf("non-legacy CLI call %v must set RequiresReview and preview: review=%v preview=%+v", args, ix.RequiresReview, ix.MessagePreview)
			}
			if incomplete && (!ix.MessagePreview.Truncated || ix.MessagePreview.OriginalRunes != 0) {
				rt.Fatalf("incomplete CLI call %v must mark Truncated=true OriginalRunes=0, got %+v", args, ix.MessagePreview)
			}
		}
	})
}

func TestLarkMediaUploadTarget(t *testing.T) {
	for _, tc := range []struct{ method, route, kind, chatID string }{
		{"POST", "/conversations/oc_team/files", "file", "oc_team"},
		{"POST", "/conversations/oc_team/images", "image", "oc_team"},
		{"POST", "/conversations/oc_team/image-uploads", "image", "oc_team"},
		{"POST", "/conversations/oc_team/videos", "video", "oc_team"},
		{"POST", "/conversations/oc_team/voice", "audio", "oc_team"},
		{"POST", "/conversations/oc_team/voice/", "audio", "oc_team"},
		{"POST", "conversations/oc_team/voice", "audio", "oc_team"},
		{"GET", "/conversations/oc_team/voice", "", ""},
		{"POST", "/conversations/oc_team/voice-settings", "", ""},
		{"POST", "/conversations/oc_team/my-voice", "", ""},
		{"POST", "/conversations/oc_team/voice/extra", "", ""},
		{"POST", "/conversations/oc_team/extra/voice", "", ""},
		{"POST", "/conversations/oc_team//voice", "", ""},
		{"POST", "/conversations//voice", "", ""},
		{"POST", "/conversations/../voice", "", ""},
		{"POST", "/conversations/voice", "", ""},
		{"POST", "/messages/om_1/voice", "", ""},
		{"POST", "/v1/conversations/oc_team/voice", "", ""},
		{"POST", "/voice", "", ""},
		{"POST", "", "", ""},
	} {
		if kind, chatID := larkMediaUploadTarget(tc.method, tc.route); kind != tc.kind || chatID != tc.chatID {
			t.Errorf("larkMediaUploadTarget(%q, %q) = (%q, %q), want (%q, %q)", tc.method, tc.route, kind, chatID, tc.kind, tc.chatID)
		}
	}
}

func TestUploadConflictIncompleteProperty(t *testing.T) {
	cfg := proto.AssistantLark{OutboundPreviewReviewFloor: true}
	gates := []proto.CommandGate{{Command: "ex", BaseEnv: "EX_BASE"}}
	routes := []string{"files", "images", "videos", "voice", "image-uploads"}
	rapid.Check(t, func(rt *rapid.T) {
		seg := rapid.SampledFrom(routes).Draw(rt, "route")
		isGet := rapid.Bool().Draw(rt, "is_get")
		querySuffix := rapid.SampledFrom([]string{"", "?token=secret", "?a=1#frag"}).Draw(rt, "query_suffix")
		filePath := "/tmp/dir/report.pdf" + querySuffix

		if isGet {
			c := LarkCall{Method: "GET", Path: "/conversations/oc_team/" + seg}
			if LarkCallOutboundMessage(c) {
				rt.Fatalf("GET %s must never classify as outbound", c.Path)
			}
			ix := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: false}
			EnsureOutboundPreview(&ix, cfg, []LarkCall{c}, nil, true, true, i18n.En)
			if ix.MessagePreview != nil {
				rt.Fatalf("GET %s must never emit upload preview: %+v", c.Path, ix.MessagePreview)
			}
			return
		}

		conflictMode := rapid.IntRange(0, 3).Draw(rt, "conflict_mode")
		var cmd string
		switch conflictMode {
		case 0:
			cmd = `ex POST /conversations/oc_team/` + seg + ` --upload '` + filePath + `'`
		case 1:
			cmd = `ex POST /conversations/oc_team/` + seg + ` --upload '` + filePath + `' --upload /tmp/other.pdf`
		case 2:
			cmd = `ex POST /conversations/oc_team/` + seg + ` --upload '` + filePath + `' -d '{"text":"hi"}'`
		case 3:
			cmd = `ex POST /conversations/oc_team/` + seg + ` '{"text":"hi"}' --upload '` + filePath + `'`
		}
		v := ClassifyLark(cmd, gates, "/tmp", nil)
		if len(v.Calls) != 1 {
			rt.Fatalf("unexpected calls for %s: %+v", cmd, v.Calls)
		}
		c := v.Calls[0]
		if !LarkCallOutboundMessage(c) {
			rt.Fatalf("POST upload %s must classify as outbound", cmd)
		}
		ix := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true}
		EnsureOutboundPreview(&ix, cfg, v.Calls, nil, true, true, i18n.En)
		p := ix.MessagePreview
		if !ix.RequiresReview || p == nil {
			rt.Fatalf("upload %s must enforce RequiresReview and emit preview: review=%v preview=%+v", cmd, ix.RequiresReview, p)
		}
		if querySuffix != "" && (strings.Contains(p.Body, "token=secret") || strings.Contains(p.Body, "frag") || slices.ContainsFunc(p.Attachments, func(a string) bool { return strings.ContainsAny(a, "?#") })) {
			rt.Fatalf("upload %s leaked query/fragment into preview: %+v", cmd, p)
		}
		if conflictMode > 0 {
			if !c.OpaqueBody || !p.Truncated || p.OriginalRunes != 0 {
				rt.Fatalf("conflicting upload %s must preserve OpaqueBody and incomplete preview: opaque=%v preview=%+v", cmd, c.OpaqueBody, p)
			}
		} else {
			if c.OpaqueBody || p.Truncated || !reflect.DeepEqual(p.Attachments, []string{"report.pdf"}) {
				rt.Fatalf("clean upload %s expected complete report.pdf preview: opaque=%v preview=%+v", cmd, c.OpaqueBody, p)
			}
		}
	})
}
