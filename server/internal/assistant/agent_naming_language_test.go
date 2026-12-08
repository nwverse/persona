package assistant

import "testing"

// UX review G16: an English kebab slug must not be accepted as an Agent title for a Chinese request.
func TestIsSlugAgentTitle(t *testing.T) {
	slugs := []string{
		"list-persona-hub-files",
		"list_persona_hub_files",
		"fix-image-export-now",
		"a-b-c",
	}
	for _, in := range slugs {
		if !isSlugAgentTitle(in) {
			t.Errorf("isSlugAgentTitle(%q) = false, want true", in)
		}
	}
	readable := []string{
		"List persona hub files",
		"整理 Persona 测试目录文件",
		"修复导出图片的问题",
		"Fix image export",
		"fix-bug", // two segments: a terse phrase, not the observed slug shape
		"",
	}
	for _, in := range readable {
		if isSlugAgentTitle(in) {
			t.Errorf("isSlugAgentTitle(%q) = true, want false", in)
		}
	}
}

func TestValidAgentNameRejectsSlug(t *testing.T) {
	if ValidAgentName("list-persona-hub-files") {
		t.Fatal("kebab slug must not be a valid agent name")
	}
	if !ValidAgentName("整理测试目录文件") {
		t.Fatal("a readable Chinese title must be valid")
	}
	if !ValidAgentName("List persona hub files") {
		t.Fatal("a readable English title must be valid")
	}
}

func TestAgentTitleLanguageHint(t *testing.T) {
	cases := []struct {
		first string
		want  string
	}{
		{"[体验测试] Agent 分享测试：请只读地列出 ~/persona-test-hub 目录下的文件", "Chinese"},
		{"请把这个报告翻译成日文并总结", "Chinese"},
		{"この会議の議事録をまとめて", "Japanese"},
		{"List the files in ~/persona-test-hub and summarize them", "English"},
		{"", ""},
		{"~/---...", ""}, // symbols and punctuation only
		{"~/persona-test-hub", "English"}, // Latin-script path words read as English
	}
	for _, tc := range cases {
		if got := agentTitleLanguageHint(tc.first); got != tc.want {
			t.Errorf("agentTitleLanguageHint(%q) = %q, want %q", tc.first, got, tc.want)
		}
	}
}
