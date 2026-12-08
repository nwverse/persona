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
		// Review finding 1: kanji-heavy Japanese with hiragana must be Japanese, not Chinese.
		{"議事録を作成して共有する", "Japanese"},
		{"この会議の議事録をまとめて", "Japanese"},
		// Other scripts must not be misclassified as English via the old < 0x2FF0 range.
		{"Создай протокол встречи и поделись им", ""}, // Russian (Cyrillic)
		{"أنشئ محضر الاجتماع وشاركه", ""},              // Arabic
		{"צור פרוטוקול פגישה", ""},                     // Hebrew
		// An English request that quotes Chinese: the quoted span is stripped before counting, so the
		// outer English request wins instead of the quoted Chinese (round 2 finding 3).
		{`Translate "请把报告翻译成英文" to English`, "English"},
		// Round 2 finding 3: short outer requests with quoted foreign material keep the outer language.
		{`Hi "你好"`, "English"},
		{`Translate "こんにちは" to English`, "English"},
		{`"你好"`, ""}, // quoted material alone, no outer request language: do not guess
		// Round 3 finding 2: boundary ASCII single quotes and CJK 『』 quotes strip like double quotes.
		{`Hi '你好'`, "English"},
		{`Translate 『こんにちは』 to English`, "English"},
		// Apostrophes inside contractions are not quote delimiters and must not change the hint.
		{"Don't rename the file and summarize the meeting", "English"},
		// The observed G16 Chinese request with embedded Latin product/path terms stays Chinese-dominant.
		{"[体验测试] Agent 分享测试：请只读地列出 ~/persona-test-hub 目录下的文件", "Chinese"},
		{"请把这个报告翻译成日文并总结", "Chinese"},
		{"List the files in ~/persona-test-hub and summarize them", "English"},
		{"Fix the image export flow and add tests", "English"},
		{"", ""},
		{"~/---...", ""}, // symbols and punctuation only
	}
	for _, tc := range cases {
		if got := agentTitleLanguageHint(tc.first); got != tc.want {
			t.Errorf("agentTitleLanguageHint(%q) = %q, want %q", tc.first, got, tc.want)
		}
	}
}

func TestAgentNamingLanguageSourcePrefersRecentUserLine(t *testing.T) {
	// Ambiguous opening (Russian) with a clear recent Chinese subject uses the recent user line.
	first := "Сделай задачу"
	recent := "user: 帮我整理季度报告\nassistant: 好的"
	if got := agentTitleLanguageHint(agentNamingLanguageSource(first, recent)); got != "Chinese" {
		t.Fatalf("recent user line should clarify the language, got %q", got)
	}
	// A high-confidence opening is kept even when recent dialogue is present.
	if got := agentNamingLanguageSource("議事録を作成して共有する", "user: 別の話\nassistant: ok"); got != "議事録を作成して共有する" {
		t.Fatalf("high-confidence first message should win, got %q", got)
	}
}
