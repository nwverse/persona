package prompts_test

// Tests that lived in the assistant root package although they test only this package's API (#7891).

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

// interaction_answer carries arbitrary question text in values, not object keys. Its complete schema stays within the
// portable subset: no combinators or union-type arrays at any depth, and answer_items has one fixed object shape.
func TestInteractionAnswerSchemaHasPortableAnswerItems(t *testing.T) {
	tool := prompts.Tool("interaction_answer")
	if !strings.Contains(tool.Description, "including routed internal assistant cards") ||
		!strings.Contains(tool.Description, "never your own or a non-routed assistant card") {
		t.Errorf("description loses the routed-internal exception: %s", tool.Description)
	}
	raw := tool.InputSchema
	var schema struct {
		Properties struct {
			AnswerItems struct {
				Type  string `json:"type"`
				Items struct {
					Type                 string   `json:"type"`
					Required             []string `json:"required"`
					AdditionalProperties *bool    `json:"additionalProperties"`
					Properties           struct {
						Question struct {
							Type string `json:"type"`
						} `json:"question"`
						Options struct {
							Type     string `json:"type"`
							MinItems int    `json:"minItems"`
							Items    struct {
								Type string `json:"type"`
							} `json:"items"`
						} `json:"options"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"answer_items"`
			Answers struct {
				Type string `json:"type"`
			} `json:"answers"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	items := schema.Properties.AnswerItems
	if items.Type != "array" || items.Items.Type != "object" {
		t.Errorf("answer_items = %q of %q, want an array of objects", items.Type, items.Items.Type)
	}
	if !slices.Equal(items.Items.Required, []string{"question", "options"}) {
		t.Errorf("answer_items required = %v", items.Items.Required)
	}
	if items.Items.AdditionalProperties == nil || *items.Items.AdditionalProperties {
		t.Error("answer_items items must reject additional properties")
	}
	properties := items.Items.Properties
	if properties.Question.Type != "string" || properties.Options.Type != "array" ||
		properties.Options.MinItems != 1 || properties.Options.Items.Type != "string" {
		t.Errorf("answer_items properties = %+v", properties)
	}
	if schema.Properties.Answers.Type != "object" {
		t.Errorf("legacy answers type = %q, want object", schema.Properties.Answers.Type)
	}

	var walk func(any, string)
	walk = func(node any, path string) {
		switch n := node.(type) {
		case map[string]any:
			for _, key := range []string{"anyOf", "oneOf", "allOf"} {
				if _, has := n[key]; has {
					t.Errorf("%s: %s is not portable", path, key)
				}
			}
			if types, ok := n["type"].([]any); ok {
				t.Errorf("%s: union type %v is not portable", path, types)
			}
			for key, child := range n {
				walk(child, path+"."+key)
			}
		case []any:
			for _, child := range n {
				walk(child, path+"[]")
			}
		}
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	walk(decoded, "interaction_answer")
}

func TestSupervisionEventsContainFactsNotPolicy(t *testing.T) {
	policy := prompts.RenderSupervisionInstructions()
	for _, name := range []string{"overdue", "estimate_due", "parked_due", "park_decided", "inbox", "ask", "escalated", "leader_stuck", "recheck", "undecidable", "owner_cannot_answer", "decide", "all_stopped", "pr_conflict"} {
		t.Run(name, func(t *testing.T) {
			p := prompts.Supervise{Leader: true, Side: true, Background: true, Escalated: true, BackgroundEscalated: true,
				LeaderStuck: true, Overdue: true, ParkedDue: true, ParkDecided: true, Asked: true, AskMinutes: 5, PushGrading: true, Decisions: true, Inbox: true,
				Entries: []prompts.SuperviseEntry{{ID: "todo_example", Title: "Example task", Kind: name, Last: "Task evidence"}}}
			text := prompts.RenderSupervise(p)
			for _, banned := range []string{"怎么处理", "task_review", "agent_send", "ask_escalate", "interaction_answer", "supervision_finish", "task_scope", "验收以它", "按任务本身", "Check each participant's stated wait", "Waiting on another stopped participant"} {
				if strings.Contains(text, banned) {
					t.Fatalf("event contains handling policy %q", banned)
				}
			}
			if !strings.Contains(text, "todo_example") || !strings.Contains(text, "Task evidence") || !strings.Contains(text, "signal="+name) {
				t.Fatal("event lost its task, signal or Agent facts")
			}
			if prompts.RenderSupervisionInstructions() != policy {
				t.Fatal("policy bytes vary with task/event/role data")
			}
		})
	}
	for _, background := range []bool{false, true} {
		common := prompts.RenderAssistantClaudeMD(prompts.AssistantClaudeMD{BackgroundSupervisor: background})
		if common != prompts.RenderAssistantClaudeMD(prompts.AssistantClaudeMD{}) {
			t.Fatal("supervisor-mode changes rewrote the directory shared by ordinary chats")
		}
		for _, banned := range []string{"## Task supervision", "visibility: \"silent\"", "cost_of_waiting", "user_check", "独立评审"} {
			if strings.Contains(common, banned) {
				t.Fatalf("shared instructions contain detailed policy %q", banned)
			}
		}
	}
	for _, role := range []prompts.AssistantContext{
		{Leader: true, Owner: "Example user", LeaderName: "Example direction"},
		{Background: true, Owner: "Example user"},
	} {
		text := prompts.RenderAssistantContext(role)
		for _, banned := range []string{"task_review", "agent_send", "leader_progress", "supervision_finish", "todo_create"} {
			if strings.Contains(text, banned) {
				t.Fatalf("role facts repeated handling policy %q", banned)
			}
		}
	}
	// #5732 has no background startup prompt: an existing legacy conversation only finishes its old work.
}

func TestRepositoryRetrievalGuidanceContract(t *testing.T) {
	// These scenarios pin available guidance and tool behavior, NOT model choice.
	// No live model, launcher, private service or mandatory lookup preflight runs.
	list, get, plan := prompts.Tool("repositories_list"), prompts.Tool("repository_get"), prompts.Tool("task_plan")
	for _, scenario := range []struct {
		name, text string
		phrases    []string
	}{
		{"ambiguous repository", list.Description, []string{"resolve repository identity", "repository_get"}},
		{"explicit URL or path", plan.Description, []string{"Explicit repo URL/path wins"}}, // #25525's wording
		{"optional repository lookup", plan.Description, []string{"Optional lookup", "only for repo work"}},
		{"reference not permission", get.Description, []string{"not authorization", "never infer", "machine", "checkout"}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			for _, phrase := range scenario.phrases {
				if !strings.Contains(scenario.text, phrase) {
					t.Errorf("guidance missing %q", phrase)
				}
			}
		})
	}
	for _, tool := range []string{"repositories_list", "repository_get"} {
		var schema map[string]any
		_ = json.Unmarshal(prompts.Tool(tool).InputSchema, &schema)
		properties := schema["properties"].(map[string]any)
		if _, exists := properties["manager_id"]; exists || schema["additionalProperties"] != false {
			t.Fatalf("scope-bearing schema: %s", tool)
		}
	}
}

// The exact morning shape: 09:00 facts naming the previous evening 19:20 stamp and both blocker durations.
func TestBriefLeadersMorningLineShape(t *testing.T) {
	out := prompts.RenderBriefFacts(prompts.BriefFacts{Hours: 12, Leaders: []prompts.BriefLeader{{
		Name: "基建", Open: 2, Stuck: 1, StuckWait: "2 天",
		ParkedLong: 1, ParkedWait: "3 天",
		UpdatedAt: "11-29 19:20", Reached: "方向小结：侧栏上线",
	}}})
	line := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "基建：") {
			line = l
		}
	}
	if line == "" {
		t.Fatalf("leader line not rendered:\n%s", out)
	}
	for _, want := range []string{
		"在办 2 件",
		"卡住 1 件（最久 2 天）",
		"长期外部搁置 1 件（最久 3 天）",
		"主管最近小结（11-29 19:20）",
		"方向小结：侧栏上线",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("leader line missing %q\nline: %s", want, line)
		}
	}
}

// The main chat's rule for a task's model picks a collaboration role by kind of work,
// passes explicit user-requested models verbatim, and says what to do when no role fits.
func TestTaskModelRuleNamesNoModel(t *testing.T) {
	md := prompts.RenderAssistantClaudeMD(prompts.AssistantClaudeMD{})
	_, rest, ok := strings.Cut(md, "按工作选协作角色 `tier`")
	if !ok {
		t.Fatal("CLAUDE.md has no rule for a task's model")
	}
	rule, _, ok := strings.Cut(rest, "说明 `why`。")
	if !ok {
		t.Fatal("the rule does not end with stating the choice in why")
	}
	for _, want := range []string{"`medium`", "返工先加档", "省略 `effort`", "无合适角色用默认", "`model` 原样传", "保留模型"} {
		if !strings.Contains(rule, want) {
			t.Errorf("the rule lacks %q", want)
		}
	}
	lower := strings.ToLower(rule)
	for _, name := range []string{"claude", "opus", "sonnet", "haiku", "fable", "gpt", "gemini", "codex", "deepseek"} {
		if strings.Contains(lower, name) {
			t.Errorf("the rule names %q", name)
		}
	}
}

func TestTaskReviewSchemaOffersExternalEventInteractionID(t *testing.T) {
	var schema struct {
		Properties struct {
			Evidence struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"evidence"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(prompts.Tool("task_review").InputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	raw, ok := schema.Properties.Evidence.Properties["interaction_id"]
	if !ok {
		t.Fatal("task_review's external-event evidence cannot name the existing pending interaction")
	}
	var field struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &field); err != nil || field.Type != "string" {
		t.Fatalf("evidence.interaction_id schema = %s, %v", raw, err)
	}
}

// Delegate's explicit Chinese aliases predate the Inbox contract; other language names use the existing English
// fallback while the supplied rule stays in its original language.
func TestSharedRulesHonorDelegateLanguageAliases(t *testing.T) {
	const rule = "No envíes sin confirmación. 原文 #42"
	legacy := prompts.RenderAgentDelegate(prompts.AgentDelegate{Rules: rule})
	for _, l := range []string{"zh-Hans", "简体中文"} {
		if text := prompts.RenderAgentDelegate(prompts.AgentDelegate{Language: l, Rules: rule}); text != legacy {
			t.Fatalf("legacy alias %s changed the policy", l)
		}
	}
	for _, tc := range []struct{ language, heading string }{
		{"English", "The user's own rules (take precedence over the defaults above):"},
		{"日本語", "ユーザー自身のルール（上の既定の判断より優先）："},
		{"Français", "The user's own rules (take precedence over the defaults above):"},
	} {
		if text := prompts.RenderAgentDelegate(prompts.AgentDelegate{Language: tc.language, Rules: rule}); !strings.HasSuffix(text, tc.heading+"\n"+rule) {
			t.Fatalf("rules in %s: %q", tc.language, text)
		}
	}
}

func TestTaskDonePromptKeepsOriginalTaskWhenSourceWasLost(t *testing.T) {
	text := prompts.RenderTaskDoneInput(prompts.TaskDoneInput{Title: "Fix login", Prompt: "Fix and test login", Criteria: []string{"Login test passes"},
		Replies: []prompts.TaskDoneReply{{Machine: "Computer", Ask: "Answer an unrelated parser question", Text: "The question was answered."}}})
	for _, want := range []string{"Fix and test login", "Login test passes", "不替代原任务"} { // i18n-ignore: prompt contract
		if !strings.Contains(text, want) {
			t.Fatalf("input lacks %q: %s", want, text)
		}
	}
	if strings.Contains(text, "用户后来给它的要求") { // i18n-ignore: removed misleading prompt heading
		t.Fatal("an unknown source is still described as a later user requirement")
	}
	system := prompts.RenderTaskDone(prompts.TaskDone{Owner: "User"})
	if strings.Contains(system, "派活时的要求已经在之前几轮里处理过") || !strings.Contains(system, "不能推断原来的要求") { // i18n-ignore: prompt contract
		t.Fatal("new questions still implicitly complete the original task")
	}
}

// The words reach the conversation as the instruction note (the prompt that tells it what to do).
func TestInboxSayAnythingNote(t *testing.T) {
	if prompts.NoteInstructed == "" {
		t.Fatal("no instruction note")
	}
}

// The messages the leader and its workers are given.
func TestTaskLeaderMessages(t *testing.T) {
	for _, want := range []string{"you are the leader of this task", "task_plan", "default permission mode", "Persona · supervision", "task_review", "stop and ask the user"} {
		if !strings.Contains(prompts.RenderTaskLeader(prompts.TaskLeader{}), want) {
			t.Errorf("the leader's brief lacks %q", want)
		}
	}
	for _, want := range []string{"handed to you by the leader", "report_to_supervisor", "cannot hand it on", "stop and ask the user"} {
		if !strings.Contains(prompts.RenderTaskWorker(false), want) {
			t.Errorf("the worker's brief lacks %q", want)
		}
	}
	entries := []prompts.SuperviseEntry{{ID: "todo_1", Title: "改登录页", Kind: "report", Report: "question", Said: "用哪个分支？", Step: 2, Steps: 5,
		DoneWhen: []string{"测试通过"}, Round: 1}}
	got := prompts.RenderWorkerSupervise(entries)
	for _, want := range []string{"Persona · supervision: 1 of the worker tasks", `1. "改登录页" (todo_1): the worker reports a question for you (step 2 of 5)`,
		"sent back 1 time(s)", "Done when: 测试通过", "It said:\n   用哪个分支？", "task_review", "You can review your own workers only"} {
		if !strings.Contains(got, want) {
			t.Errorf("the worker supervision message lacks %q:\n%s", want, got)
		}
	}
}

// The lineage fields must survive the real snapshot template, not only the API projection: a continuation's nested
// with block changes dot to the linked id, so its link belongs to the task captured as $t (#5732).
func TestSnapshotRendersTakeoverLinks(t *testing.T) {
	text := prompts.RenderSnapshot(prompts.Snapshot{Now: time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC), Zone: "UTC",
		Tasks: []prompts.SnapshotTask{
			{ID: "todo_old", Title: "Old card", State: "已取消", CancelledReason: "方案调整", SupersededBy: "todo_new", SupersededByLink: "https://hub.example.com/todos?id=todo_new"},
			{ID: "todo_new", Title: "New card", State: "已交付·待看", Continues: "todo_old", ContinuesLink: "https://hub.example.com/todos?id=todo_old"},
		}})
	for _, want := range []string{"已由新卡 todo_new 接手（链接 https://hub.example.com/todos?id=todo_new）",
		"接手自 todo_old（链接 https://hub.example.com/todos?id=todo_old）", "已取消：方案调整"} {
		if !strings.Contains(text, want) {
			t.Errorf("snapshot lacks %q:\n%s", want, text)
		}
	}
}
