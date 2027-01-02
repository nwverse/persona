package admissionline

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestAttachAndFormatProcsWorkingSessions(t *testing.T) {
	args := i18n.Args{
		"count":        8,
		"limit":        4,
		ProcsArgSource: ProcsSourceSessions,
	}
	longTitle := "Investigate\n\t" + strings.Repeat("a", 80)
	AttachProcsOccupants(args, []ProcsOccupant{
		NewProcsOccupant("main-1", "Ignored main title", true),
		NewProcsOccupant("s-1", longTitle, false),
		NewProcsOccupant("s-2", "Fix build", false),
		NewProcsOccupant("s-3", "", false),
		NewProcsOccupant("s-4", "Overflow session", false),
		NewPrivateSpaceProcsOccupant(),
		NewPrivateSpaceProcsOccupant(),
	}, 1)

	if !procsArgBool(args, ProcsArgIncludesMain) {
		t.Fatalf("includes_main = false, want true")
	}
	if got := PlacementArg(args, ProcsArgMainSession, ""); got != "main-1" {
		t.Fatalf("main_session = %q, want main-1", got)
	}
	if priv, ok := procsArgInt(args, ProcsArgPrivateSessions); !ok || priv != 2 {
		t.Fatalf("private_sessions = (%d,%v), want (2,true)", priv, ok)
	}
	// 5 total display slots: 1 main chat + 1 private-space aggregate + 3 non-private sessions.
	sessions := procsArgStrings(args, ProcsArgSessions)
	if len(sessions) != MaxProcsOccupantItems-2 {
		t.Fatalf("len(sessions) = %d, want %d (%v)", len(sessions), MaxProcsOccupantItems-2, sessions)
	}
	if strings.ContainsAny(sessions[0], "\n\t") || utf8.RuneCountInString(sessions[0]) > MaxProcsOccupantRunes {
		t.Fatalf("first session label not sanitized/bounded: %q", sessions[0])
	}
	if sessions[2] != "s-3" {
		t.Fatalf("untitled session fallback = %q, want s-3", sessions[2])
	}
	if more, ok := procsArgInt(args, ProcsArgMoreSessions); !ok || more != 1 {
		t.Fatalf("more_sessions = (%d,%v), want (1,true)", more, ok)
	}
	if res, ok := procsArgInt(args, ProcsArgReserved); !ok || res != 1 {
		t.Fatalf("reserved = (%d,%v), want (1,true)", res, ok)
	}

	logArgs := SanitizeLogArgs(ProcsKey, args)
	if _, hasTitles := logArgs[ProcsArgSessions]; hasTitles {
		t.Fatalf("SanitizeLogArgs must strip session titles: %+v", logArgs)
	}
	if ids := procsArgStrings(logArgs, ProcsArgSessionIDs); len(ids) != 3 || ids[0] != "s-1" || ids[1] != "s-2" || ids[2] != "s-3" {
		t.Fatalf("SanitizeLogArgs session_ids = %v, want [s-1 s-2 s-3]", ids)
	}
	logText := FormatLogReasonText(i18n.En, Message(ProcsKey, args))
	if strings.Contains(logText, "Fix build") || !strings.Contains(logText, "s-2") || !strings.Contains(logText, "2 private space sessions") {
		t.Fatalf("FormatLogReasonText = %q, want IDs without titles", logText)
	}

	for _, tc := range []struct {
		lang       i18n.Lang
		wantBase   string
		wantMain   string
		wantPriv   string
		wantMore   string
		wantRes    string
		forbidText string
	}{
		{i18n.En, "8 working sessions", "main chat", "2 private space sessions", "+1 more", "1 reserved start", "claude process"},
		{i18n.ZhHans, "8 个工作中的会话", "主对话", "2 个私有空间会话", "另有 1 个", "1 个已预留启动", "claude 进程"},
		{i18n.Ja, "稼働中のセッションが既に 8 件", "メインチャット", "プライベート空間のセッション 2 件", "ほか 1 件", "起動予約 1 件", "claude プロセス"},
	} {
		got := FormatProcsText(tc.lang, args)
		for _, want := range []string{tc.wantBase, tc.wantMain, "Fix build", tc.wantPriv, tc.wantMore, tc.wantRes} {
			if !strings.Contains(got, want) {
				t.Fatalf("lang=%s FormatProcsText = %q, missing %q", tc.lang, got, want)
			}
		}
		if strings.Contains(strings.ToLower(got), tc.forbidText) {
			t.Fatalf("lang=%s FormatProcsText unexpectedly mentions %q: %q", tc.lang, tc.forbidText, got)
		}
		if strings.Contains(got, "Overflow session") {
			t.Fatalf("lang=%s FormatProcsText leaked overflow item past cap: %q", tc.lang, got)
		}
	}
}

