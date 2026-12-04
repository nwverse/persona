package toolriskadapt

import "github.com/nwverse/persona/server/internal/toolrisk"

// PhoneTool is the class of the phone tool name, as the apps declare their tools (apple/Persona/PhoneTools,
// android/platform/phonetools PhoneToolCatalog.kt); unknown for a name it does not know, a newer app's included.
// Every tool the apps declare is in the table (TestEveryPhoneToolHasAClass).
func PhoneTool(name string) toolrisk.Class {
	if c, ok := phoneTools[name]; ok {
		return c
	}
	return toolrisk.ClassUnknown()
}

// phoneTools is every phone tool's class. The phone's own data and settings (calendar, reminders, contacts, alarms,
// Health) are the owner's own: changing them is local_write, deleting them irreversible.
var phoneTools = map[string]toolrisk.Class{
	"phone_alarm_cancel":          irreversible, // "Cancel (delete)": the alarm is gone, as the cancel verb says
	"phone_alarm_create":          localWrite,
	"phone_alarm_pause":           localWrite,
	"phone_alarm_resume":          localWrite,
	"phone_alarms_list":           readOnly,
	"phone_calendar_create_event": localWrite,
	"phone_calendar_delete_event": irreversible,
	"phone_calendar_events":       readOnly,
	"phone_calendar_update_event": localWrite,
	"phone_call_start":            outward,
	"phone_clipboard_get":         readOnly,
	"phone_clipboard_set":         localWrite,
	"phone_contacts_create":       localWrite,
	"phone_contacts_search":       readOnly,
	"phone_contacts_update":       localWrite,
	"phone_device_info":           readOnly,
	"phone_health_request_access": identityOnly, // a system permission only the owner grants
	"phone_health_samples":        readOnly,
	"phone_health_sources":        readOnly,
	"phone_health_summary":        readOnly,
	"phone_health_types":          readOnly,
	"phone_health_watch":          localWrite,
	"phone_health_write_sample":   localWrite,
	"phone_home_control":          identityOnly, // can unlock doors and open garage doors
	"phone_home_list":             readOnly,
	"phone_home_run_scene":        identityOnly, // a scene can touch locks, garage doors and security systems
	"phone_location_current":      readOnly,
	"phone_location_search":       readOnly,
	"phone_maps_navigate":         localWrite,
	"phone_maps_route":            readOnly,
	"phone_maps_search_nearby":    readOnly,
	"phone_media_control":         localWrite,
	"phone_media_open":            localWrite,
	"phone_media_play":            localWrite,
	"phone_messages_compose":      outward,
	"phone_music_create_playlist": localWrite,
	"phone_music_snapshot":        readOnly,
	"phone_notifications_list":    readOnly,
	"phone_notify":                localWrite,
	"phone_photo_get":             readOnly,
	"phone_photos_recent":         readOnly,
	"phone_reminders_complete":    localWrite,
	"phone_reminders_create":      localWrite,
	"phone_reminders_delete":      irreversible,
	"phone_reminders_list":        readOnly,
	"phone_reminders_update":      localWrite,
	"phone_shortcuts_forget":      localWrite,
	"phone_shortcuts_list":        readOnly,
	"phone_shortcuts_register":    identityOnly, // a standing authorization: the shortcut then runs without asking
	"phone_shortcuts_run":         unknown,      // a shortcut of the owner's can do anything
	"phone_timer_start":           localWrite,
	"phone_workout_detail":        readOnly,
	"phone_workouts_recent":       readOnly,
}
