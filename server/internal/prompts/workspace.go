package prompts

import "strings"

// RenderWorkspaceRules keeps capability names out of the prompt unless the
// directory can use them. The reply language remains the caller's choice.
func RenderWorkspaceRules(lang string, tools []string) string {
	var d struct {
		Lang                                                              string
		Phone, Calendar, CalendarWrite, Reminders, Places, Mail, MailSend bool
		Knowledge, Search, List, Get, Transcript                          bool
	}
	d.Lang = lang
	for _, name := range tools {
		switch name {
		case "phone_calendar_events":
			d.Calendar = true
		case "phone_calendar_update_event", "phone_calendar_delete_event":
			d.CalendarWrite = true
		case "list_places":
			d.Places = true
		case "mail_accounts", "mail_mailboxes", "mail_read", "mail_search", "mail_move", "mail_save_attachment":
			d.Mail = true
		case "mail_send":
			d.Mail, d.MailSend = true, true
		case "kb_search":
			d.Search = true
		case "kb_list":
			d.List = true
		case "kb_get":
			d.Get = true
		case "meeting_lines", "meeting_earlier":
			d.Transcript = true
		}
		if strings.HasPrefix(name, "phone_") && !strings.HasPrefix(name, "phone_write_queue_") {
			d.Phone = true
			d.Reminders = d.Reminders || strings.HasPrefix(name, "phone_reminders_")
		}
	}
	d.Knowledge = d.Search || d.List || d.Get
	return render("assistant/workspace_rules", d)
}

// RenderWorkspaceUpdate indents every source line so the snapshot differ
// replaces the complete section, including on revocation.
func RenderWorkspaceUpdate(baseline, excerpts string) string {
	return render("assistant/workspace_update", strings.Split(strings.TrimSpace(baseline+excerpts), "\n"))
}
