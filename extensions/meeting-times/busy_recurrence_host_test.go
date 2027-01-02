package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestRecurringHoldsReachSharedAndIndividualPlanning(t *testing.T) {
	now := instant(t, "2028-03-01T00:00:00Z")
	h := exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program(func() time.Time { return now })))
	q := recurringInput("2028-03-06", 7, `UID:private-appointment
DTSTART:20280306T090000Z
DURATION:PT30M
RRULE:FREQ=DAILY;BYDAY=MO,TU,WE,TH,FR
EXDATE:20280307T090000Z`)
	r, err := importThroughHost(h, q)
	if err != nil || r.Participant == nil || r.BusyMinutes != 120 || r.Expansions == nil || r.Expansions.InWindow != 4 {
		t.Fatal(r, err)
	}
	people := []participant{{Zone: "UTC"}, *r.Participant}
	for _, tc := range []struct {
		stamp string
		ok    bool
	}{
		{"2028-03-06T09:00:00Z", false}, {"2028-03-06T09:30:00Z", true}, {"2028-03-07T09:00:00Z", true},
	} {
		result, err := callAtHost(t, h, checkTool, request{People: people, Start: tc.stamp, Minutes: 30})
		if err != nil || result.Checked == nil || result.Checked.Fits != tc.ok {
			t.Fatal(tc, result, err)
		}
	}
	agenda := individualRequest{individualRules: individualRules{
		People: people, From: q.From, Days: 1, Fixed: []fixedSession{{2, "2028-03-06T09:00:00Z"}},
	}}
	fixed, err := callIndividuals(t, h, individualTool, agenda)
	if err != nil || fixed.Preview != "" || len(fixed.Conflicts) != 1 || fixed.Conflicts[0].Person != 2 || fixed.Conflicts[0].Reason != "busy" {
		t.Fatal(fixed, err)
	}
}

func TestRecurringImportPreservesFreeBusyConcreteAndAlarmBoundaries(t *testing.T) {
	q := recurringInput("2028-03-06", 2, `UID:first
DTSTART:20280306T100000Z
DURATION:PT1H
RRULE:FREQ=DAILY
BEGIN:VALARM
ACTION:DISPLAY
TRIGGER:-PT5M
DESCRIPTION:Private alarm
END:VALARM`, "DTSTART:20280306T103000Z\nDURATION:PT1H")
	q.Calendar = strings.Replace(q.Calendar, "END:VCALENDAR",
		"BEGIN:VFREEBUSY\r\nFREEBUSY:20280307T104500Z/PT1H\r\nEND:VFREEBUSY\r\nEND:VCALENDAR", 1)
	result := readBusyFixture(t, q)
	if result.FreeBusy != 1 || result.Events != 2 || result.Expansions.InWindow != 2 ||
		result.Segments != 2 || result.BusyMinutes != 195 {
		t.Fatal(result)
	}
	q.Calendar = strings.Replace(q.Calendar, "BEGIN:VFREEBUSY", "BEGIN:VFREEBUSY\r\nRRULE:FREQ=WEEKLY", 1)
	expectBusyError(t, q, errBusySeries)
}

func TestRecurrenceOptInIsReadOnlyAndLocalized(t *testing.T) {
	var m struct {
		Contributes struct {
			Tools []struct {
				ID          string `json:"id"`
				Description string `json:"description"`
				Access      string `json:"access"`
				Input       struct {
					Properties map[string]map[string]any `json:"properties"`
				} `json:"input_schema"`
			} `json:"mcp_tools"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range m.Contributes.Tools {
		option, ok := tool.Input.Properties["expand_recurrences"]
		if tool.ID == busyTool {
			found = true
			if !ok || option["type"] != "boolean" || option["default"] != false ||
				tool.Access != "read" || !strings.Contains(tool.Description, "expand_recurrences") {
				t.Fatal(tool)
			}
		} else if ok {
			t.Fatal("recurrence option escaped its reader", tool.ID)
		}
	}
	if !found {
		t.Fatal("missing calendar converter")
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		host := exttest.StartWith(t, manifest, exttest.Serve(t, program(time.Now)), func(p *wire.InitializeParams) { p.Hub.Locale = locale })
		q := recurringInput("2028-03-06", 1, "UID:private-uid\nDTSTART:20280306T090000Z\nRRULE:FREQ=MONTHLY")
		_, err := importThroughHost(host, q)
		var failure *ext.Error
		raw, readErr := messages.ReadFile("locales/" + locale + ".json")
		var labels map[string]string
		if readErr != nil || json.Unmarshal(raw, &labels) != nil || !errors.As(err, &failure) ||
			failure.Message != labels[errBusySeries.Error()] || strings.Contains(err.Error(), "private-uid") {
			t.Fatal(locale, err)
		}
	}
}
