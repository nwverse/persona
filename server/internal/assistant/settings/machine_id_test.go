package settings

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestParseMachineIDValue(t *testing.T) {
	got, err := ParseMachineIDValue(json.RawMessage(`"  hub-linux  "`))
	if err != nil || got != "hub-linux" {
		t.Fatalf("ParseMachineIDValue valid = %q, %v; want hub-linux, nil", got, err)
	}
	for _, raw := range []string{`""`, `"   "`, `null`, `123`, `["hub-linux"]`, `{}`} {
		if _, err := ParseMachineIDValue(json.RawMessage(raw)); err == nil {
			t.Errorf("ParseMachineIDValue(%s) = nil error, want error", raw)
		}
	}
}

func TestFormatMachineIDGet(t *testing.T) {
	got := FormatMachineIDGet("laptop", "claude", "main-1", "laptop", []assistantwire.Device{
		{ID: "laptop", Name: "Work Laptop", Online: true, Reachable: true},
		{ID: "hub", Name: "Linux Hub", Online: false, Reachable: false},
	})
	for _, want := range []string{
		"now: laptop",
		"default launcher: claude",
		"main conversation computer: laptop",
		"available computers:",
		"- laptop (Work Laptop, online)",
		"- hub (Linux Hub, offline)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("FormatMachineIDGet missing %q:\n%s", want, got)
		}
	}
}

func TestMachineIDCardTextAndDiff(t *testing.T) {
	for _, tc := range []struct {
		lang       i18n.Lang
		offlineCue string
		missingCue string
		mainCue    string
	}{
		{i18n.En, "offline", "claude", "main conversation"},
		{i18n.ZhHans, "离线", "claude", "主对话"},
		{i18n.Ja, "オフライン", "claude", "メイン会話"},
	} {
		base := MachineIDCardText(tc.lang, "Laptop", "Linux Hub", false, "")
		if !strings.Contains(base, "Laptop") || !strings.Contains(base, "Linux Hub") || !strings.Contains(base, tc.mainCue) {
			t.Errorf("%s base card missing names or main-chat note: %q", tc.lang, base)
		}
		if strings.Contains(base, tc.offlineCue) {
			t.Errorf("%s online card unexpectedly mentions offline: %q", tc.lang, base)
		}

		offline := MachineIDCardText(tc.lang, "Laptop", "Linux Hub", true, "")
		if !strings.Contains(offline, tc.offlineCue) {
			t.Errorf("%s offline card missing offline cue %q: %q", tc.lang, tc.offlineCue, offline)
		}

		missing := MachineIDCardText(tc.lang, "Laptop", "Linux Hub", false, "claude")
		if !strings.Contains(missing, tc.missingCue) {
			t.Errorf("%s missing-launcher card missing launcher %q: %q", tc.lang, tc.missingCue, missing)
		}

		diff := MachineIDCardDiff(tc.lang, "Laptop", "Linux Hub", false, "")
		if diff == nil || len(diff.Groups) != 1 || len(diff.Groups[0].Fields) != 1 {
			t.Fatalf("%s MachineIDCardDiff unexpected shape: %+v", tc.lang, diff)
		}
		f := diff.Groups[0].Fields[0]
		if f.Before != "Laptop" || f.After == nil || *f.After != "Linux Hub" {
			t.Errorf("%s MachineIDCardDiff field = %+v, want Laptop -> Linux Hub", tc.lang, f)
		}
		if !strings.Contains(diff.Groups[0].Note, tc.mainCue) || strings.Contains(diff.Groups[0].Note, tc.offlineCue) {
			t.Errorf("%s online MachineIDCardDiff note = %q", tc.lang, diff.Groups[0].Note)
		}

		offlineDiff := MachineIDCardDiff(tc.lang, "Laptop", "Linux Hub", true, "")
		if !strings.Contains(offlineDiff.Groups[0].Note, tc.mainCue) || !strings.Contains(offlineDiff.Groups[0].Note, tc.offlineCue) {
			t.Errorf("%s offline MachineIDCardDiff note = %q", tc.lang, offlineDiff.Groups[0].Note)
		}

		missingDiff := MachineIDCardDiff(tc.lang, "Laptop", "Linux Hub", false, "claude")
		if !strings.Contains(missingDiff.Groups[0].Note, tc.mainCue) || !strings.Contains(missingDiff.Groups[0].Note, tc.missingCue) {
			t.Errorf("%s missing-launcher MachineIDCardDiff note = %q", tc.lang, missingDiff.Groups[0].Note)
		}
	}
}