func TestFormatProcsLimitOneMainChatNote(t *testing.T) {
	mainArgs := i18n.Args{
		"count":        1,
		"limit":        1,
		ProcsArgSource: ProcsSourceSessions,
	}
	AttachProcsOccupants(mainArgs, []ProcsOccupant{NewProcsOccupant("main-1", "", true)}, 0)

	nonMainArgs := i18n.Args{
		"count":        1,
		"limit":        1,
		ProcsArgSource: ProcsSourceSessions,
	}
	AttachProcsOccupants(nonMainArgs, []ProcsOccupant{NewProcsOccupant("worker-1", "Run tests", false)}, 0)

	for _, tc := range []struct {
		lang     i18n.Lang
		wantBase string
		wantNote string
	}{
		{i18n.En, "1 working session is already active, at the limit of 1.", "blocks starting tasks during a main-chat reply"},
		{i18n.ZhHans, "已经有 1 个工作中的会话，达到上限 1。", "主对话回复期间无法启动新任务"},
		{i18n.Ja, "稼働中のセッションが既に 1 件あり、上限 1 に達しています。", "メインチャットの返信中に新しいタスクを開始できません"},
	} {
		withMain := FormatProcsText(tc.lang, mainArgs)
		if !strings.Contains(withMain, tc.wantBase) || !strings.Contains(withMain, tc.wantNote) {
			t.Fatalf("lang=%s limit=1 with main = %q, want base %q and note %q", tc.lang, withMain, tc.wantBase, tc.wantNote)
		}
		withoutMain := FormatProcsText(tc.lang, nonMainArgs)
		if strings.Contains(withoutMain, tc.wantNote) {
			t.Fatalf("lang=%s limit=1 without main must not emit main-chat note: %q", tc.lang, withoutMain)
		}
		if !strings.Contains(withoutMain, "Run tests") {
			t.Fatalf("lang=%s limit=1 without main missing occupant: %q", tc.lang, withoutMain)
		}
	}
}

func TestFormatProcsFallbackAndScopedRedaction(t *testing.T) {
	workingArgs := i18n.Args{
		"count":        3,
		"limit":        2,
		ProcsArgSource: ProcsSourceSessions,
	}
	AttachProcsOccupants(workingArgs, []ProcsOccupant{
		NewProcsOccupant("main-1", "", true),
		NewProcsOccupant("pub-1", "Public Audit", false),
		NewPrivateSpaceProcsOccupant(),
	}, 1)

	fallbackArgs := i18n.Args{
		"count":        20,
		"limit":        20,
		ProcsArgSource: ProcsSourceFallback,
	}
	AttachProcsOccupants(fallbackArgs, []ProcsOccupant{
		NewProcsOccupant("ignored", "Should not attach", false),
	}, 2)
	if _, exists := fallbackArgs[ProcsArgSessions]; exists {
		t.Fatalf("fallback args must not attach session list: %+v", fallbackArgs)
	}

	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		fbText := FormatProcsText(lang, fallbackArgs)
		if !strings.Contains(strings.ToLower(fbText), "claude") {
			t.Fatalf("lang=%s fallback text = %q, want claude process fallback copy", lang, fbText)
		}

		scopedText, scopedArgs := FormatScopedProcsText(lang, workingArgs)
		if scopedArgs["limit"] != "2" || len(scopedArgs) != 1 {
			t.Fatalf("lang=%s scopedArgs = %+v, want only limit=2", lang, scopedArgs)
		}
		for _, forbidden := range []string{"3", "Public Audit", "main-1", "pub-1", "main chat", "主对话", "メインチャット", "private space", "私有空间", "プライベート空間", "claude"} {
			if strings.Contains(strings.ToLower(scopedText), strings.ToLower(forbidden)) {
				t.Fatalf("lang=%s scoped text leaked %q: %q", lang, forbidden, scopedText)
			}
		}

		fbScopedText, fbScopedArgs := FormatScopedProcsText(lang, fallbackArgs)
		if fbScopedArgs["limit"] != "20" || len(fbScopedArgs) != 1 {
			t.Fatalf("lang=%s fallback scopedArgs = %+v, want only limit=20", lang, fbScopedArgs)
		}
		if !strings.Contains(strings.ToLower(fbScopedText), "claude") {
			t.Fatalf("lang=%s fallback scoped text = %q, want claude process wording", lang, fbScopedText)
		}
	}

	noLimitText, noLimitArgs := FormatScopedProcsText(i18n.En, i18n.Args{"count": 5, ProcsArgSource: ProcsSourceSessions})
	if noLimitArgs != nil || strings.Contains(noLimitText, "5") || !strings.Contains(strings.ToLower(noLimitText), "working session") {
		t.Fatalf("no-limit scoped = (%q, %+v)", noLimitText, noLimitArgs)
	}

	ctx := WithScopedCaller(context.Background(), true)
	if !IsScopedCaller(ctx) || IsScopedCaller(context.Background()) || IsScopedCaller(WithScopedCaller(context.Background(), false)) {
		t.Fatal("WithScopedCaller / IsScopedCaller mismatch")
	}
	msg := Message(ProcsKey, workingArgs)
	if text := FormatReasonText(i18n.En, msg, true); strings.Contains(text, "Public Audit") || strings.Contains(text, "private space") || strings.Contains(text, "3") {
		t.Fatalf("FormatReasonText(scoped=true) leaked details: %q", text)
	}
	if text := FormatReasonText(i18n.En, msg, false); !strings.Contains(text, "Public Audit") || !strings.Contains(text, "1 private space session") || !strings.Contains(text, "main chat") {
		t.Fatalf("FormatReasonText(scoped=false) missing owner details: %q", text)
	}
}

