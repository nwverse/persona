package toolschema_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolschema"
)

func TestAllPromptToolsHaveNoRawSchemaProblems(t *testing.T) {
	langs := []string{"en", "zh-Hans", "ja"}
	names := prompts.ToolNames()
	if len(names) == 0 {
		t.Fatal("prompts.ToolNames() returned no tools")
	}

	for _, lang := range langs {
		for _, name := range names {
			tool := prompts.Tool(name, lang)
			if probs := toolschema.Problems(tool.InputSchema); len(probs) != 0 {
				t.Errorf("prompts.Tool(%q, %q) raw schema problems: %v", name, lang, probs)
			}
			fp1 := toolschema.Fingerprint(tool.InputSchema)
			fp2 := toolschema.Fingerprint(tool.InputSchema)
			if fp1 == "" || fp1 != fp2 {
				t.Errorf("prompts.Tool(%q, %q) non-deterministic or empty fingerprint: %q vs %q", name, lang, fp1, fp2)
			}

			sotaTool := prompts.SOTATool(name, lang)
			if probs := toolschema.Problems(sotaTool.InputSchema); len(probs) != 0 {
				t.Errorf("prompts.SOTATool(%q, %q) raw schema problems: %v", name, lang, probs)
			}

			sotaDef := toolschema.SOTADefinition(proto.Tool{
				Name:        tool.Name,
				Description: tool.Description,
				InputSchema: tool.InputSchema,
			}, lang)
			if probs := toolschema.Problems(sotaDef.InputSchema); len(probs) != 0 {
				t.Errorf("SOTADefinition(%q, %q) schema problems: %v", name, lang, probs)
			}
			if fp := toolschema.Fingerprint(sotaDef.InputSchema); fp == "" {
				t.Errorf("SOTADefinition(%q, %q) empty fingerprint", name, lang)
			}
		}

		for _, meta := range toolschema.SOTAMetaDefinitions(lang) {
			if probs := toolschema.Problems(meta.InputSchema); len(probs) != 0 {
				t.Errorf("SOTAMetaDefinitions(%q)[%q] schema problems: %v", lang, meta.Name, probs)
			}
			fp1 := toolschema.Fingerprint(meta.InputSchema)
			fp2 := toolschema.Fingerprint(meta.InputSchema)
			if fp1 == "" || fp1 != fp2 {
				t.Errorf("SOTAMetaDefinitions(%q)[%q] fingerprint = %q / %q", lang, meta.Name, fp1, fp2)
			}
		}
	}
}

func TestDispatchContractsSurvivePortableSchema(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		for _, tc := range []struct {
			tool, path string
			wants      []string
		}{
			{"task_plan", "properties.tasks.items.properties.cwd", []string{"Required", "scratch/backend/container", "workspace=none"}},
			{"task_plan", "properties.tasks.items.properties.distinct_from", []string{"mutually exclusive", "continues", "todo_id"}},
			{"task_review", "", []string{"index or nonempty criterion", "follow_up_todo_id/mode", "accepted+nonempty deferred_scope"}},
			{"task_retry", "properties.reason", []string{"Non-blank", "300 characters"}},
			{"ask_user", "properties.questions.items.properties.recommend", []string{"every question", "why_owner=irreversible"}},
		} {
			for _, tool := range []prompts.MCPTool{prompts.Tool(tc.tool, lang), prompts.SOTATool(tc.tool, lang)} {
				raw := toolschema.Portable(tool.InputSchema)
				if problems := toolschema.Problems(raw); len(problems) != 0 {
					t.Fatal(problems)
				}
				var node map[string]any
				if err := json.Unmarshal(raw, &node); err != nil {
					t.Fatal(err)
				}
				if tc.path != "" {
					for _, key := range strings.Split(tc.path, ".") {
						node, _ = node[key].(map[string]any)
					}
				}
				desc, _ := node["description"].(string)
				for _, want := range tc.wants {
					if !strings.Contains(desc, want) {
						t.Errorf("%s/%s %s lacks %q: %q", tc.tool, lang, tc.path, want, desc)
					}
				}
				if tc.tool == "task_retry" && (node["minLength"] != float64(1) || node["maxLength"] != float64(300)) {
					t.Errorf("retry reason bounds lost: %v", node)
				}
			}
		}
	}
}
