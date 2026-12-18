package prompts

import (
	"strings"
	"testing"
)

// TestSlimTaskHandoffDeliveryPRRole pins the role split in all three languages: implementation hints
// name the task's own delivery PR only; non-implementation roles omit delivery_pr entirely.
func TestSlimTaskHandoffDeliveryPRRole(t *testing.T) {
	langs := []struct {
		id            string
		language      string
		implementWord string
		referenceWord string
	}{
		{"zh-Hans-default", "", "本任务自己的交付 PR", "参考"},
		{"en", "English", "this task's own delivery PR", "reference"},
		{"ja", "日本語", "本タスク自身の PR", "参照"},
	}
	for _, lang := range langs {
		t.Run(lang.id, func(t *testing.T) {
			impl := RenderSlimTaskHandoff(SlimTaskHandoff{
				TaskHandoff:    TaskHandoff{Language: lang.language},
				HasTodo:        true,
				DeliveryPRHint: true,
			})
			if !strings.Contains(impl, "delivery_pr") {
				t.Fatalf("implementation handoff (%q) lost delivery_pr:\n%s", lang.id, impl)
			}
			if !strings.Contains(impl, lang.implementWord) {
				t.Fatalf("implementation handoff (%q) lacks scoped wording %q:\n%s", lang.id, lang.implementWord, impl)
			}
			if lang.referenceWord != "" && !strings.Contains(impl, lang.referenceWord) {
				t.Fatalf("implementation handoff (%q) lacks tested/reference exclusion %q", lang.id, lang.referenceWord)
			}

			nonImpl := RenderSlimTaskHandoff(SlimTaskHandoff{
				TaskHandoff:    TaskHandoff{Language: lang.id},
				HasTodo:        true,
				DeliveryPRHint: false,
			})
			if strings.Contains(nonImpl, "delivery_pr") {
				t.Fatalf("non-implementation handoff (%q) must not mention delivery_pr:\n%s", lang.id, nonImpl)
			}
		})
	}
}

// Read-only callers keep omitting the hint even if a renderer forgets the role bit: the template's
// previous Readonly gate is no longer the condition, so the Go caller owns the decision; this test
// documents that the boolean is the single switch.
func TestSlimTaskHandoffDeliveryPRHintIsExplicitSwitch(t *testing.T) {
	off := RenderSlimTaskHandoff(SlimTaskHandoff{HasTodo: true, DeliveryPRHint: false})
	on := RenderSlimTaskHandoff(SlimTaskHandoff{HasTodo: true, DeliveryPRHint: true})
	if strings.Contains(off, "delivery_pr") {
		t.Fatal("hint off must render no delivery_pr")
	}
	if !strings.Contains(on, "delivery_pr") {
		t.Fatal("hint on must render delivery_pr")
	}
}

func TestDeliveryPRHintAllowed(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want bool
	}{
		{"", true}, // legacy brief defaults to execute
		{"execute", true},
		{"research", false},
		{"coordinate", false},
		{"review", false},
		{"verify", false},
		{"future-mode", false},
	} {
		if got := DeliveryPRHintAllowed(tc.mode); got != tc.want {
			t.Errorf("DeliveryPRHintAllowed(%q) = %v, want %v", tc.mode, got, tc.want)
		}
	}
}
