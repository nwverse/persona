package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/proto"
)

func settingsDiffGroupNote(t *testing.T, toolInput json.RawMessage, title string) string {
	t.Helper()
	var payload struct {
		SettingsDiff *struct {
			Groups []struct {
				Title string `json:"title"`
				Note  string `json:"note"`
			} `json:"groups"`
		} `json:"settings_diff"`
	}
	if err := json.Unmarshal(toolInput, &payload); err != nil {
		t.Fatalf("decode tool_input: %v (%s)", err, string(toolInput))
	}
	if payload.SettingsDiff == nil {
		t.Fatalf("tool_input missing settings_diff: %s", string(toolInput))
	}
	for _, g := range payload.SettingsDiff.Groups {
		if g.Title == title {
			return g.Note
		}
	}
	t.Fatalf("settings_diff missing group %q: %s", title, string(toolInput))
	return ""
}

type machineIDTestHub struct {
	*batchTestHub
	internalFleetAutonomy bool
	launchersByMachine    map[string][]proto.Launcher
}

func (h *machineIDTestHub) Hello(ctx context.Context) (assistant.Hello, error) {
	out, err := h.batchTestHub.Hello(ctx)
	out.Assistant.MachineID = "server"
	out.Assistant.Launcher = "claude"
	out.Assistant.InternalFleetAutonomy = h.internalFleetAutonomy
	for _, d := range h.devices {
		out.Assistant.Machines = append(out.Assistant.Machines, d.ID)
	}
	return out, err
}

func (h *machineIDTestHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == "launchers.list" && h.launchersByMachine != nil {
		if ls, ok := h.launchersByMachine[call.Device]; ok {
			return json.Marshal(map[string]any{"launchers": ls})
		}
	}
	return h.batchTestHub.DeviceCall(ctx, call)
}

