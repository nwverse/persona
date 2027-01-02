//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/startdefaults"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func strp(v string) *string { return &v }

func agyDefaultsHub(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	s, f := defaultsHub(t)
	f.zshrc["box"] = append(f.zshrc["box"],
		proto.Launcher{Name: "agy", Source: proto.HostAgy, Agent: "agy", BuiltinCompanion: true},
		proto.Launcher{Name: "cx", Source: "zshrc", Agent: "codex"},
		proto.Launcher{Name: "cursor", Source: "zshrc", Agent: "cursor"},
	)
	saveTiers(t, s, map[string]models.ModelTier{
		"deep":     {Launcher: "gateway", Model: "gw-deep", Effort: "high"},
		"quick":    {Launcher: "gateway", Model: "gw-quick"},
		"plain":    {Launcher: "claude", Model: "claude-plain"},
		"agy-std":  {Launcher: "agy", Model: "agy-default"},
		"agy-plan": {Launcher: "agy", Model: "agy-default", PermissionMode: "plan"},
		"agy-ro":   {Launcher: "agy", Model: "agy-default", Readonly: true},
	})
	return s, f
}

func agyDefaultsTask() PlanTask {
	return PlanTask{
		Title:      "Refactor sync",
		Prompt:     "Split sync layer and add tests",
		Machine:    "box",
		Cwd:        "/Users/me/code/app",
		Launcher:   "agy",
		Permission: "bypassPermissions",
		DoneWhen:   []string{"CI is green"},
	}
}

func postAgyPreview(t *testing.T, s *Service, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/start-defaults/preview", strings.NewReader(body))
	req.Header.Set(RoleHeader, roleFull)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// start_defaults validates agy_mode strictly (only boost/goal/teamwork/swarm), rejects empty-then rules,
// round-trips through GET/PUT and nested settings writes, and applies first-matching-rule merge.
func TestStartDefaultsAgyModeRouteValidationAndMerge(t *testing.T) {
	s, f := agyDefaultsHub(t)
	ctx := context.Background()

	for _, bad := range []string{"none", "bogus", "BOOST", "SWARM", "/boost", "/swarm", " boost ", "plan", "ultracode"} {
		body := `{"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"` + bad + `"}}]}}`
		if code, resp := putStartDefaults(t, s, roleFull, "", body); code != http.StatusBadRequest {
			t.Fatalf("invalid agy_mode %q accepted: %d %s", bad, code, resp)
		}
	}
	if code, resp := putStartDefaults(t, s, roleFull, "", `{"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":""}}]}}`); code != http.StatusBadRequest {
		t.Fatalf("empty agy_mode only then accepted: %d %s", code, resp)
	}

	for _, mode := range agentprompt.AgyModes {
		body := `{"start_defaults":{"rules":[{"applies_when":{"role":"worker"},"then":{"agy_mode":"` + mode + `"}}]}}`
		if code, resp := putStartDefaults(t, s, roleFull, "", body); code != http.StatusOK {
			t.Fatalf("valid agy_mode %q failed: %d %s", mode, code, resp)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/start-defaults", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET start-defaults: %d %s", rec.Code, rec.Body.String())
		}
		if n := strings.Count(rec.Body.String(), `"agy_mode":"`+mode+`"`); n != 1 {
			t.Fatalf("round-trip agy_mode %q: %s", mode, rec.Body)
		}
	}

	// Priority / first-matching-rule merge: the first matching rule wins for agy_mode,
	// while a later rule may still supply goal when earlier matching rules omit goal.
	merged := `{"start_defaults":{"rules":[
		{"applies_when":{"readonly":true},"then":{"agy_mode":"boost"}},
		{"applies_when":{"role":"worker"},"then":{"agy_mode":"goal"}},
		{"applies_when":{},"then":{"agy_mode":"teamwork","goal":"done_when"}}
	]}}`
	if code, resp := putStartDefaults(t, s, roleFull, "", merged); code != http.StatusOK {
		t.Fatalf("merged put failed: %d %s", code, resp)
	}
	task := agyDefaultsTask()
	if _, _, err := s.startTaskAgent(ctx, &task, false); err != nil {
		t.Fatal(err)
	}
	st := startsOf(f)[0]
	prompt, _ := st["prompt"].(string)
	if !strings.HasPrefix(prompt, "/goal Split sync layer") {
		t.Fatalf("first matching worker rule did not win: prompt=%q", prompt)
	}
	if task.AgyMode == nil || *task.AgyMode != "goal" {
		t.Fatalf("task.AgyMode = %v, want goal", task.AgyMode)
	}

	ro := agyDefaultsTask()
	ro.Readonly = true
	ro.DoneWhen = nil
	if _, _, err := s.startTaskAgent(ctx, &ro, false); err != nil {
		t.Fatalf("read-only agy boost task failed: %v", err)
	}
	if got, _ := startsOf(f)[1]["prompt"].(string); !strings.HasPrefix(got, "/boost ") || ro.AgyMode == nil || *ro.AgyMode != "boost" {
		t.Fatalf("read-only agy boost rule did not apply: prompt=%q agy_mode=%v", got, ro.AgyMode)
	}
}

