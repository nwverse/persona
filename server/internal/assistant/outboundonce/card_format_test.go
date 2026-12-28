package outboundonce

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestFormatTargetLabel(t *testing.T) {
	if got := FormatTargetLabel("Backend API", "sess-1", "Build Server", "srv-1"); got != "Backend API · Build Server" {
		t.Fatalf("both names = %q", got)
	}
	if got := FormatTargetLabel("", "sess-1", "", "srv-1"); got != "sess-1 · srv-1" {
		t.Fatalf("fallback ids = %q", got)
	}
	if got := FormatTargetLabel("", "", "Build Server", "srv-1"); got != "Build Server" {
		t.Fatalf("machine only = %q", got)
	}
}

func TestFormatCardSummaryThreeElementsAcrossLocales(t *testing.T) {
	longNotes := strings.Repeat("a", 400)
	rawArgs, _ := json.Marshal(map[string]any{"id": "todo_9", "notes": longNotes})

	for _, tc := range []struct {
		name  string
		lang  i18n.Lang
		det   CardDetails
		wants []string
	}{
		{
			name: "en health space task_update",
			lang: i18n.En,
			det:  NewCardDetails("task_update", "", "Annual checkup", "", rawArgs, "health", true, true, true, []string{"health"}, nil, true),
			wants: []string{
				"Destination: To-do: Annual checkup",
				"Content: notes: ",
				"Why privacy check triggered: Protected space “health” confirms all outbound actions (health)",
			},
		},
		{
			name: "zh-Hans finance web_publish",
			lang: i18n.ZhHans,
			det:  NewCardDetails("web_publish", "", "web_publish: Public report", "Bank balance summary", nil, "", true, false, false, nil, []string{"finance", "legal_id"}, true),
			wants: []string{
				"发送到：公开发布网页：Public report",  // i18n-ignore: expected localized zh-Hans card output
				"发送内容：Bank balance summary", // i18n-ignore: expected localized zh-Hans card output
				"隐私判定原因：命中隐私类别：财务、证件法务",     // i18n-ignore: expected localized zh-Hans card output
			},
		},
		{
			name: "ja unknown space conversation_send",
			lang: i18n.Ja,
			det:  NewCardDetails("conversation_send", "Main · hub", "Main\n\nFollow-up note", "Follow-up note", nil, "unregistered", false, false, false, nil, nil, false),
			wants: []string{
				"送信先：会話：Main · hub", // i18n-ignore: expected localized ja card output
				"内容：Follow-up note", // i18n-ignore: expected localized ja card output
				"プライバシー確認の理由：未登録または確認できない会話スペースのため（既定で確認が必要）", // i18n-ignore: expected localized ja card output
			},
		},
		{
			name: "en pure transfer_supervision todo_update",
			lang: i18n.En,
			det:  NewCardDetails("todo_update", "", "Quarterly roadmap", "", json.RawMessage(`{"id":"todo_9","transfer_supervision":true}`), "confirm", true, true, false, nil, nil, true),
			wants: []string{
				"Destination: To-do: Quarterly roadmap",
				"Content: transfer_supervision: true",
				"Why privacy check triggered: Protected space “confirm” confirms all outbound actions",
			},
		},
		{
			name: "en empty content metadata action",
			lang: i18n.En,
			det:  NewCardDetails("agent_modes", "Worker · box", "", "", nil, "confirm", true, true, false, nil, nil, true),
			wants: []string{
				"Destination: Agent: Worker · box",
				"Content: Action metadata only (no message body)",
				"Why privacy check triggered: Protected space “confirm” confirms all outbound actions",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := FormatCardSummary(tc.lang, tc.det)
			for _, w := range tc.wants {
				if !strings.Contains(got, w) {
					t.Fatalf("FormatCardSummary(%s) missing %q:\n%s", tc.name, w, got)
				}
			}
			if tc.name == "en health space task_update" && strings.Contains(got, longNotes) {
				t.Fatal("expected long content preview to be bounded/clipped")
			}
		})
	}

	if got := ReasonToken(NewCardDetails("", "", "", "", nil, "", false, false, false, nil, nil, false)); got != "unknown_space" {
		t.Fatalf("ReasonToken(unknown) = %q", got)
	}
	if got := ReasonToken(NewCardDetails("", "", "", "", nil, "health", true, true, true, []string{"health"}, nil, true)); got != "space_policy:health" {
		t.Fatalf("ReasonToken(health) = %q", got)
	}
	if got := ReasonToken(NewCardDetails("", "", "", "", nil, "", true, false, false, nil, []string{"finance", "legal_id"}, true)); got != "categories:finance,legal_id" {
		t.Fatalf("ReasonToken(cats) = %q", got)
	}
}