func TestAssistantMachineIDSettingLifecycle(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	// Legacy profile: main conversation exists on server with empty main_machine_id.
	if err := store.PutSetting(ctx, settings.ProfileKey, map[string]any{
		"machine_id":                       "server",
		"launcher":                         "claude",
		"main":                             "main-sess",
		"orchestration_policy":             permissions.OrchestrationAutonomous,
		"auto_approve_reversible_settings": true,
	}); err != nil {
		t.Fatal(err)
	}
	baseHub := newBatchTestHub("en", true,
		assistant.Device{ID: "server", Name: "Work Laptop", Online: true, Reachable: true},
		assistant.Device{ID: "hub-box", Name: "Linux Hub", Online: true, Reachable: true},
		assistant.Device{ID: "offline-box", Name: "Sleepy Box", Online: false, Reachable: false},
		assistant.Device{ID: "codex-box", Name: "Codex Box", Online: true, Reachable: true},
	)
	baseHub.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "main-sess", Assistant: true}}
	hub := &machineIDTestHub{
		batchTestHub:          baseHub,
		internalFleetAutonomy: true,
		launchersByMachine: map[string][]proto.Launcher{
			"server":    {{Name: "claude", Agent: "claude", Assistant: true}},
			"hub-box":   {{Name: "claude", Agent: "claude", Assistant: true}},
			"codex-box": {{Name: "codex", Agent: "codex", Assistant: true}},
		},
	}
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: safeBatchLogf(t)})

	readProfile := func() (machineID, mainID, mainMachineID string, taskLessons bool) {
		t.Helper()
		var p struct {
			MachineID     string `json:"machine_id"`
			Main          string `json:"main"`
			MainMachineID string `json:"main_machine_id"`
			TaskLessons   *bool  `json:"task_lessons"`
		}
		if _, err := store.Setting(ctx, settings.ProfileKey, &p); err != nil {
			t.Fatal(err)
		}
		return p.MachineID, p.Main, p.MainMachineID, p.TaskLessons != nil && *p.TaskLessons
	}

	// 1. get lists current computer, default launcher, main conversation computer, and available computers.
	getRes := callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "get", "key": settings.MachineIDKey})
	if getRes.IsError {
		t.Fatalf("get failed: %s", toolText(getRes))
	}
	getText := toolText(getRes)
	for _, want := range []string{"now: server", "default launcher: claude", "main conversation computer: server", "- hub-box (Linux Hub, online)", "- offline-box (Sleepy Box, offline)"} {
		if !strings.Contains(getText, want) {
			t.Errorf("get output missing %q:\n%s", want, getText)
		}
	}

	// 2. Invalid values and unknown computer IDs are rejected synchronously with no card.
	for _, bad := range []any{"", "   ", 123, []string{"hub-box"}, "unknown-box"} {
		res := callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "set", "key": settings.MachineIDKey, "value": bad})
		if !res.IsError {
			t.Fatalf("set(%#v) succeeded, want error: %s", bad, toolText(res))
		}
		select {
		case card := <-hub.cards:
			t.Fatalf("set(%#v) emitted unexpected card: %+v", bad, card)
		default:
		}
	}

	// 3. Same value returns unchanged with no card.
	sameRes := callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "set", "key": settings.MachineIDKey, "value": "server"})
	if sameRes.IsError || !strings.Contains(toolText(sameRes), "unchanged") {
		t.Fatalf("set same value = (%v, %q), want unchanged", sameRes.IsError, toolText(sameRes))
	}
	select {
	case card := <-hub.cards:
		t.Fatalf("same value emitted unexpected card: %+v", card)
	default:
	}

	// 4. Deny leaves machine_id unchanged; card still appears despite autonomous + reversible + internal fleet autonomy.
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "set", "key": settings.MachineIDKey, "value": "hub-box"})
	}()
	card := awaitBatchCard(t, baseHub)
	if card.Kind != proto.IxPermission || card.ToolName != settings.ToolName || card.DecisionClass != proto.DecisionInPerson {
		t.Fatalf("unexpected card metadata: %+v", card)
	}
	for _, want := range []string{"Work Laptop", "Linux Hub", "New conversations", "main conversation"} {
		if !strings.Contains(card.Summary, want) {
			t.Errorf("confirmation card missing %q:\n%s", want, card.Summary)
		}
	}
	if note := settingsDiffGroupNote(t, card.ToolInput, "Assistant default computer"); !strings.Contains(note, "New conversations") || !strings.Contains(note, "main conversation") {
		t.Errorf("single confirmation card settings_diff note missing scope explanation: %q", note)
	}
	if m, _, _, _ := readProfile(); m != "server" {
		t.Fatalf("machine_id changed before confirmation: %q", m)
	}
	answerCard(t, ctx, s, card.ID, false)
	if res := <-done; res.IsError || !strings.Contains(toolText(res), "declined") {
		t.Fatalf("deny result = (%v, %q)", res.IsError, toolText(res))
	}
	if m, _, _, _ := readProfile(); m != "server" {
		t.Fatalf("machine_id changed after deny: %q", m)
	}

	// 5. Confirm persists machine_id via the shared profile persistence path and pins the legacy main conversation on server.
	go func() {
		done <- callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "set", "key": settings.MachineIDKey, "value": "hub-box"})
	}()
	card = awaitBatchCard(t, baseHub)
	answerCard(t, ctx, s, card.ID, true)
	if res := <-done; res.IsError {
		t.Fatalf("confirm failed: %s", toolText(res))
	}
	gotMachine, gotMain, gotMainMachine, _ := readProfile()
	if gotMachine != "hub-box" || gotMain != "main-sess" || gotMainMachine != "server" {
		t.Fatalf("after confirm: machine=%q main=%q main_machine=%q; want hub-box, main-sess, server", gotMachine, gotMain, gotMainMachine)
	}

	// 6. Offline target computer is surfaced on the confirmation card and persists once confirmed.
	go func() {
		done <- callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "set", "key": settings.MachineIDKey, "value": "offline-box"})
	}()
	card = awaitBatchCard(t, baseHub)
	if !strings.Contains(card.Summary, "Linux Hub") || !strings.Contains(card.Summary, "Sleepy Box") || !strings.Contains(card.Summary, "offline") {
		t.Errorf("offline card missing old/new names or offline warning:\n%s", card.Summary)
	}
	if note := settingsDiffGroupNote(t, card.ToolInput, "Assistant default computer"); !strings.Contains(note, "main conversation") || !strings.Contains(note, "offline") {
		t.Errorf("offline card settings_diff note missing scope or offline warning: %q", note)
	}
	answerCard(t, ctx, s, card.ID, true)
	if res := <-done; res.IsError {
		t.Fatalf("offline confirm failed: %s", toolText(res))
	}
	if gotMachine, _, gotMainMachine, _ := readProfile(); gotMachine != "offline-box" || gotMainMachine != "server" {
		t.Fatalf("after offline confirm: machine=%q main_machine=%q; want offline-box, server", gotMachine, gotMainMachine)
	}

	// 7. Online target computer missing the active default launcher surfaces a warning on the card.
	go func() {
		done <- callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "set", "key": settings.MachineIDKey, "value": "codex-box"})
	}()
	card = awaitBatchCard(t, baseHub)
	if !strings.Contains(card.Summary, "Sleepy Box") || !strings.Contains(card.Summary, "Codex Box") || !strings.Contains(card.Summary, "claude") {
		t.Errorf("missing-launcher card should name both computers and warn about default launcher claude:\n%s", card.Summary)
	}
	if note := settingsDiffGroupNote(t, card.ToolInput, "Assistant default computer"); !strings.Contains(note, "main conversation") || !strings.Contains(note, "claude") {
		t.Errorf("missing-launcher card settings_diff note missing scope or launcher warning: %q", note)
	}
	answerCard(t, ctx, s, card.ID, true)
	if res := <-done; res.IsError {
		t.Fatalf("missing-launcher confirm failed: %s", toolText(res))
	}
	if gotMachine, _, gotMainMachine, _ := readProfile(); gotMachine != "codex-box" || gotMainMachine != "server" {
		t.Fatalf("after missing-launcher confirm: machine=%q main_machine=%q; want codex-box, server", gotMachine, gotMainMachine)
	}
}