// POST /api/v1/assistant/start-defaults/preview reports agy_mode on agy starts, honors caller_wins
// (including explicit "" opt-out), reports agy_mode_ignored_reason for engine isolation and every
// safety guardrail, and validates new preview fields.
func TestStartDefaultsPreviewAgyModeAndGuardrails(t *testing.T) {
	s, _ := agyDefaultsHub(t)

	// agy preset candidate gets agy_mode.
	code, out := postAgyPreview(t, s, `{
		"task":{"machine":"box","role":"worker"},
		"start_defaults":{"rules":[{"applies_when":{},"then":{"candidates":[{"name":"agy-std"}],"agy_mode":"boost"}}]}
	}`)
	if code != http.StatusOK || out["agy_mode"] != "boost" || out["agy_mode_ignored_reason"] != nil {
		t.Fatalf("agy preset preview = %d %v", code, out)
	}

	// Explicit caller agy_mode and explicit "" opt-out both report caller_wins=["agy_mode"].
	for _, callerMode := range []string{"goal", ""} {
		code, out = postAgyPreview(t, s, `{
			"task":{"machine":"box","role":"worker"},
			"caller":{"launcher":"agy","agy_mode":"`+callerMode+`"},
			"start_defaults":{"rules":[{"applies_when":{},"then":{"agy_mode":"boost"}}]}
		}`)
		if code != http.StatusOK || out["agy_mode"] != "boost" {
			t.Fatalf("caller %q preview = %d %v", callerMode, code, out)
		}
		wins, _ := out["caller_wins"].([]any)
		if !slices.Contains(wins, any("agy_mode")) {
			t.Fatalf("caller %q missing agy_mode in caller_wins: %v", callerMode, out)
		}
	}

	// Engine isolation & guardrail ignore reasons.
	for _, tc := range []struct {
		name       string
		body       string
		wantReason string
	}{
		{name: "non-agy claude launcher", body: `{"task":{"machine":"box"},"caller":{"launcher":"claude"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"boost"}}]}}`, wantReason: startdefaults.AgyModeIgnoredNonAgy},
		{name: "non-agy codex launcher", body: `{"task":{"machine":"box"},"caller":{"launcher":"cx"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"swarm"}}]}}`, wantReason: startdefaults.AgyModeIgnoredNonAgy},
		{name: "origin:inbox blocked for teamwork", body: `{"task":{"machine":"box","origin":"inbox"},"caller":{"launcher":"agy"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"teamwork"}}]}}`, wantReason: startdefaults.AgyModeIgnoredOriginInbox},
		{name: "origin:inbox blocked for swarm", body: `{"task":{"machine":"box","origin":"inbox"},"caller":{"launcher":"agy"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"swarm"}}]}}`, wantReason: startdefaults.AgyModeIgnoredOriginInbox},
		{name: "origin:inbox blocked for boost", body: `{"task":{"machine":"box","origin":"inbox"},"caller":{"launcher":"agy","agy_mode":"goal"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"boost"}}]}}`, wantReason: startdefaults.AgyModeIgnoredOriginInbox},
		{name: "guest session blocked", body: `{"task":{"machine":"box","guest":true},"caller":{"launcher":"agy"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"swarm"}}]}}`, wantReason: startdefaults.AgyModeIgnoredGuestSession},
		{name: "research work_mode blocks teamwork", body: `{"task":{"machine":"box","work_mode":"research"},"caller":{"launcher":"agy"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"teamwork"}}]}}`, wantReason: startdefaults.AgyModeIgnoredReadonly},
		{name: "research work_mode blocks swarm", body: `{"task":{"machine":"box","work_mode":"research"},"caller":{"launcher":"agy"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"swarm"}}]}}`, wantReason: startdefaults.AgyModeIgnoredSwarmReadonly},
		{name: "lightweight workload blocks teamwork", body: `{"task":{"machine":"box","workload":"light"},"caller":{"launcher":"agy"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"teamwork"}}]}}`, wantReason: startdefaults.AgyModeIgnoredLightweight},
		{name: "lightweight workload blocks swarm", body: `{"task":{"machine":"box","workload":"light"},"caller":{"launcher":"agy"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"swarm"}}]}}`, wantReason: startdefaults.AgyModeIgnoredSwarmLightweight},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out := postAgyPreview(t, s, tc.body)
			if code != http.StatusOK {
				t.Fatalf("status=%d body=%v", code, out)
			}
			if _, has := out["agy_mode"]; has {
				t.Fatalf("expected agy_mode omitted, got %v", out)
			}
			if out["agy_mode_ignored_reason"] != tc.wantReason {
				t.Fatalf("agy_mode_ignored_reason = %v, want %q (full=%v)", out["agy_mode_ignored_reason"], tc.wantReason, out)
			}
			if wins, ok := out["caller_wins"].([]any); ok && slices.Contains(wins, any("agy_mode")) {
				t.Fatalf("blocked agy_mode must not appear in caller_wins: %v", out)
			}
		})
	}

	for _, tc := range []struct{ name, body, want string }{
		{name: "research allows goal", body: `{"task":{"machine":"box","work_mode":"research"},"caller":{"launcher":"agy"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"goal"}}]}}`, want: "goal"},
		{name: "heavy writable allows teamwork", body: `{"task":{"machine":"box","workload":"heavy"},"caller":{"launcher":"agy"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"teamwork"}}]}}`, want: "teamwork"},
		{name: "heavy writable allows swarm", body: `{"task":{"machine":"box","workload":"heavy"},"caller":{"launcher":"agy"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"swarm"}}]}}`, want: "swarm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out := postAgyPreview(t, s, tc.body)
			if code != http.StatusOK || out["agy_mode"] != tc.want || out["agy_mode_ignored_reason"] != nil {
				t.Fatalf("got %d %v, want agy_mode=%q", code, out, tc.want)
			}
		})
	}

	// Invalid preview fields return 400.
	for _, body := range []string{
		`{"task":{"machine":"box"},"caller":{"agy_mode":"bogus"}}`,
		`{"task":{"machine":"box","workload":"tiny"}}`,
		`{"task":{"machine":"box","origin":"alien"}}`,
		`{"task":{"machine":"box","permission":"root"}}`,
		`{"task":{"machine":"box","work_mode":"magic"}}`,
	} {
		if code, out := postAgyPreview(t, s, body); code != http.StatusBadRequest {
			t.Fatalf("invalid preview %s: status=%d out=%v", body, code, out)
		}
	}
}

