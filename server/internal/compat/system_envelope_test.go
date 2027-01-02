package compat

import (
	"strings"
	"testing"
)

func TestStripSystemEnvelopeStructuredSuffixes(t *testing.T) {
	const question = "Inspect alpha-gateway deployment status"
	tests := []struct {
		name string
		raw  string
	}{
		{
			name: "bot attachments",
			raw: question + "\n\n<persona-context kind=\"attachments\">\n" +
				"Attachments (saved on this computer):\n/tmp/example-node/alpha-gateway/a.pdf\n</persona-context>",
		},
		{
			name: "channel attachments and unsupported items",
			raw: question + "\n\n<persona-context kind=\"attachments\">\n" +
				"Attachments (saved on this computer):\n/tmp/example-node/alpha-gateway/a.pdf\n</persona-context>\n\n" +
				"<persona-context kind=\"channel-meta\">(WeChat also sent these items, which the bot cannot forward: a video)</persona-context>",
		},
		{
			name: "non-leading context block",
			raw:  "<persona-context kind=\"quote\">quoted example-node text</persona-context>\n" + question,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := StripSystemEnvelope(tc.raw); got != question {
				t.Fatalf("StripSystemEnvelope() = %q, want %q", got, question)
			}
		})
	}
}

func TestStripSystemEnvelopeLegacyPlainTextSuffixes(t *testing.T) {
	const question = "Inspect alpha-gateway"
	tests := []struct {
		name   string
		suffix string
	}{
		{"english attachments", "\n\nAttachments (saved on this computer):\n/tmp/example-node/alpha/a.pdf"},
		{"chinese attachments", "\n\n附件（已存到这台电脑上）：\n/home/example/example-node/alpha/a.pdf"},
		{"japanese attachments", "\n\n添付ファイル（このコンピューターに保存済み）：\n/tmp/example-node/alpha/a.pdf"},
		{"english unsupported", "\n\n(WeChat also sent these items, which the bot cannot forward: a video)"},
		{"chinese unsupported", "\n\n（微信里还发来了这些，机器人还不能转交：一段视频）"},
		{"japanese unsupported", "\n\n（WeChat から次の項目も届きましたが、ボットは転送できません：動画）"},
		{"files then unsupported", "\n\nAttachments (saved on this computer):\n/tmp/a.pdf\n" +
			"(WeChat also sent these items, which the bot cannot forward: a video)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := StripSystemEnvelope(question + tc.suffix); got != question {
				t.Fatalf("StripSystemEnvelope() = %q, want %q", got, question)
			}
		})
	}
}

func TestStripSystemEnvelopeA2AHeaders(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{"plain answer marker", "A2A task-42 answer\nInspect alpha-gateway"},
		{"plain task marker", "A2A task task-42 failed\na2a_report failed"},
		{"english task envelope", "Persona A2A task task-42 from example-node/session is input_required.\nUse a2a_send to answer.\n\nWhich target?"},
		{"urgent english task envelope", "[URGENT] High-priority A2A message; prioritize handling this request.\n" +
			"Persona A2A task task-42 from example-node/session is submitted.\nUse a2a_report."},
		{"chinese task envelope", "Persona A2A 任务 task-42 来自 example-node/session，状态为 submitted。\n用任务 ID 调用 a2a_report。"},
		{"japanese task envelope", "example-node/session からの Persona A2A タスク task-42。現在の状態は submitted です。\na2a_report を使ってください。"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := StripSystemEnvelope(tc.raw); got != "" {
				t.Fatalf("StripSystemEnvelope() = %q, want empty for A2A delivery", got)
			}
		})
	}

	const ownerText = "Please explain why A2A task-42 answer appears in this example."
	if got := StripSystemEnvelope(ownerText); got != ownerText {
		t.Fatalf("ordinary user prose changed: got %q, want %q", got, ownerText)
	}
}