func TestAssistantMachineIDBatchAndReversibleSwitchBack(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	if err := store.PutSetting(ctx, settings.ProfileKey, map[string]any{
		"machine_id":                       "codex-box",
		"launcher":                         "claude",
		"main":                             "main-sess",
		"main_machine_id":                  "server",
		"orchestration_policy":             permissions.OrchestrationAutonomous,
		"auto_approve_reversible_settings": true,
	}); err != nil {
		t.Fatal(err)
	}
	baseHub := newBatchTestHub("en", true,
		assistant.Device{ID: "server", Name: "Work Laptop", Online: true, Reachable: true},
		assistant.Device{ID: "codex-box", Name: "Codex Box", Online: true, Reachable: true},
	)
	baseHub.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "main-sess", Assistant: true}}
	hub := &machineIDTestHub{
		batchTestHub:          baseHub,
		internalFleetAutonomy: true,
		launchersByMachine: map[string][]proto.Launcher{
			"server":    {{Name: "claude", Agent: "claude", Assistant: true}},
			"codex-box": {{Name: "codex", Agent: "codex", Assistant: true}},
		},
	}
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: safeBatchLogf(t)})

	readProfile := func() (machineID, mainMachineID string, taskLessons *bool) {
		t.Helper()
		var p struct {
			MachineID     string `json:"machine_id"`
			MainMachineID string `json:"main_machine_id"`
			TaskLessons   *bool  `json:"task_lessons"`
		}
		if _, err := store.Setting(ctx, settings.ProfileKey, &p); err != nil {
			t.Fatal(err)
		}
		return p.MachineID, p.MainMachineID, p.TaskLessons
	}

	batchArgs := map[string]any{
		"action": "batch",
		"changes": []any{
			map[string]any{"action": "set", "key": settings.MachineIDKey, "value": "server"},
			map[string]any{"action": "set", "key": "assistant.task_lessons", "value": false},
		},
	}
	done := make(chan proto.ToolResult, 1)
	go func() { done <- callSettingsTool(ctx, s, "main-sess", batchArgs) }()
	var card proto.Interaction
	select {
	case card = <-baseHub.cards:
	case res := <-done:
		t.Fatalf("batch returned without card: isErr=%v text=%q", res.IsError, toolText(res))
	}
	if card.DecisionClass != proto.DecisionInPerson {
		t.Fatalf("batch card decision class = %q, want %q", card.DecisionClass, proto.DecisionInPerson)
	}
	if !strings.Contains(card.Summary, "Codex Box") || !strings.Contains(card.Summary, "Work Laptop") {
		t.Errorf("batch card missing old/new computers:\n%s", card.Summary)
	}
	answerCard(t, ctx, s, card.ID, false)
	if res := <-done; res.IsError {
		t.Fatalf("batch deny returned error: %s", toolText(res))
	}
	if m, _, tl := readProfile(); m != "codex-box" || tl != nil {
		t.Fatalf("batch deny mutated profile: machine=%q task_lessons=%v", m, tl)
	}

	go func() { done <- callSettingsTool(ctx, s, "main-sess", batchArgs) }()
	card = awaitBatchCard(t, baseHub)
	answerCard(t, ctx, s, card.ID, true)
	if res := <-done; res.IsError {
		t.Fatalf("batch confirm failed: %s", toolText(res))
	}
	if m, mainM, tl := readProfile(); m != "server" || mainM != "server" || tl == nil || *tl {
		t.Fatalf("after batch confirm: machine=%q main_machine=%q task_lessons=%v; want server, server, false", m, mainM, tl)
	}
}