func TestChangeCardWarnsOnlyWhenHubWorkingCapSetToOne(t *testing.T) {
	one := 1
	two := 2
	cases := []struct {
		name   string
		before assistantwire.AdmissionSettings
		after  assistantwire.AdmissionSettings
		want   bool
	}{
		{
			name:  "global_static_to_1_does_not_affect_hub",
			after: assistantwire.AdmissionSettings{MaxClaudeProcs: &one},
			want:  false,
		},
		{
			name:  "remote_machine_to_1_does_not_affect_hub",
			after: assistantwire.AdmissionSettings{Machines: map[string]assistantwire.MachineAdmission{"remote-box": {MaxClaudeProcs: &one}}},
			want:  false,
		},
		{
			name:  "hub_static_to_1_warns",
			after: assistantwire.AdmissionSettings{HubMaxClaudeProcs: &one},
			want:  true,
		},
		{
			name:  "hub_machine_override_to_1_warns",
			after: assistantwire.AdmissionSettings{Machines: map[string]assistantwire.MachineAdmission{"hub": {MaxClaudeProcs: &one}}},
			want:  true,
		},
		{
			name: "global_window_to_1_applies_to_hub_and_warns",
			after: assistantwire.AdmissionSettings{Windows: []assistantwire.AdmissionWindow{
				{Name: "workday", Start: "09:00", End: "18:00", MaxClaudeProcs: &one},
			}},
			want: true,
		},
		{
			name: "hub_window_to_1_warns",
			after: assistantwire.AdmissionSettings{Machines: map[string]assistantwire.MachineAdmission{
				"hub": {Windows: []assistantwire.AdmissionWindow{
					{Name: "workday", Start: "09:00", End: "18:00", MaxClaudeProcs: &one},
				}},
			}},
			want: true,
		},
		{
			name: "hub_static_to_1_overridden_by_hub_machine_2_does_not_warn",
			after: assistantwire.AdmissionSettings{
				HubMaxClaudeProcs: &one,
				Machines:          map[string]assistantwire.MachineAdmission{"hub": {MaxClaudeProcs: &two}},
			},
			want: false,
		},
		{
			name:  "hub_to_2_does_not_warn",
			after: assistantwire.AdmissionSettings{HubMaxClaudeProcs: &two},
			want:  false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, l := range []struct {
				lang i18n.Lang
				want string
			}{
				{i18n.En, "prevents starting tasks during a main-chat reply"},
				{i18n.ZhHans, "主对话回复期间无法启动新任务"},
				{i18n.Ja, "メインチャットの返信中に新しいタスクを開始できません"},
			} {
				card := ChangeCard(l.lang, tc.before, tc.after, "hub")
				got := strings.Contains(card, l.want)
				if got != tc.want {
					t.Fatalf("lang=%s card=%q contains warning=%v, want %v", l.lang, card, got, tc.want)
				}
			}
		})
	}
}