func TestStartDefaultsPreviewReadonlyAgyFailsClosed(t *testing.T) {
	s, _ := agyDefaultsHub(t)
	for _, tc := range []struct{ name, body, wantMode, wantReason string }{
		{name: "readonly flag with explicit agy and swarm rule", body: `{"task":{"machine":"box","readonly":true},"caller":{"launcher":"agy"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"swarm"}}]}}`, wantReason: startdefaults.AgyModeIgnoredSwarmReadonly},
		{name: "permission plan with explicit agy", body: `{"task":{"machine":"box","permission":"plan"},"caller":{"launcher":"agy"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"teamwork"}}]}}`, wantReason: startdefaults.AgyModeIgnoredReadonly},
		{name: "caller tier agy-plan", body: `{"task":{"machine":"box"},"caller":{"tier":"agy-plan"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"swarm"}}]}}`, wantReason: startdefaults.AgyModeIgnoredSwarmReadonly},
		{name: "caller tier agy-ro", body: `{"task":{"machine":"box"},"caller":{"tier":"agy-ro"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"swarm"}}]}}`, wantReason: startdefaults.AgyModeIgnoredSwarmReadonly},
		{name: "rule candidate agy-plan", body: `{"task":{"machine":"box"},"start_defaults":{"rules":[{"when":{},"then":{"candidates":[{"name":"agy-plan"}],"agy_mode":"teamwork"}}]}}`, wantReason: startdefaults.AgyModeIgnoredReadonly},
		{name: "readonly flag with boost rule", body: `{"task":{"machine":"box","readonly":true},"caller":{"launcher":"agy"},"start_defaults":{"rules":[{"when":{},"then":{"agy_mode":"boost"}}]}}`, wantMode: "boost"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out := postAgyPreview(t, s, tc.body)
			if code != http.StatusOK {
				t.Fatalf("preview = status %d body %v, want 200", code, out)
			}
			if tc.wantMode != "" {
				if out["agy_mode"] != tc.wantMode || out["agy_mode_ignored_reason"] != nil {
					t.Fatalf("preview = %v, want agy_mode=%q", out, tc.wantMode)
				}
				return
			}
			if _, hasMode := out["agy_mode"]; hasMode || out["agy_mode_ignored_reason"] != tc.wantReason {
				t.Fatalf("preview = %v, want agy_mode omitted and agy_mode_ignored_reason=%q", out, tc.wantReason)
			}
		})
	}
}

// task_plan exposes agy_mode on the Plan card and snapshot, honors Plan card edits (override,
// explicit "" opt-out of start_defaults, legacy omission preserving assistant choice), and rejects invalid edits.
func TestTaskPlanAgyModeCardSnapshotAndEdits(t *testing.T) {
	ctx := context.Background()

	runPlan := func(t *testing.T, assistantMode *string, defaultRuleMode string, editBody string) (string, *string) {
		t.Helper()
		s, f := newTaskService(t)
		f.launcherList = []proto.Launcher{
			{Name: "claude", Agent: "claude"},
			{Name: "agy", Source: proto.HostAgy, Agent: "agy", BuiltinCompanion: true},
		}
		setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
		if defaultRuleMode != "" {
			stubStartDefaults(s, func(models.StartFacts) (models.StartDefaults, bool) {
				return models.StartDefaults{AgyMode: defaultRuleMode, By: "Policy"}, true
			})
		}
		task := map[string]any{
			"title": "Refactor sync", "prompt": "Split sync layer\n\n```go\nvar x = 1\n```",
			"machine": "box", "cwd": "/Users/me/code/app", "launcher": "agy",
			"readonly": false, "permission": "bypassPermissions", "why": "repo is on box",
			"done_when": []string{"CI is green"},
		}
		if assistantMode != nil {
			task["agy_mode"] = *assistantMode
		}
		args, _ := json.Marshal(map[string]any{"tasks": []any{task}})
		res, err := s.toolTaskPlan(ctx, "conv1", args)
		if err != nil || !strings.Contains(res, "nothing has started") {
			t.Fatalf("toolTaskPlan: %q %v", res, err)
		}
		id := planID(t, res)

		// Verify card JSON visibility and snapshotPlans visibility before starting.
		_, plans, _ := s.feed(ctx, "conv1", time.Time{})
		if plans[id] == nil {
			t.Fatalf("plan %s missing from feed: %+v", id, plans)
		}
		cardMode := plans[id].Tasks[0].AgyMode
		if assistantMode == nil && cardMode != nil {
			t.Fatalf("card unexpectedly set agy_mode: %q", *cardMode)
		}
		if assistantMode != nil && (cardMode == nil || *cardMode != *assistantMode) {
			t.Fatalf("card agy_mode = %v, want %q", cardMode, *assistantMode)
		}
		snaps, _ := s.snapshotPlans(ctx, time.UTC, time.Now())
		if len(snaps) != 1 || len(snaps[0].Titles) != 1 {
			t.Fatalf("snapshotPlans = %+v", snaps)
		}
		if assistantMode != nil && *assistantMode != "" {
			if !strings.Contains(snaps[0].Titles[0], "[agy:"+*assistantMode+"]") {
				t.Fatalf("snapshot plan title missing [agy:%s]: %q", *assistantMode, snaps[0].Titles[0])
			}
		} else if strings.Contains(snaps[0].Titles[0], "[agy:") {
			t.Fatalf("snapshot plan title unexpectedly tagged: %q", snaps[0].Titles[0])
		}

		var in struct {
			Tasks []PlanTask `json:"tasks"`
		}
		if err := json.Unmarshal([]byte(editBody), &in); err != nil {
			t.Fatal(err)
		}
		if _, err := s.startPlan(ctx, id, in.Tasks, false); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "agy start", func() bool { return len(startsOf(f)) == 1 })
		waitFor(t, "start bookkeeping", func() bool { return s.taskStarting.Load() == 0 })
		p, err := s.loadPlan(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		prompt, _ := startsOf(f)[0]["prompt"].(string)
		return prompt, p.Tasks[0].AgyMode
	}

	t.Run("assistant choice kept", func(t *testing.T) {
		for _, mode := range []string{"boost", "swarm"} {
			prompt, stored := runPlan(t, strp(mode), "", `{}`)
			if !strings.HasPrefix(prompt, "/"+mode+" Split sync layer\n\n```go\nvar x = 1\n```") || stored == nil || *stored != mode {
				t.Fatalf("mode %s: prompt=%q stored=%v", mode, prompt, stored)
			}
		}
	})
	t.Run("legacy client omitting agy_mode keeps assistant choice", func(t *testing.T) {
		prompt, stored := runPlan(t, strp("boost"), "", `{"tasks":[{"machine":"box"}]}`)
		if !strings.HasPrefix(prompt, "/boost Split sync layer") || stored == nil || *stored != "boost" {
			t.Fatalf("prompt=%q stored=%v", prompt, stored)
		}
	})
	t.Run("user card edit overrides to goal and swarm", func(t *testing.T) {
		for _, next := range []string{"goal", "swarm"} {
			prompt, stored := runPlan(t, strp("boost"), "teamwork", `{"tasks":[{"agy_mode":"`+next+`"}]}`)
			if !strings.HasPrefix(prompt, "/"+next+" Split sync layer") || stored == nil || *stored != next {
				t.Fatalf("override %s: prompt=%q stored=%v", next, prompt, stored)
			}
		}
	})
	t.Run("user card edit clears to empty and opts out of start_defaults", func(t *testing.T) {
		prompt, stored := runPlan(t, strp("swarm"), "swarm", `{"tasks":[{"agy_mode":""}]}`)
		if strings.HasPrefix(prompt, "/swarm") || strings.HasPrefix(prompt, "/teamwork") || !strings.HasPrefix(prompt, "Split sync layer") || stored == nil || *stored != "" {
			t.Fatalf("opt-out failed: prompt=%q stored=%v", prompt, stored)
		}
	})
	t.Run("invalid agy_mode rejected in task_plan and card edit", func(t *testing.T) {
		s, _ := agyDefaultsHub(t)
		badArgs, _ := json.Marshal(map[string]any{"tasks": []any{map[string]any{
			"title": "Bad", "prompt": "do work", "machine": "box", "cwd": "/Users/me/code/app",
			"launcher": "agy", "readonly": false, "permission": "bypassPermissions", "why": "box",
			"done_when": []string{"done"}, "agy_mode": "bogus",
		}}})
		if _, err := s.toolTaskPlan(ctx, "conv1", badArgs); err == nil {
			t.Fatal("task_plan accepted invalid agy_mode")
		}
		goodArgs, _ := json.Marshal(map[string]any{"tasks": []any{map[string]any{
			"title": "Good", "prompt": "do work", "machine": "box", "cwd": "/Users/me/code/app",
			"launcher": "agy", "readonly": false, "permission": "bypassPermissions", "why": "box",
			"done_when": []string{"done"},
		}}})
		res, err := s.toolTaskPlan(ctx, "conv1", goodArgs)
		if err != nil {
			t.Fatal(err)
		}
		id := planID(t, res)
		if _, err := s.startPlan(ctx, id, []PlanTask{{AgyMode: strp("bogus")}}, false); err == nil {
			t.Fatal("startPlan accepted invalid agy_mode edit")
		} else if varInv := new(planInvalid); !errors.As(err, varInv) {
			t.Fatalf("expected planInvalid, got %T: %v", err, err)
		}
	})
}

