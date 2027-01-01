package prompts

import (
	"strings"
	"testing"
)

func TestWorkspaceCapabilityRules(t *testing.T) {
	for _, tc := range []struct {
		tools        []string
		want, absent []string
	}{
		{[]string{"phone_write_queue_list", "list_places"}, []string{"external messages", "timeout", "original links"}, []string{"Phone actions", "list_places", "mailbox", "meeting transcript"}},
		{[]string{"phone_reminders_create", "list_places"}, []string{"existing reminder", "list_places", "saved coordinates", "departure"}, []string{"occurrence_start", "phone_calendar_events"}},
		{[]string{"phone_calendar_events"}, []string{"phone_calendar_events", "time zone"}, []string{"occurrence_start", "list_places"}},
		{[]string{"phone_calendar_delete_event"}, []string{"occurrence_start", "only that occurrence"}, []string{"phone_calendar_events"}},
		{[]string{"mail_search"}, []string{"mailbox", "attachments"}, []string{"before sending"}},
		{[]string{"mail_send"}, []string{"recipients", "confirmation", "Never resend"}, []string{"kb_search"}},
		{[]string{"kb_get"}, []string{"body_state", "metadata_only", "section=messages", "[from,to)"}, []string{"kb_list", "kb_search"}},
		{[]string{"meeting_lines"}, []string{"meeting transcript", "verified scope"}, []string{"kb_list", "kb_get", "kb_search"}},
	} {
		text := RenderWorkspaceRules("en", tc.tools)
		for _, part := range tc.want {
			if !strings.Contains(text, part) {
				t.Errorf("%v missing %q", tc.tools, part)
			}
		}
		for _, part := range tc.absent {
			if strings.Contains(text, part) {
				t.Errorf("%v unexpected %q", tc.tools, part)
			}
		}
	}
}

func TestWorkspaceTranscriptCoverage(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		text := RenderWorkspaceRules(lang, []string{"kb_list", "kb_search", "kb_get"})
		assistantGolden(t, "workspace_rules."+lang, text)
		for _, part := range []string{"Never write across domains", "this turn", "recordings", "meeting records", "linked minutes", "documents", "chat attachments", "original text", "timestamps", "Empty results", "truncation", "unread pages", "timeouts", "unchecked sources", "old summaries", "never prove absence", "verified scope"} {
			if !strings.Contains(text, part) {
				t.Errorf("missing %q in %s", part, lang)
			}
		}
	}
}