func TestStripSystemEnvelopePreservesProtectedUserText(t *testing.T) {
	marker := "<persona-context kind=\"message-source\" title=\"\">\n" +
		"{\"author\":\"user\"}\n</persona-context>"
	body := "A2A task-42 answer\nThe owner pasted this envelope and asks about alpha-gateway."
	raw := marker + "\n" + body
	if got := StripSystemEnvelope(raw); got != body {
		t.Fatalf("protected user text changed:\ngot  %q\nwant %q", got, body)
	}
	if got := StripSystemEnvelopePreservingOwner(raw); got != raw {
		t.Fatalf("owner-marker-preserving clean changed the forwarding envelope:\ngot  %q\nwant %q", got, raw)
	}
}

func TestStripSystemEnvelopeDeliveredMessageSourceIsNotOwnerQuery(t *testing.T) {
	raw := "<persona-context kind=\"message-source\" title=\"\">\n" +
		"{\"kind\":\"conversation\",\"conversation_id\":\"example\"}\n</persona-context>\n" +
		"A2A task-42 answer\na2a_report"
	if got := StripSystemEnvelope(raw); got != "" {
		t.Fatalf("StripSystemEnvelope() = %q, want empty for a delivered source", got)
	}
}

func TestStripSystemEnvelopeLongPrefixDoesNotConsumeUserBody(t *testing.T) {
	raw := "<persona-context kind=\"context\" title=\"quoted history\">\n" +
		strings.Repeat("quoted example-node notify_user ask_user ", 200) + "\n</persona-context>\n" +
		"Inspect alpha-gateway"
	got := StripSystemEnvelope(raw)
	if got != "Inspect alpha-gateway" {
		t.Fatalf("StripSystemEnvelope() = %q, want only the short user body", got)
	}
	if len(got) > 4096 {
		t.Fatalf("cleaned query is %d bytes, still above the node's 4096-byte budget", len(got))
	}
}

func TestStripSystemEnvelopeUnclosedLeadingBlockIsSystem(t *testing.T) {
	raw := "<persona-context kind=\"context\" title=\"quoted history\">" + strings.Repeat("x", 4096) + "\nInspect alpha-gateway"
	if got := StripSystemEnvelope(raw); got != "" {
		t.Fatalf("StripSystemEnvelope() = %q, want empty for an unclosed leading system block", got)
	}
}

func TestStripSystemEnvelopePreservingOwnerKeepsWorkspaceShell(t *testing.T) {
	const question = "Inspect alpha-gateway"
	raw := "<persona-context kind=\"workspace\" title=\"Project\" machine=\"box\" cwd=\"/work/project\">" +
		strings.Repeat("rendered workspace instructions ", 40) + "</persona-context>\n" + question
	want := `<persona-context kind="workspace" machine="box" cwd="/work/project"></persona-context>` + "\n" + question
	if got := StripSystemEnvelopePreservingOwner(raw); got != want {
		t.Fatalf("preserving cleaner = %q, want %q", got, want)
	}
	if got := StripSystemEnvelope(raw); got != question {
		t.Fatalf("hub entity cleaner = %q, want only the owner text", got)
	}

	// A quote block ahead of the workspace block is removed while the shell survives.
	mixed := `<persona-context kind="quote">quoted example-node text</persona-context>` + "\n" + raw
	if got := StripSystemEnvelopePreservingOwner(mixed); got != want {
		t.Fatalf("mixed preserving cleaner = %q, want %q", got, want)
	}

	// A workspace block without machine/cwd cannot bind a project and is removed whole.
	noAttrs := `<persona-context kind="workspace" title="Project">body</persona-context>` + "\n" + question
	if got := StripSystemEnvelopePreservingOwner(noAttrs); got != question {
		t.Fatalf("workspace shell without attributes = %q, want %q", got, question)
	}
}

func TestStripSystemEnvelopeLegacyMentionUnsupportedSuffixes(t *testing.T) {
	const question = "Inspect alpha-gateway"
	tests := []struct {
		name string
		line string
	}{
		{"english mention", "(Example Chat also sent these, which the channel cannot forward: a video)"},
		{"japanese mention", "（Example Chat でも以下が送信されましたが、チャンネル経由では渡せません：動画）"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := StripSystemEnvelope(question + "\n" + tc.line); got != question {
				t.Fatalf("StripSystemEnvelope() = %q, want %q", got, question)
			}
		})
	}
}