// Byte-0 injection preserves multiline prompts/codeblocks, stays before handoff/context/done_when,
// never duplicates an existing leading slash command, never injects on an empty prompt, and works
// on deferred Companion starts and agent_start.
func TestAgyModeByteZeroInjectionMultilineDedupAndAgentStart(t *testing.T) {
	ctx := context.Background()
	multiline := "Line 1: diagnose race\n\n```go\nfunc f() {\n\treturn\n}\n```\n    indented line"

	for _, tc := range []struct {
		name       string
		mode       string
		prompt     string
		wantPrefix string
		forbid     []string
	}{
		{name: "multiline boost preserves exact body at byte 0", mode: "boost", prompt: multiline, wantPrefix: "/boost " + multiline},
		{name: "multiline teamwork preserves exact body at byte 0", mode: "teamwork", prompt: multiline, wantPrefix: "/teamwork " + multiline},
		{name: "multiline swarm preserves exact body at byte 0", mode: "swarm", prompt: multiline, wantPrefix: "/swarm " + multiline},
		{name: "already starts with /swarm no duplicate", mode: "swarm", prompt: "/swarm existing workers\nline 2", wantPrefix: "/swarm existing workers\nline 2", forbid: []string{"/swarm /swarm"}},
		{name: "already starts with /boost no duplicate", mode: "boost", prompt: "/boost existing instructions\nline 2", wantPrefix: "/boost existing instructions\nline 2", forbid: []string{"/boost /boost"}},
		{name: "already starts with leading spaces + /goal no duplicate by teamwork", mode: "teamwork", prompt: "  \t/goal keep going\nline 2", wantPrefix: "/goal keep going\nline 2", forbid: []string{"/teamwork /goal", "/teamwork  "}},
		{name: "already starts with another slash command /plan no duplicate", mode: "swarm", prompt: "/plan outline first\nline 2", wantPrefix: "/plan outline first\nline 2", forbid: []string{"/swarm /plan"}},
		{name: "empty prompt never builds bare /swarm", mode: "swarm", prompt: "   \n\t ", wantPrefix: "", forbid: []string{"/swarm"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := agyDefaultsHub(t)
			task := agyDefaultsTask()
			task.Prompt = tc.prompt
			task.AgyMode = strp(tc.mode)
			if _, _, err := s.startTaskAgent(ctx, &task, false); err != nil {
				t.Fatal(err)
			}
			got, _ := startsOf(f)[0]["prompt"].(string)
			if tc.wantPrefix != "" && !strings.HasPrefix(got, tc.wantPrefix) {
				t.Fatalf("prompt = %q, want prefix %q", got, tc.wantPrefix)
			}
			for _, bad := range tc.forbid {
				if strings.Contains(got, bad) {
					t.Fatalf("prompt unexpectedly contains %q: %q", bad, got)
				}
			}
		})
	}

	// Deferred Companion start (leader on host agy) keeps /boost at byte 0 of deferredStart.text.
	t.Run("deferred companion start keeps byte 0 command", func(t *testing.T) {
		s, f := agyDefaultsHub(t)
		f.startReply = func(params map[string]any, session *proto.Session) *proto.StartInstead {
			session.Agent, session.Launcher = "agy", "agy"
			session.Starting = params["defer_mcp"] == true
			return nil
		}
		task := agyDefaultsTask()
		task.Role = roleLeader
		task.Host = proto.HostAgy
		task.Prompt = multiline
		task.AgyMode = strp("boost")
		if _, _, err := s.startTaskAgent(ctx, &task, false); err != nil {
			t.Fatal(err)
		}
		if task.deferredStart == nil {
			t.Fatal("expected deferredStart for leader on agy companion")
		}
		if !strings.HasPrefix(task.deferredStart.text, "/boost "+multiline) {
			t.Fatalf("deferredStart.text = %q", task.deferredStart.text)
		}
	})

	// agent_start injects on agy, omits on claude, and rejects invalid agy_mode.
	t.Run("agent_start agy vs claude", func(t *testing.T) {
		s, f := agyDefaultsHub(t)
		for _, mode := range []string{"goal", "swarm"} {
			before := len(startsOf(f))
			args, _ := json.Marshal(map[string]any{"machine": "box", "cwd": "/Users/me/code/app", "launcher": "agy", "prompt": multiline, "agy_mode": mode})
			if _, err := s.runTool(ctx, "server", "conv9", "agent_start", args); err != nil {
				t.Fatal(err)
			}
			if got, _ := startsOf(f)[before]["prompt"].(string); !strings.HasPrefix(got, "/"+mode+" "+multiline) {
				t.Fatalf("agent_start agy %s prompt = %q", mode, got)
			}
			argsClaude, _ := json.Marshal(map[string]any{"machine": "box", "cwd": "/Users/me/code/app", "launcher": "claude", "prompt": multiline, "agy_mode": mode})
			if _, err := s.runTool(ctx, "server", "conv9", "agent_start", argsClaude); err != nil {
				t.Fatal(err)
			}
			if got, _ := startsOf(f)[before+1]["prompt"].(string); strings.HasPrefix(got, "/"+mode) || !strings.Contains(got, multiline) {
				t.Fatalf("agent_start claude %s prompt = %q", mode, got)
			}
		}
		argsBad, _ := json.Marshal(map[string]any{"machine": "box", "cwd": "/Users/me/code/app", "launcher": "agy", "prompt": "hi", "agy_mode": "invalid"})
		if _, err := s.runTool(ctx, "server", "conv9", "agent_start", argsBad); err == nil {
			t.Fatal("agent_start accepted invalid agy_mode")
		}
	})
}