func TestAssistantMachineIDOfflineTurnsOnlineBeforeConfirm(t *testing.T) {
	for _, tc := range []struct {
		name  string
		batch bool
	}{
		{name: "single", batch: false},
		{name: "batch", batch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			store := newDurableBatchMemStore()
			if err := store.PutSetting(ctx, settings.ProfileKey, map[string]any{
				"machine_id": "server",
				"launcher":   "claude",
				"main":       "main-sess",
			}); err != nil {
				t.Fatal(err)
			}
			baseHub := newBatchTestHub("en", false,
				assistant.Device{ID: "server", Name: "Work Laptop", Online: true, Reachable: true},
				assistant.Device{ID: "offline-box", Name: "Sleepy Box", Online: false, Reachable: false},
			)
			baseHub.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "main-sess", Assistant: true}}
			hub := &machineIDTestHub{
				batchTestHub: baseHub,
				launchersByMachine: map[string][]proto.Launcher{
					"server":      {{Name: "claude", Agent: "claude", Assistant: true}},
					"offline-box": {{Name: "claude", Agent: "claude", Assistant: true}},
				},
			}
			s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: safeBatchLogf(t)})

			payload := map[string]any{"action": "set", "key": settings.MachineIDKey, "value": "offline-box"}
			if tc.batch {
				payload = map[string]any{
					"action": "batch",
					"changes": []any{
						map[string]any{"action": "set", "key": settings.MachineIDKey, "value": "offline-box"},
						map[string]any{"action": "set", "key": "assistant.task_lessons", "value": false},
					},
				}
			}
			done := make(chan proto.ToolResult, 1)
			go func() { done <- callSettingsTool(ctx, s, "main-sess", payload) }()
			card := awaitBatchCard(t, baseHub)
			if !strings.Contains(card.Summary, "Sleepy Box") || !strings.Contains(card.Summary, "offline") {
				t.Fatalf("expected offline advisory on card:\n%s", card.Summary)
			}
			if note := settingsDiffGroupNote(t, card.ToolInput, "Assistant default computer"); !strings.Contains(note, "main conversation") || !strings.Contains(note, "offline") {
				t.Fatalf("expected scope and offline advisory in settings_diff note: %q", note)
			}

			// Power on the target computer before the owner clicks Confirm.
			baseHub.mu.Lock()
			for i := range baseHub.devices {
				if baseHub.devices[i].ID == "offline-box" {
					baseHub.devices[i].Online = true
					baseHub.devices[i].Reachable = true
				}
			}
			baseHub.mu.Unlock()

			answerCard(t, ctx, s, card.ID, true)
			res := <-done
			if res.IsError {
				t.Fatalf("confirm after target came online failed (should not ErrStale): %s", toolText(res))
			}
			var p struct {
				MachineID     string `json:"machine_id"`
				MainMachineID string `json:"main_machine_id"`
			}
			if _, err := store.Setting(ctx, settings.ProfileKey, &p); err != nil {
				t.Fatal(err)
			}
			if p.MachineID != "offline-box" || p.MainMachineID != "server" {
				t.Fatalf("after confirm: machine=%q main_machine=%q; want offline-box, server", p.MachineID, p.MainMachineID)
			}
		})
	}
}

