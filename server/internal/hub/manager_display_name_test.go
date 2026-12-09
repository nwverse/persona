package hub

import (
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

// TestManagerDisplayName is the G19 assistant-name root fix: the built-in manager's untouched seeded default
// ("助手", stored by installs in the hub's source language) is projected in the request language, while every
// owner-chosen name — including one that equals an English/Japanese default word — passes through unchanged.
func TestManagerDisplayName(t *testing.T) {
	seededDefault := "助手" // i18n-ignore: the literal seeded into older hubs' bus identity rows

	cases := []struct {
		name    string
		lang    i18n.Lang
		builtin bool
		stored  string
		want    string
	}{
		{"builtin default in English", i18n.En, true, seededDefault, "Assistant"},
		{"builtin default in Chinese", i18n.ZhHans, true, seededDefault, "助手"},
		{"builtin default in Japanese", i18n.Ja, true, seededDefault, "アシスタント"},
		{"owner custom name kept in English", i18n.En, true, "My Assistant", "My Assistant"},
		{"owner custom Chinese name kept in English UI", i18n.En, true, "小助", "小助"},
		{"owner chose the English word, kept in Chinese UI", i18n.ZhHans, true, "Assistant", "Assistant"},
		{"owner chose the Japanese word, kept in English UI", i18n.En, true, "アシスタント", "アシスタント"},
		{"non-builtin manager with the Chinese word is its own name", i18n.En, false, seededDefault, seededDefault},
		{"non-builtin manager custom name", i18n.Ja, false, "Second brain", "Second brain"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := managerDisplayName(tc.lang, tc.builtin, tc.stored); got != tc.want {
				t.Fatalf("managerDisplayName(%s, builtin=%v, %q) = %q, want %q", tc.lang, tc.builtin, tc.stored, got, tc.want)
			}
		})
	}
}