// Engine isolation: claude, codex, and cursor launchers never receive /boost, /goal, /teamwork, or /swarm
// from either start_defaults or an explicit task agy_mode.
func TestAgyModeEngineIsolationNonAgyLaunchersNeverInject(t *testing.T) {
	ctx := context.Background()
	for _, launcher := range []string{"claude", "gateway", "cx", "cursor"} {
		t.Run("via start_defaults/"+launcher, func(t *testing.T) {
			s, f := agyDefaultsHub(t)
			stubStartDefaults(s, func(models.StartFacts) (models.StartDefaults, bool) {
				return models.StartDefaults{AgyMode: "swarm", By: "Policy"}, true
			})
			task := defaultsTask()
			task.Launcher = launcher
			if _, _, err := s.startTaskAgent(ctx, &task, false); err != nil {
				t.Fatal(err)
			}
			got, _ := startsOf(f)[0]["prompt"].(string)
			for _, prefix := range []string{"/boost", "/goal", "/teamwork", "/swarm"} {
				if strings.HasPrefix(got, prefix) {
					t.Fatalf("non-agy launcher %s injected %s: %q", launcher, prefix, got)
				}
			}
			if task.AgyMode != nil {
				t.Fatalf("non-agy launcher %s set task.AgyMode=%q", launcher, *task.AgyMode)
			}
		})
		t.Run("via explicit task agy_mode/"+launcher, func(t *testing.T) {
			s, f := agyDefaultsHub(t)
			task := defaultsTask()
			task.Launcher = launcher
			task.AgyMode = strp("swarm")
			if _, _, err := s.startTaskAgent(ctx, &task, false); err != nil {
				t.Fatal(err)
			}
			got, _ := startsOf(f)[0]["prompt"].(string)
			for _, prefix := range []string{"/boost", "/goal", "/teamwork", "/swarm"} {
				if strings.HasPrefix(got, prefix) {
					t.Fatalf("non-agy launcher %s injected explicit %s: %q", launcher, prefix, got)
				}
			}
		})
	}
}