func TestAssistantMachineIDBatchWithLauncherUsesBatchTargetLauncher(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	if err := store.PutSetting(ctx, settings.ProfileKey, map[string]any{
		"machine_id": "server",
		"launcher":   "claude",
		"main":       "main-sess",
	}); err != nil {
		t.Fatal(err)
	}
	baseHub := newBatchTestHub("en", false,
		assistant.Device{ID: "server", Name: "Work Laptop", Online: true, Reachable: true},
		assistant.Device{ID: "codex-box", Name: "Codex Box", Online: true, Reachable: true},
	)
	baseHub.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "main-sess", Assistant: true}}
	hub := &machineIDTestHub{
		batchTestHub: baseHub,
		launchersByMachine: map[string][]proto.Launcher{
			// Old computer ONLY has claude (no codex); target computer ONLY has codex (no claude).
			"server":    {{Name: "claude", Agent: "claude", Assistant: true}},
			"codex-box": {{Name: "codex", Agent: "codex", Assistant: true}},
		},
	}
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: safeBatchLogf(t)})

	// assistant.machine_id appears before assistant.launcher; launcher validation must check the target computer
	// (codex-box, which has codex even though server does not) and must not emit a false missing-"claude" warning.
	batchArgs := map[string]any{
		"action": "batch",
		"changes": []any{
			map[string]any{"action": "set", "key": settings.MachineIDKey, "value": "codex-box"},
			map[string]any{"action": "set", "key": "assistant.launcher", "value": "codex"},
		},
	}
	done := make(chan proto.ToolResult, 1)
	go func() { done <- callSettingsTool(ctx, s, "main-sess", batchArgs) }()
	var card proto.Interaction
	select {
	case card = <-baseHub.cards:
	case res := <-done:
		t.Fatalf("batch returned without card: isErr=%v text=%q", res.IsError, toolText(res))
	}
	if strings.Contains(card.Summary, "was not found on Codex Box") {
		t.Fatalf("batch card emitted false missing-launcher warning for old launcher:\n%s", card.Summary)
	}
	if note := settingsDiffGroupNote(t, card.ToolInput, "Assistant default computer"); !strings.Contains(note, "main conversation") || strings.Contains(note, "was not found on Codex Box") {
		t.Fatalf("batch settings_diff note unexpected: %q", note)
	}
	if !strings.Contains(card.Summary, "Work Laptop") || !strings.Contains(card.Summary, "Codex Box") {
		t.Fatalf("batch card missing old/new computer names:\n%s", card.Summary)
	}
	answerCard(t, ctx, s, card.ID, true)
	if res := <-done; res.IsError {
		t.Fatalf("batch confirm failed: %s", toolText(res))
	}
	var p struct {
		MachineID     string `json:"machine_id"`
		Launcher      string `json:"launcher"`
		MainMachineID string `json:"main_machine_id"`
	}
	if _, err := store.Setting(ctx, settings.ProfileKey, &p); err != nil {
		t.Fatal(err)
	}
	if p.MachineID != "codex-box" || p.Launcher != "codex" || p.MainMachineID != "server" {
		t.Fatalf("after batch confirm: machine=%q launcher=%q main_machine=%q; want codex-box, codex, server", p.MachineID, p.Launcher, p.MainMachineID)
	}
}

