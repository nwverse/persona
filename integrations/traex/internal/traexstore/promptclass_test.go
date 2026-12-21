package traexstore

import (
	"testing"

	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"
)

// P2-5: only real user questions start turns; canonical auto records excluded.
func TestRound2IsPagePromptAutomaticTemplates(t *testing.T) {
	real := []string{
		"帮我看一下这个报错怎么修",
		"继续刚才的任务",
	}
	for _, text := range real {
		it := runtimesdk.SessionItem{Role: "user", Kind: "text", Text: text}
		if !isPagePrompt(it) {
			t.Fatalf("real prompt %q must count", text)
		}
	}

	automatic := []string{
		"⏰（Persona 叫醒你，第 1 次）\n请检查节点状态",
		"⏰ 每日备份（你之前安排的跟进）",
		"⏰ 每周检查（定时任务，每 7 天）",
		"<scheduled-task user_initiated=\"false\"><task>backup</task></scheduled-task>",
		"<scheduled-task>{\"user_initiated\":false}</scheduled-task>",
		"📋 督办：请跟进部署\n这是 Persona 的督办消息",
		"🔔 任务「构建」完成\n这是 Persona 的任务通知",
		"📥 收件箱事件「新邮件」\n这是 Persona 的收件箱通知",
		"🔔 你 有一条通知\n（这是 Persona 的通知，不是用户在这里发的消息。）",
		"⚠️ 运行你的 node 刚重启过",
		"⏰（Persona 叫你接着做）",
		"<persona-wake>wake</persona-wake>",
		"<persona-inbox>inbox</persona-inbox>",
		"<persona-answer-again />",
		"This is an event reported by an extension, not a message from the user.",
		`<persona-context kind="supervise">context</persona-context>
帮我处理`,
		"Content of persona-context://x:\n<persona-context kind=\"patrol\">p</persona-context>",
	}
	for _, text := range automatic {
		it := runtimesdk.SessionItem{Role: "user", Kind: "text", Text: text}
		if isPagePrompt(it) {
			t.Fatalf("automatic record must not count as a page prompt: %q", text)
		}
	}

	// Explicit user provenance wins over an embedded automatic template.
	protected := []runtimesdk.SessionItem{
		{Role: "user", Kind: "text", ClientMsgID: "cli-1", Text: "⏰（Persona 叫醒你，第 1 次）"},
		{Role: "user", Kind: "image", Text: ""},
		{Role: "user", Kind: "text", Text: "<scheduled-task user_initiated=\"true\">x</scheduled-task>"},
		{Role: "user", Kind: "text", Text: "<scheduled-task>{\"user_initiated\":true}</scheduled-task>"},
		{Role: "user", Kind: "text", Text: `<persona-context kind="message-source">{"author":"user"}</persona-context>`},
		{Role: "user", Kind: "text", Text: `{"author":"user","kind":"note"}`},
	}
	for _, it := range protected {
		if !isPagePrompt(it) {
			t.Fatalf("user-provenance record must count: %+v", it)
		}
	}

	// Non-user / wrong kinds never count.
	if isPagePrompt(runtimesdk.SessionItem{Role: "assistant", Kind: "text", Text: "q"}) {
		t.Fatal("assistant item must not be a page prompt")
	}
	if isPagePrompt(runtimesdk.SessionItem{Role: "user", Kind: "tool_result", Text: "q"}) {
		t.Fatal("tool_result kind must not be a page prompt")
	}
}

func TestLeadingContextBlockHandlesTagPrefixesAndNestedSelfClosingTags(t *testing.T) {
	cases := []struct {
		name string
		text string
	}{
		{
			name: "longer tag prefix before nested same-name context block",
			text: "<persona-context kind=\"env\"><persona-context-note>x</persona-context-note><persona-context>inner</persona-context> tail</persona-context>\n<persona-wake>wake</persona-wake>",
		},
		{
			name: "nested self-closing context tag with attributes",
			text: "<persona-context kind=\"patrol\"><persona-context kind=\"meta\" /></persona-context>\ncheck status",
		},
		{
			name: "nested compact self-closing context tag",
			text: "<persona-context kind=\"supervise\"><persona-context/></persona-context>\ncheck status",
		},
		{
			name: "outer compact self-closing context tag before automatic marker",
			text: "<persona-context/>\n<persona-wake>wake</persona-wake>",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			it := runtimesdk.SessionItem{Role: "user", Kind: "text", Text: tc.text}
			if isPagePrompt(it) {
				t.Fatalf("automatic record was misclassified as a real user prompt: %q", tc.text)
			}
		})
	}
}