// Policy-filled agy_mode is not persisted into the stored plan and disappears when the policy
// expires or changes on retry, whereas a caller's own agy_mode (including explicit "" opt-out)
// wins and survives retries.
func TestStartDefaultsAgyModeNotStoredAndRetryBehavior(t *testing.T) {
	ctx := context.Background()
	s, f := agyDefaultsHub(t)
	policy := true
	stubStartDefaults(s, func(models.StartFacts) (models.StartDefaults, bool) {
		return models.StartDefaults{AgyMode: "boost", By: "Policy"}, policy
	})
	res, err := s.toolTaskPlan(ctx, "conv9", json.RawMessage(`{"tasks":[{"title":"Refactor sync","prompt":"split sync layer",
		"machine":"box","cwd":"/Users/me/code/app","launcher":"agy","why":"repo is on box",
		"permission":"bypassPermissions","done_when":["CI is green"],"expect_minutes":30}]}`))
	if err != nil {
		t.Fatal(err)
	}
	id := planID(t, res)
	if _, err := s.startPlan(ctx, id, nil, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "first agy start", func() bool { return len(startsOf(f)) == 1 })
	if got, _ := startsOf(f)[0]["prompt"].(string); !strings.HasPrefix(got, "/boost split sync layer") {
		t.Fatalf("policy did not apply: %q", got)
	}
	waitFor(t, "bookkeeping", func() bool { return s.taskStarting.Load() == 0 })
	p, err := s.loadPlan(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	stored := p.Tasks[0]
	if stored.AgyMode != nil {
		t.Fatalf("policy agy_mode leaked into stored plan: %q", *stored.AgyMode)
	}
	if !strings.Contains(stored.Why, "Policy") {
		t.Fatalf("why missing policy note: %q", stored.Why)
	}

	// Policy expired: retrying the stored task starts without /boost.
	policy = false
	if _, _, err := s.startTaskAgent(ctx, &stored, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := startsOf(f)[1]["prompt"].(string); strings.HasPrefix(got, "/boost") || !strings.HasPrefix(got, "split sync layer") {
		t.Fatalf("expired policy still applied on retry: %q", got)
	}

	// Caller explicit "" opt-out survives a retry even when a policy asks for swarm or boost.
	policy = true
	optOut := agyDefaultsTask()
	optOut.AgyMode = strp("")
	if _, _, err := s.startTaskAgent(ctx, &optOut, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := startsOf(f)[2]["prompt"].(string); strings.HasPrefix(got, "/boost") {
		t.Fatalf("policy overrode explicit empty agy_mode: %q", got)
	}
	if _, _, err := s.startTaskAgent(ctx, &optOut, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := startsOf(f)[3]["prompt"].(string); strings.HasPrefix(got, "/boost") {
		t.Fatalf("policy overrode explicit empty agy_mode on retry: %q", got)
	}
}

// Negative security guardrails:
// 1. origin:inbox conversations NEVER get agy_mode (neither via start_defaults nor explicit task_plan/startPlan/startTaskAgent/agent_start/sendParamsOwn).
// 2. Guest conversations NEVER get agy_mode.
// 3. Unreadable origins/guests store fails closed and blocks agy_mode.
// 4. Read-only (readonly:true, permission:plan, work_mode:research) and lightweight (workload:light) tasks NEVER auto-enable /teamwork or /swarm via start_defaults.
func TestAgyModeSecurityGuardrails(t *testing.T) {
	ctx := context.Background()

	t.Run("origin:inbox blocks all agy_mode paths", func(t *testing.T) {
		s, f := agyDefaultsHub(t)
		s.originSet(ctx, "server", "inbox-conv", conversationhistory.OriginInbox, "lark:msg1", "")
		stubStartDefaults(s, func(models.StartFacts) (models.StartDefaults, bool) {
			return models.StartDefaults{AgyMode: "teamwork", By: "Policy"}, true
		})

		// 1. task_plan rejects explicit agy_mode (including swarm) in origin:inbox conversation.
		for _, mode := range []string{"boost", "swarm"} {
			planArgs, _ := json.Marshal(map[string]any{"tasks": []any{map[string]any{
				"title": "Triage", "prompt": "investigate message", "machine": "box", "cwd": "/Users/me/code/app",
				"launcher": "agy", "readonly": false, "permission": "bypassPermissions", "why": "box",
				"done_when": []string{"done"}, "agy_mode": mode,
			}}})
			if _, err := s.toolTaskPlan(ctx, "inbox-conv", planArgs); err == nil || !strings.Contains(err.Error(), "origin:inbox") {
				t.Fatalf("task_plan in origin:inbox must refuse agy_mode %q, got: %v", mode, err)
			}
		}

		// 2. startPlan rejects card edit adding agy_mode to an origin:inbox plan.
		plainArgs, _ := json.Marshal(map[string]any{"tasks": []any{map[string]any{
			"title": "Triage", "prompt": "investigate message", "machine": "box", "cwd": "/Users/me/code/app",
			"launcher": "agy", "readonly": false, "permission": "bypassPermissions", "why": "box",
			"done_when": []string{"done"},
		}}})
		res, err := s.toolTaskPlan(ctx, "inbox-conv", plainArgs)
		if err != nil {
			t.Fatal(err)
		}
		id := planID(t, res)
		if _, err := s.startPlan(ctx, id, []PlanTask{{AgyMode: strp("teamwork")}}, false); err == nil {
			t.Fatal("startPlan allowed agy_mode edit on origin:inbox plan")
		}

		// 3. Starting the inbox plan with a teamwork start_defaults policy never injects /teamwork.
		if _, err := s.startPlan(ctx, id, nil, false); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "inbox plan start", func() bool { return len(startsOf(f)) == 1 })
		if got, _ := startsOf(f)[0]["prompt"].(string); strings.HasPrefix(got, "/teamwork") || strings.HasPrefix(got, "/boost") || strings.HasPrefix(got, "/goal") || strings.HasPrefix(got, "/swarm") {
			t.Fatalf("origin:inbox plan received agy_mode prefix: %q", got)
		}

		// 4. Direct startTaskAgent with pre-populated AgyMode on an inbox todo still blocks fail-closed.
		putTodo(s, todobook.Todo{ID: "todo_inbox_1", Origin: "inbox-conv", Title: "Inbox"})
		direct := agyDefaultsTask()
		direct.TodoID = "todo_inbox_1"
		direct.AgyMode = strp("swarm")
		if _, _, err := s.startTaskAgent(ctx, &direct, false); err != nil {
			t.Fatal(err)
		}
		if got, _ := startsOf(f)[1]["prompt"].(string); strings.HasPrefix(got, "/swarm") || strings.HasPrefix(got, "/teamwork") {
			t.Fatalf("direct startTaskAgent injected agy_mode for origin:inbox todo: %q", got)
		}

		// 5. Inbox item agent session (even without origin book entry) and literal "inbox" are blocked.
		s.inbox.Hold()
		s.inbox.look().Items()["item-1"] = &record.InboxItem{ID: "item-1", Agent: &record.InboxAgent{SessionID: "inbox-agent-sess"}}
		s.inbox.Release()
		putTodo(s, todobook.Todo{ID: "todo_inbox_item", Origin: "inbox-agent-sess"})
		viaItem := agyDefaultsTask()
		viaItem.TodoID = "todo_inbox_item"
		viaItem.AgyMode = strp("boost")
		if _, _, err := s.startTaskAgent(ctx, &viaItem, false); err != nil {
			t.Fatal(err)
		}
		if got, _ := startsOf(f)[2]["prompt"].(string); strings.HasPrefix(got, "/boost") {
			t.Fatalf("inbox item agent session injected /boost: %q", got)
		}

		// 6. agent_start refuses agy_mode from origin:inbox conversation.
		startArgs, _ := json.Marshal(map[string]any{
			"machine": "box", "cwd": "/Users/me/code/app", "launcher": "agy",
			"prompt": "check", "agy_mode": "boost",
		})
		if _, err := s.runTool(ctx, "server", "inbox-conv", "agent_start", startArgs); err == nil || !strings.Contains(err.Error(), "origin:inbox") {
			t.Fatalf("agent_start in origin:inbox must refuse agy_mode, got: %v", err)
		}

		// 7. sendParamsOwn strips agy_mode for origin:inbox sessions.
		params, _, err := s.sendParamsOwn(ctx, SendParams{
			MachineID: "server", SessionID: "inbox-conv",
			Params: map[string]any{"text": "hi", "agy_mode": "teamwork"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := params["agy_mode"]; exists {
			t.Fatalf("sendParamsOwn kept agy_mode for origin:inbox: %v", params)
		}
	})

	t.Run("guest session blocks all agy_mode paths", func(t *testing.T) {
		s, f := agyDefaultsHub(t)
		if err := s.guestSet(ctx, "server", "guest-conv", []string{"lark_agent_reply"}); err != nil {
			t.Fatal(err)
		}
		stubStartDefaults(s, func(models.StartFacts) (models.StartDefaults, bool) {
			return models.StartDefaults{AgyMode: "teamwork", By: "Policy"}, true
		})

		// 1. task_plan rejects explicit agy_mode.
		planArgs, _ := json.Marshal(map[string]any{"tasks": []any{map[string]any{
			"title": "Guest", "prompt": "reply", "machine": "box", "cwd": "/Users/me/code/app",
			"launcher": "agy", "readonly": false, "permission": "bypassPermissions", "why": "box",
			"done_when": []string{"done"}, "agy_mode": "goal",
		}}})
		if _, err := s.toolTaskPlan(ctx, "guest-conv", planArgs); err == nil || !strings.Contains(err.Error(), "guest") {
			t.Fatalf("task_plan in guest conversation must refuse agy_mode, got: %v", err)
		}

		// 2. start_defaults and explicit PlanTask.AgyMode blocked for guest todo.
		putTodo(s, todobook.Todo{ID: "todo_guest_1", Origin: "guest-conv", Title: "Guest"})
		for _, explicit := range []*string{nil, strp("teamwork"), strp("swarm"), strp("boost")} {
			task := agyDefaultsTask()
			task.TodoID = "todo_guest_1"
			task.AgyMode = explicit
			before := len(startsOf(f))
			if _, _, err := s.startTaskAgent(ctx, &task, false); err != nil {
				t.Fatal(err)
			}
			got, _ := startsOf(f)[before]["prompt"].(string)
			for _, prefix := range []string{"/boost", "/goal", "/teamwork", "/swarm"} {
				if strings.HasPrefix(got, prefix) {
					t.Fatalf("guest todo (explicit=%v) received %s: %q", explicit, prefix, got)
				}
			}
		}

		// 3. agent_start refuses agy_mode in guest conversation.
		startArgs, _ := json.Marshal(map[string]any{
			"machine": "box", "cwd": "/Users/me/code/app", "launcher": "agy",
			"prompt": "check", "agy_mode": "swarm",
		})
		if _, err := s.runTool(ctx, "server", "guest-conv", "agent_start", startArgs); err == nil || !strings.Contains(err.Error(), "guest") {
			t.Fatalf("agent_start in guest conversation must refuse agy_mode, got: %v", err)
		}

		// 4. sendParamsOwn strips agy_mode for guest sessions.
		params, _, err := s.sendParamsOwn(ctx, SendParams{
			MachineID: "server", SessionID: "guest-conv",
			Params: map[string]any{"text": "hi", "agy_mode": "swarm"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := params["agy_mode"]; exists {
			t.Fatalf("sendParamsOwn kept agy_mode for guest: %v", params)
		}
	})

	t.Run("store outage fails closed and blocks agy_mode", func(t *testing.T) {
		for _, failKey := range []string{origins.Key, guestsKey, ledger.MutesKey} {
			t.Run(failKey, func(t *testing.T) {
				f := newFakeHub().withMachine()
				f.sessions["box"] = nil
				f.devices = []Device{
					{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
					{ID: "box", Name: "box", Home: "/Users/me", Online: true, Reachable: true},
				}
				f.zshrc = map[string][]proto.Launcher{
					"box": {{Name: "agy", Source: proto.HostAgy, Agent: "agy", BuiltinCompanion: true}},
				}
				st := &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}, failKey: failKey}
				s := newServiceOn(t, f, st)
				stubStartDefaults(s, func(models.StartFacts) (models.StartDefaults, bool) {
					return models.StartDefaults{AgyMode: "boost", By: "Policy"}, true
				})
				putTodo(s, todobook.Todo{ID: "todo_outage", Origin: "conv_any"})
				task := agyDefaultsTask()
				task.TodoID = "todo_outage"
				// While the origins or the guests cannot be read, whose tree the to-do is in cannot be told, and an agy
				// start (which picks its own session id) is refused with nothing started (larkxdm.Service.KeepStart).
				_, _, err := s.startTaskAgent(ctx, &task, false)
				if unreadable := failKey != ledger.MutesKey; unreadable != (err != nil) || unreadable && len(startsOf(f)) > 0 {
					t.Fatalf("store outage on %s: start err=%v, starts %d", failKey, err, len(startsOf(f)))
				}
				if starts := startsOf(f); len(starts) > 0 && strings.HasPrefix(starts[0]["prompt"].(string), "/boost") {
					t.Fatalf("store outage on %s did not fail closed: %q", failKey, starts[0]["prompt"])
				}
			})
		}
	})

	t.Run("unreadable planID fails closed and blocks agy_mode", func(t *testing.T) {
		s, f := agyDefaultsHub(t)
		stubStartDefaults(s, func(models.StartFacts) (models.StartDefaults, bool) {
			return models.StartDefaults{AgyMode: "swarm", By: "Policy"}, true
		})
		for _, explicit := range []*string{nil, strp("swarm")} {
			task := agyDefaultsTask()
			task.planID = "plan_missing_unreadable"
			task.AgyMode = explicit
			before := len(startsOf(f))
			if _, _, err := s.startTaskAgent(ctx, &task, false); err != nil {
				t.Fatal(err)
			}
			got, _ := startsOf(f)[before]["prompt"].(string)
			for _, prefix := range []string{"/boost", "/goal", "/teamwork", "/swarm"} {
				if strings.HasPrefix(got, prefix) {
					t.Fatalf("unreadable planID (explicit=%v) did not fail closed: %q", explicit, got)
				}
			}
		}
	})

	t.Run("startPlan and task_plan reject agy_mode when task linked todo is restricted", func(t *testing.T) {
		s, _ := agyDefaultsHub(t)
		s.originSet(ctx, "server", "inbox-conv-2", conversationhistory.OriginInbox, "lark:msg2", "")
		// An inbox-origin todo supervised by an ordinary conversation: both task_plan and startPlan must refuse agy_mode.
		putTodo(s, todobook.Todo{ID: "todo_from_inbox", Origin: "inbox-conv-2", Title: "Inbox Todo", Supervision: &todobook.Supervision{Supervisor: "conv_ordinary"}})
		withModeArgs, _ := json.Marshal(map[string]any{"tasks": []any{map[string]any{
			"title": "Follow up", "prompt": "check", "machine": "box", "cwd": "/Users/me/code/app",
			"launcher": "agy", "readonly": false, "permission": "bypassPermissions", "why": "box",
			"done_when": []string{"done"}, "todo_id": "todo_from_inbox", "agy_mode": "boost",
		}}})
		if _, err := s.toolTaskPlan(ctx, "conv_ordinary", withModeArgs); err == nil || !strings.Contains(err.Error(), "origin:inbox") {
			t.Fatalf("task_plan accepted agy_mode for task reusing an origin:inbox todo: %v", err)
		}
		args, _ := json.Marshal(map[string]any{"tasks": []any{map[string]any{
			"title": "Follow up", "prompt": "check", "machine": "box", "cwd": "/Users/me/code/app",
			"launcher": "agy", "readonly": false, "permission": "bypassPermissions", "why": "box",
			"done_when": []string{"done"}, "todo_id": "todo_from_inbox",
		}}})
		res, err := s.toolTaskPlan(ctx, "conv_ordinary", args)
		if err != nil {
			t.Fatal(err)
		}
		id := planID(t, res)
		if _, err := s.startPlan(ctx, id, []PlanTask{{AgyMode: strp("boost")}}, false); err == nil {
			t.Fatal("startPlan accepted agy_mode edit for task reusing an origin:inbox todo")
		} else {
			var inv planInvalid
			if !errors.As(err, &inv) {
				t.Fatalf("expected planInvalid, got %T: %v", err, err)
			}
		}
	})

	t.Run("start_defaults blocks teamwork and swarm on readonly and lightweight tasks", func(t *testing.T) {
		for _, mode := range []string{"teamwork", "swarm"} {
			for _, tc := range []struct {
				name string
				edit func(*PlanTask)
			}{
				{name: "readonly=true", edit: func(p *PlanTask) { p.Readonly = true; p.DoneWhen = nil }},
				{name: "capability=readonly", edit: func(p *PlanTask) { p.Capability = "readonly"; p.DoneWhen = nil }},
				{name: "capability=READONLY_with_default_permission", edit: func(p *PlanTask) { p.Capability = " READONLY "; p.Permission = "default"; p.DoneWhen = nil }},
				{name: "tier=agy-ro", edit: func(p *PlanTask) { p.Tier = "agy-ro"; p.Launcher, p.Permission, p.DoneWhen = "", "", nil }},
				{name: "permission=plan", edit: func(p *PlanTask) { p.Permission = "plan" }},
				{name: "work_mode=research", edit: func(p *PlanTask) { p.Brief = &briefs.TaskBrief{WorkModeNow: assistantwire.WorkModeResearch} }},
				{name: "workload=light", edit: func(p *PlanTask) { p.PlacementConstraints = &assistantwire.PlacementConstraints{Workload: "light"} }},
			} {
				t.Run(mode+"/"+tc.name, func(t *testing.T) {
					s, f := agyDefaultsHub(t)
					stubStartDefaults(s, func(models.StartFacts) (models.StartDefaults, bool) {
						return models.StartDefaults{AgyMode: mode, By: "Policy"}, true
					})
					task := agyDefaultsTask()
					tc.edit(&task)
					if _, _, err := s.startTaskAgent(ctx, &task, false); err != nil {
						t.Fatal(err)
					}
					if got, _ := startsOf(f)[0]["prompt"].(string); strings.HasPrefix(got, "/"+mode) || task.AgyMode != nil {
						t.Fatalf("%s/%s auto-enabled /%s: prompt=%q task.AgyMode=%v", mode, tc.name, mode, got, task.AgyMode)
					}
				})
			}
		}
		t.Run("taskStartFacts treats capability=readonly as readonly while preserving plan parity", func(t *testing.T) {
			s, _ := agyDefaultsHub(t)
			if facts := s.taskStartFacts(ctx, &PlanTask{Machine: "box", Capability: "readonly"}); !facts.Readonly {
				t.Fatalf("taskStartFacts(capability=readonly).Readonly = false, want true")
			}
			if facts := s.taskStartFacts(ctx, &PlanTask{Machine: "box", Permission: "plan"}); facts.Readonly || facts.Permission != "plan" {
				t.Fatalf("taskStartFacts(permission=plan) = %+v, want Readonly=false Permission=plan for preview parity", facts)
			}
		})
		t.Run("task_plan capability=readonly withholds start_defaults swarm", func(t *testing.T) {
			s, f := agyDefaultsHub(t)
			stubStartDefaults(s, func(models.StartFacts) (models.StartDefaults, bool) {
				return models.StartDefaults{AgyMode: "swarm", By: "Policy"}, true
			})
			args, _ := json.Marshal(map[string]any{"tasks": []any{map[string]any{
				"title": "Inspect", "prompt": "inspect code", "machine": "box", "cwd": "/Users/me/code/app",
				"launcher": "agy", "capability": "readonly", "why": "box", "goal": "summarize findings",
			}}})
			res, err := s.toolTaskPlan(ctx, "conv1", args)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(res, "nothing has started") {
				if _, err := s.startPlan(ctx, planID(t, res), nil, false); err != nil {
					t.Fatal(err)
				}
			}
			waitFor(t, "capability=readonly start", func() bool { return len(startsOf(f)) == 1 })
			if got, _ := startsOf(f)[0]["prompt"].(string); strings.HasPrefix(got, "/swarm") {
				t.Fatalf("capability=readonly task auto-enabled /swarm: %q", got)
			}
		})
		s, f := agyDefaultsHub(t)
		stubStartDefaults(s, func(models.StartFacts) (models.StartDefaults, bool) {
			return models.StartDefaults{AgyMode: "boost", By: "Policy"}, true
		})
		ro := agyDefaultsTask()
		ro.Readonly, ro.DoneWhen = true, nil
		if _, _, err := s.startTaskAgent(ctx, &ro, false); err != nil {
			t.Fatalf("read-only agy boost task failed: %v", err)
		}
		if got, _ := startsOf(f)[0]["prompt"].(string); !strings.HasPrefix(got, "/boost ") || ro.AgyMode == nil || *ro.AgyMode != "boost" {
			t.Fatalf("read-only agy boost did not apply: prompt=%q agy_mode=%v", got, ro.AgyMode)
		}
	})
}