func TestAssistantMachineIDExactGrantOfflineAndMissingLauncher(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target string
	}{
		{name: "offline_target", target: "offline-box"},
		{name: "missing_launcher_target", target: "codex-box"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			store := newDurableBatchMemStore()
			if err := store.PutSetting(ctx, settings.ProfileKey, map[string]any{
				"machine_id":                   "server",
				"launcher":                     "claude",
				"main":                         "main-sess",
				"owner_reply_approval":         true,
				"owner_reply_approval_phrases": []string{"Yes"},
			}); err != nil {
				t.Fatal(err)
			}
			baseHub := newBatchTestHub("en", false,
				assistant.Device{ID: "server", Name: "Work Laptop", Online: true, Reachable: true},
				assistant.Device{ID: "offline-box", Name: "Sleepy Box", Online: false, Reachable: false},
				assistant.Device{ID: "codex-box", Name: "Codex Box", Online: true, Reachable: true},
			)
			baseHub.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "main-sess", Assistant: true}}
			hub := &machineIDTestHub{
				batchTestHub: baseHub,
				launchersByMachine: map[string][]proto.Launcher{
					"server":    {{Name: "claude", Agent: "claude", Assistant: true}},
					"codex-box": {{Name: "codex", Agent: "codex", Assistant: true}},
				},
			}
			s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: safeBatchLogf(t)})

			firstInput := map[string]any{"action": "set", "key": settings.MachineIDKey, "value": tc.target}
			secondInput := map[string]any{"action": "set", "key": "assistant.task_lessons", "value": false}
			prepArgs, _ := json.Marshal(map[string]any{
				"items": []map[string]any{
					{"tool": settings.ToolName, "input": firstInput},
					{"tool": settings.ToolName, "input": secondInput},
				},
			})
			prepDone := make(chan proto.ToolResult, 1)
			go func() {
				prepDone <- s.Tool(ctx, assistant.ToolCall{Name: "owner_action_prepare", MachineID: "server", SessionID: "main-sess", Arguments: prepArgs})
			}()
			card := awaitBatchCard(t, baseHub)
			for strings.HasPrefix(card.ID, "ix_owner_item_") {
				card = awaitBatchCard(t, baseHub)
			}
			if reply, err := s.SendParams(ctx, assistant.SendParams{
				MachineID: "server",
				SessionID: "main-sess",
				Human:     true,
				Params:    map[string]any{"text": "Yes", "client_msg_id": "approve-" + tc.name, "approval_reply_to": card.ID},
			}); err != nil || reply["owner_approval_handled"] != card.ID {
				t.Fatalf("approve exact grant failed: reply=%+v err=%v", reply, err)
			}
			prepRes := <-prepDone
			if prepRes.IsError {
				t.Fatalf("owner_action_prepare failed: %s", toolText(prepRes))
			}

			// Execute both approved items through persona_settings; neither may fail with ErrStale or open a second card.
			res1 := callSettingsTool(ctx, s, "main-sess", firstInput)
			if res1.IsError {
				t.Fatalf("exact-grant item 1 (%s) failed: %s", tc.name, toolText(res1))
			}
			res2 := callSettingsTool(ctx, s, "main-sess", secondInput)
			if res2.IsError {
				t.Fatalf("exact-grant item 2 (%s) failed: %s", tc.name, toolText(res2))
			}
			select {
			case extra := <-baseHub.cards:
				t.Fatalf("exact-grant execution emitted unexpected card: %+v", extra)
			default:
			}
			var p struct {
				MachineID     string `json:"machine_id"`
				MainMachineID string `json:"main_machine_id"`
				TaskLessons   *bool  `json:"task_lessons"`
			}
			if _, err := store.Setting(ctx, settings.ProfileKey, &p); err != nil {
				t.Fatal(err)
			}
			if p.MachineID != tc.target || p.MainMachineID != "server" || p.TaskLessons == nil || *p.TaskLessons {
				t.Fatalf("after exact grant (%s): machine=%q main_machine=%q task_lessons=%v; want %s, server, false", tc.name, p.MachineID, p.MainMachineID, p.TaskLessons, tc.target)
			}
			if book, ok := ownercard.NewActionBook(store); ok {
				var prepOut struct {
					BatchID string `json:"batch_id"`
				}
				if json.Unmarshal([]byte(toolText(prepRes)), &prepOut) == nil && prepOut.BatchID != "" {
					if batch, found, berr := book.Batch(ctx, prepOut.BatchID); berr != nil || !found || batch.FailedItem != "" {
						t.Fatalf("exact-grant batch (%s) state unexpected: found=%v err=%v failed=%q items=%+v", tc.name, found, berr, batch.FailedItem, batch.Items)
					}
				}
			}
		})
	}
}