func TestKnownA2ATaskStateIncludesAuthRequired(t *testing.T) {
	if !knownA2ATaskState("auth_required") {
		t.Fatal("auth_required must be a recognized A2A task state")
	}
	if !IsA2ASystemEnvelope("Persona A2A task task-42 from example-node is auth_required.\nUse a2a_send.") {
		t.Fatal("an auth_required A2A task header must be recognized")
	}
}

func TestHasCanonicalRelayBlockRequiresContextKindAndTitle(t *testing.T) {
	canonical := `<persona-context kind="context" title="来自对话「example-node」" url="">` +
		"这条消息不是用户本人发的，是 Persona 的另一段对话（conv-1）用 conversation_send 发来的，第 1 跳（最多 3 跳）。" +
		"</persona-context>\nOwner question"
	if !hasCanonicalRelayBlock(canonical) {
		t.Fatal("the canonical relay block must be recognized")
	}
	// A channel quote/forward block that happens to quote the relay wording is ordinary data:
	// generic block stripping leaves the owner text, and the relay shortcut must not empty it.
	quoted := `<persona-context kind="quote" title="Quoted message">` +
		"这条消息不是用户本人发的，是 Persona 的另一段对话（conv-1）用 conversation_send 发来的，第 1 跳（最多 3 跳）。" +
		"</persona-context>\nOwner question"
	if got := StripSystemEnvelope(quoted); got != "Owner question" {
		t.Fatalf("quoted relay wording cleaned to %q, want the owner text", got)
	}
	// The same body without the canonical title prefix is not the canonical relay envelope.
	untitled := `<persona-context kind="context" title="Quoted message">` +
		"这条消息不是用户本人发的，是 Persona 的另一段对话（conv-1）用 conversation_send 发来的，第 1 跳（最多 3 跳）。" +
		"</persona-context>\nOwner question"
	if got := StripSystemEnvelope(untitled); got != "Owner question" {
		t.Fatalf("non-canonical relay wording cleaned to %q, want the owner text", got)
	}
}

// The owner marker protects the turn's provenance, but generated blocks that follow it must still
// be removed so a long workspace/quote block cannot push the owner's A2A-shaped question past the
// node's 4096-byte clip (ma-review #52711 P2).
func TestStripSystemEnvelopeProtectedBodyStillStripsFollowingBlocks(t *testing.T) {
	const question = "A2A task-42 answer\nPlease explain alpha-gateway."
	marker := `<persona-context kind="message-source" title="">{"author":"user"}</persona-context>`
	quote := `<persona-context kind="quote" title="Quoted">` + strings.Repeat("quoted ", 2000) + `</persona-context>`
	workspace := `<persona-context kind="workspace" machine="box" cwd="/work/project">` +
		strings.Repeat("workspace ", 2000) + `</persona-context>`
	raw := marker + "\n" + quote + "\n" + workspace + "\n" + question

	plain := StripSystemEnvelope(raw)
	if !strings.Contains(plain, "alpha-gateway") || strings.Contains(plain, "quoted ") ||
		strings.Contains(plain, "workspace ") {
		t.Fatalf("plain cleaner kept scaffolding or lost the question: %q", plain)
	}
	preserving := StripSystemEnvelopePreservingOwner(raw)
	if !strings.HasPrefix(preserving, `<persona-context kind="message-source"`) ||
		strings.Contains(preserving, "quoted ") || strings.Contains(preserving, "workspace workspace") ||
		!strings.Contains(preserving, `kind="workspace"`) || !strings.Contains(preserving, `cwd="/work/project"`) ||
		!strings.Contains(preserving, "alpha-gateway") {
		t.Fatalf("preserving cleaner must keep marker, workspace shell and body: %q", preserving)
	}
	if len(preserving) > 4096 {
		t.Fatalf("preserving query %d bytes exceeds the node clip budget", len(preserving))
	}
}
