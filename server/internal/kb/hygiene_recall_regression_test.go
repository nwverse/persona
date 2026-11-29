package kb

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFindTopicStripsParenthesizedAliases(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	topics := []*Topic{
		{Slug: "account-security", Name: "Account Security", Aliases: []string{"Auth Safety", "Login Audit"}},
		{Slug: "zh-sec", Name: "账号安全与管理", Aliases: []string{"账号安全", "账号管理"}},
	}
	if got := s.findTopic("账号安全与管理（账号安全、账号管理）", topics); got == nil || got.Slug != "zh-sec" {
		t.Fatalf("findTopic(zh shown form) = %v, want zh-sec", got)
	}
	if got := s.findTopic("Account Security (Auth Safety, Login Audit)", topics); got == nil || got.Slug != "account-security" {
		t.Fatalf("findTopic(en shown form) = %v, want account-security", got)
	}
	if got := s.findTopic("Login Audit (extra note)", topics); got == nil || got.Slug != "account-security" {
		t.Fatalf("findTopic(alias shown form) = %v, want account-security", got)
	}
}

func TestStripLeadingH1PreventsDuplicateProjectHeading(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"# Alpha\n\n## Goal\nShip fast", "## Goal\nShip fast"},
		{"  # Alpha\nBody line", "Body line"},
		{"## Goal\nKeep H2", "## Goal\nKeep H2"},
		{"Plain paragraph", "Plain paragraph"},
	}
	for _, tc := range cases {
		if got := stripLeadingH1(tc.in); got != tc.want {
			t.Errorf("stripLeadingH1(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSearchOrdersProjectsAndTopicsBeforeChats(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	now := time.Now().UTC()

	// Write many noisy chat summaries matching "sandbox" so alphabetical chats/ would starve projects/ and topics/.
	for i := 0; i < 5; i++ {
		id := "chat-" + string(rune('a'+i))
		chatDir := filepath.Join(dir, KindChat, id)
		if err := os.MkdirAll(chatDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(chatDir, "summary.md"), []byte("# Chat\nsandbox chat noise line 1\nsandbox chat noise line 2\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	projDir := filepath.Join(dir, KindProject, "core-runtime")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "summary.md"), []byte("# Core Runtime\nsandbox isolation architecture\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	topicDir := filepath.Join(dir, KindTopic, "security")
	if err := os.MkdirAll(topicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(topicDir, "summary.md"), []byte("# Security\n- [decision] sandbox fail-closed policy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = now

	hits := e.SearchRanked("sandbox", false, 3)
	if len(hits) < 2 {
		t.Fatalf("Search returned %d hits, want >= 2", len(hits))
	}
	if !strings.HasPrefix(hits[0].Path, KindProject+"/") {
		t.Fatalf("hit[0] = %s, want project summary first", hits[0].Path)
	}
	if !strings.HasPrefix(hits[1].Path, KindTopic+"/") {
		t.Fatalf("hit[1] = %s, want topic summary second", hits[1].Path)
	}
}
