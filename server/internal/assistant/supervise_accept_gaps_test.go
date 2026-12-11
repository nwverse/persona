//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func acceptanceGapTask(t *testing.T, reply string) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f, todo := guardedReviewTask(t, reply)
	// The inventory preview and transcript are independent fake inputs. The guard
	// reads the authoritative latest answer before falling back to its preview.
	f.setItems(proto.Item{Role: "assistant", Kind: proto.KindText, Text: reply, TS: time.Now()})
	return s, f, todo
}

func gapReport(field, value string) string {
	return "The analysis is ready.\n\n### Persona 工作报告\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- " + field + ": " + value + "\n\n---" // i18n-ignore: real report headings
}

func TestAcceptanceGapsRefuseBareAccepted(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		checks      []ReviewCheck
	}{
		{"report Missing", gapReport("Missing", "Production validation"), metChecks()},
		{"report Waiting only", gapReport("Waiting", "Platform approval for the launch gate"), metChecks()},
		{"report legacy missing", gapReport("还缺", "Production validation"), metChecks()}, // i18n-ignore: legacy field label
		{"unmet check", "The analysis is ready.", []ReviewCheck{{Criterion: "Production validation", Met: false, Evidence: "Not run"}}},
		{"pending Chinese verification", "The analysis is ready.", []ReviewCheck{{Criterion: "Production validation", Met: true, Evidence: "待验证"}}}, // i18n-ignore: agent evidence
		{"missing Chinese screenshots", "The analysis is ready.", []ReviewCheck{{Criterion: "Production validation", Met: true, Evidence: "仍缺截图"}}}, // i18n-ignore: agent evidence
		{"explicit evidence gap", "The analysis is ready.", []ReviewCheck{{Criterion: "Production validation", Met: true, Evidence: "Production verification is still missing"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, tc.reply)
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
			before := len(todoNow(s, todo.ID).Supervision.Reviews)
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
				"verdict": reviewAccepted, "note": "All work is finished", "checks": tc.checks,
			}))
			if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") {
				t.Fatalf("bare acceptance must refuse an explicit gap: %v", err)
			}
			current := todoNow(s, todo.ID)
			if current.DoneAt != nil || len(current.Supervision.Reviews) != before {
				t.Fatalf("refusal mutated task: %+v", current.Supervision)
			}
		})
	}
}

func TestAcceptanceGapsDispositions(t *testing.T) {
	for _, disposition := range []string{"linked follow-up", "no follow-up", "unrelated decision", "invalid follow-up", "unrelated scope"} {
		t.Run(disposition, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, gapReport("Missing", "Production validation"))
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
			fields := map[string]any{"verdict": reviewAccepted, "checks": metChecks(), "note": "The report is complete"}
			switch disposition {
			case "linked follow-up", "invalid follow-up", "unrelated scope":
				parent := todo.ID
				if disposition == "invalid follow-up" {
					parent = ""
				}
				next := createRequestAndPiece(t, s, "conv1", "Production validation", "", parent, nil)
				fields["deferred_scope"], fields["follow_up_todo_id"] = "Production validation", next.ID
				if disposition == "unrelated scope" {
					fields["deferred_scope"] = "Documentation polish"
				}
			case "no follow-up":
				fields["note"] = "No follow-up: Production validation. The experiment was retired by decision."
			case "unrelated decision":
				fields["note"] = "No follow-up: Documentation polish. It has no value."
			}
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, fields))
			refuse := disposition == "unrelated decision" || disposition == "invalid follow-up" || disposition == "unrelated scope"
			if (err != nil) != refuse {
				t.Fatalf("disposition=%s err=%v", disposition, err)
			}
			current := todoNow(s, todo.ID)
			if (current.DoneAt == nil) != refuse {
				t.Fatalf("wrong completion: %+v", current.Supervision)
			}
			if !refuse && disposition == "no follow-up" && triageLatestReview(current.Supervision).Note != fields["note"] {
				t.Fatal("decision not persisted")
			}
		})
	}
}

func TestAcceptanceGapsReadFullClippedReport(t *testing.T) {
	// ARK review on b9122559: task attribution must not drop a paged turn whose
	// final report is clipped (FullSize). The guard still has to re-fetch the
	// whole item via session.item, or a Missing line past the preview limit lets
	// a bare acceptance close outstanding work.
	s, f, todo := acceptanceGapTask(t, "The available work is complete.")
	setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
	gap := "Long report production sign-off"
	full := gapReport("Missing", gap)
	// The page preview is truncated before the Missing field, so the preview
	// alone yields no closeout gap; only the re-fetched full item does.
	preview := "The analysis is ready.\n\n### Persona 工作报告\n\n- Status: done\n- Miss"
	const itemID = "clipped-final"
	f.setItems(
		proto.Item{Role: "user", Kind: proto.KindText, Text: todo.Notes, TS: time.Now()},
		proto.Item{ID: itemID, Role: "assistant", Kind: proto.KindText, Text: preview, FullSize: len(full), TS: time.Now()},
	)
	f.answerNode("session.item", func(_ string, params json.RawMessage) (any, error) {
		var q struct {
			ItemID string `json:"item_id"`
		}
		_ = json.Unmarshal(params, &q)
		if q.ItemID != itemID {
			return nil, nil
		}
		return proto.Item{ID: itemID, Role: "assistant", Kind: proto.KindText, Text: full}, nil
	})
	before := len(todoNow(s, todo.ID).Supervision.Reviews)
	_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted, "note": "Verified result", "checks": metChecks(),
	}))
	if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") {
		t.Fatalf("a Missing line only in the re-fetched full report must gate acceptance: %v", err)
	}
	if cur := todoNow(s, todo.ID); cur.DoneAt != nil || len(cur.Supervision.Reviews) != before {
		t.Fatal("refusal mutated task or audit")
	}
}

func TestAcceptanceGapsIgnoreTurnsFromOtherRequests(t *testing.T) {
	// ARK review on b522b7a: the closeout read must apply the same task
	// attribution as reportedTaskPR. A latest turn answering an unrelated ask
	// (or a spawned side exchange) must not block this task's acceptance, while
	// a turn carrying this task's own prompt still gates it.
	cases := []struct {
		name    string
		ask     func(notes string) string
		wantGap bool
	}{
		{"unrelated request", func(string) string { return "Help me refactor the billing parser in another repo" }, false},
		{"this task request", func(notes string) string { return notes }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := acceptanceGapTask(t, "The available work is complete.")
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
			gap := "Platform release sign-off"
			f.setItems(
				proto.Item{Role: "user", Kind: proto.KindText, Text: tc.ask(todo.Notes), TS: time.Now()},
				proto.Item{Role: "assistant", Kind: proto.KindText, Text: gapReport("Missing", gap), TS: time.Now()},
			)
			before := len(todoNow(s, todo.ID).Supervision.Reviews)
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
				"verdict": reviewAccepted, "note": "Verified result", "checks": metChecks(),
			}))
			current := todoNow(s, todo.ID)
			if tc.wantGap {
				if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") {
					t.Fatalf("this task's own Missing report must still gate acceptance: %v", err)
				}
				if current.DoneAt != nil || len(current.Supervision.Reviews) != before {
					t.Fatal("refusal mutated task or audit")
				}
			} else {
				if err != nil {
					t.Fatalf("an unrelated turn's Missing report blocked acceptance: %v", err)
				}
				if current.DoneAt == nil {
					t.Fatal("acceptance did not close despite the gap belonging to another request")
				}
			}
		})
	}
}

func TestAcceptanceGapsARKGenericPendingAndJoins(t *testing.T) {
	// ARK review on 536e6b8: plain "<noun> pending" / "still pending" evidence and
	// negation joined through and/while must also gate at the real task_review entry.
	for _, tc := range []struct {
		name, evidence string
		gap            bool
	}{
		{"generic noun pending", "deployment pending", true},
		{"still pending with be verb", "checks are still pending", true},
		{"negation and-join", "Nothing failed and verification is pending", true},
		{"negation while-join", "No blockers while CI pending", true},
		{"directly negated pending", "It is not pending", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, "The available work is complete.")
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
			checks := metChecks()
			checks[0].Evidence = tc.evidence
			before := len(todoNow(s, todo.ID).Supervision.Reviews)
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
				"verdict": reviewAccepted, "note": "All work is finished", "checks": checks,
			}))
			current := todoNow(s, todo.ID)
			if tc.gap {
				if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") {
					t.Fatalf("gap evidence was accepted: %v", err)
				}
				if current.DoneAt != nil || len(current.Supervision.Reviews) != before {
					t.Fatal("refusal mutated task or audit")
				}
			} else if err != nil || current.DoneAt == nil {
				t.Fatalf("negated pending should accept and close: err=%v done=%v", err, current.DoneAt != nil)
			}
		})
	}
}

func TestAcceptanceGapsARKNegationClauseAndCopulaLessCompletion(t *testing.T) {
	// ARK review on 69da60a: a leading negation must not exempt a later contrast
	// clause carrying a real gap, while copula-less pending-completion wording
	// must still be accepted.
	for _, tc := range []struct {
		name, evidence string
		gap            bool
	}{
		{"negation then but-gap", "Nothing failed but verification is pending", true},
		{"negation then however-gap", "No tests failed however CI pending", true},
		{"copula-less complete", "Pending checks complete", false},
		{"copula-less resolved", "Pending items resolved", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, "The available work is complete.")
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
			checks := metChecks()
			checks[0].Evidence = tc.evidence
			before := len(todoNow(s, todo.ID).Supervision.Reviews)
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
				"verdict": reviewAccepted, "note": "All work is finished", "checks": checks,
			}))
			current := todoNow(s, todo.ID)
			if tc.gap {
				if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") {
					t.Fatalf("contrast-clause gap was accepted: %v", err)
				}
				if current.DoneAt != nil || len(current.Supervision.Reviews) != before {
					t.Fatal("refusal mutated task or audit")
				}
			} else {
				if err != nil {
					t.Fatalf("copula-less completion refused: %v", err)
				}
				if current.DoneAt == nil {
					t.Fatal("completion evidence did not close the task")
				}
			}
		})
	}
}

func TestAcceptanceGapsWaitingLineDispositions(t *testing.T) {
	const waiting = "Platform approval for the launch gate"
	for _, disposition := range []string{"linked follow-up", "no follow-up"} {
		t.Run(disposition, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, gapReport("Waiting", waiting))
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
			fields := map[string]any{"verdict": reviewAccepted, "checks": metChecks(), "note": "The report is complete"}
			if disposition == "linked follow-up" {
				next := createRequestAndPiece(t, s, "conv1", waiting, "", todo.ID, nil)
				fields["deferred_scope"], fields["follow_up_todo_id"] = waiting, next.ID
			} else {
				fields["note"] = "No follow-up: " + waiting + ". Reason: The launch gate was cancelled."
			}
			if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, fields)); err != nil {
				t.Fatalf("valid %s disposition for a Waiting line refused: %v", disposition, err)
			}
			if todoNow(s, todo.ID).DoneAt == nil {
				t.Fatalf("%s disposition did not close the task", disposition)
			}
		})
	}
}

func TestAcceptanceGapsOnlyCurrentReport(t *testing.T) {
	for _, reply := range []string{
		gapReport("Missing", "none"),
		"```markdown\n" + gapReport("Missing", "Production validation") + "\n```",
		gapReport("Missing", "Production validation") + "\n\nThe later verification resolved it.",
		gapReport("Missing", "Production validation") + "\n\n" + gapReport("Verified", "Production validation passed"),
	} {
		t.Run(reply, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, reply)
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": metChecks()}))
			if err != nil {
				t.Fatalf("historical or settled report blocked: %v", err)
			}
		})
	}
}

func TestAcceptanceGapsPreserveUnmetCheckAudit(t *testing.T) {
	for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
		for _, disposition := range []string{"linked follow-up", "no follow-up"} {
			t.Run(policy+"/"+disposition, func(t *testing.T) {
				s, _, todo := acceptanceGapTask(t, "The available work is complete.")
				setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
				checks := metChecks()
				checks[0].Met, checks[0].Evidence = false, "Not run"
				fields := map[string]any{"verdict": reviewAccepted, "checks": checks, "note": "No follow-up: " + checks[0].Criterion + ". The experiment was retired."}
				if disposition == "linked follow-up" {
					next := createRequestAndPiece(t, s, "conv1", "Finish the remaining criterion", "", todo.ID, nil)
					fields["deferred_scope"], fields["follow_up_todo_id"] = checks[0].Criterion, next.ID
					fields["note"] = "Remaining criterion transferred to the linked task."
				}
				_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, fields))
				if err != nil {
					t.Fatal(err)
				}
				saved := triageLatestReview(todoNow(s, todo.ID).Supervision)
				if len(saved.Checks) != 2 || saved.Checks[0].Met {
					t.Fatalf("unmet audit lost: %+v", saved)
				}
			})
		}
	}
}

func TestAcceptanceGapsAllowOwnerDecision(t *testing.T) {
	s, _, todo := acceptanceGapTask(t, gapReport("Missing", "Production validation"))
	fields := map[string]any{
		"verdict": reviewNeedsUser, "why_owner": "only_owner_knows",
		"reason": "Should production validation continue?", "recommend": "Retire the experiment",
		"options": []DecisionOption{
			{Label: "Retire the experiment", LeadsTo: "Record that production validation will not be pursued"},
			{Label: "Continue validation", LeadsTo: "Keep the task open for validation"},
		},
		"cost_of_waiting": "The experiment remains unvalidated.",
	}
	if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, fields)); err != nil {
		t.Fatal(err)
	}
	if current := todoNow(s, todo.ID); current.DoneAt != nil || current.Supervision.State != reviewNeedsUser {
		t.Fatalf("decision lost: %+v", current.Supervision)
	}
}

func TestAcceptanceGapsLatestAnswerSupersedesPreview(t *testing.T) {
	s, f, todo := acceptanceGapTask(t, gapReport("Missing", "Production validation"))
	f.setItems(proto.Item{Role: "assistant", Kind: proto.KindText, Text: gapReport("Verified", "Production validation passed"), TS: time.Now()})
	if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": metChecks()})); err != nil {
		t.Fatalf("stale preview overrode current report: %v", err)
	}
}

func TestAcceptanceGapsCompletionWordingIsNotGap(t *testing.T) {
	for _, evidence := range []string{"待办已全部完成", "No pending work remains", "No CI pending", "No tests pending", "There is no verification pending", "All checks passed; no pending work remains"} { // i18n-ignore: agent evidence
		t.Run(evidence, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, "The available work is complete.")
			checks := metChecks()
			checks[0].Evidence = evidence
			if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": checks})); err != nil {
				t.Fatal(err)
			}
			if todoNow(s, todo.ID).DoneAt == nil {
				t.Fatal("completed work was not accepted")
			}
		})
	}
}

func TestAcceptanceGapsPendingStatesRejectMetCheck(t *testing.T) {
	for _, evidence := range []string{"pending", "not yet", "not yet done", "CI pending", "Local checks passed; CI pending", "Local checks passed. CI pending", "No pending work remains; CI pending"} {
		for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
			t.Run(policy+"/"+evidence, func(t *testing.T) {
				s, _, todo := acceptanceGapTask(t, "The available work is complete.")
				setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
				checks := metChecks()
				checks[0].Evidence = evidence
				before := len(todoNow(s, todo.ID).Supervision.Reviews)
				_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": checks, "note": "All work is finished"}))
				if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") {
					t.Fatalf("unfinished evidence was accepted: %q: %v", evidence, err)
				}
				cur := todoNow(s, todo.ID)
				if cur.DoneAt != nil || len(cur.Supervision.Reviews) != before {
					t.Fatal("refused acceptance mutated task or audit")
				}
			})
		}
	}
}

func TestAcceptanceGapsDeclineRequiresRationale(t *testing.T) {
	for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
		t.Run(policy, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, "The available work is complete.")
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
			checks := metChecks()
			checks[0].Met, checks[0].Evidence = false, "Not run"
			before := len(todoNow(s, todo.ID).Supervision.Reviews)
			for _, ending := range []string{"", ".", ".   ", ";   ", "; Reason:   "} {
				note := "No follow-up: " + checks[0].Criterion + ending
				_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": checks, "note": note}))
				if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") {
					t.Fatalf("reason-free decline accepted: %q: %v", note, err)
				}
				cur := todoNow(s, todo.ID)
				if cur.DoneAt != nil || len(cur.Supervision.Reviews) != before {
					t.Fatal("refused decline changed the task or audit")
				}
			}
			note := "No follow-up: " + checks[0].Criterion + ". Reason: The experiment was retired."
			if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": checks, "note": note})); err != nil {
				t.Fatal(err)
			}
			saved := triageLatestReview(todoNow(s, todo.ID).Supervision)
			if len(saved.Checks) != 2 || saved.Checks[0].Met || saved.Checks[0].Evidence != "Not run" {
				t.Fatalf("unmet audit changed: %+v", saved)
			}
		})
	}
}

// === Accept-landing guard integration tests (G1/G2/G3) ===
func setBriefGoal(t *testing.T, s *Service, todoID, goal string) {
	t.Helper()
	s.tbriefs.mu.Lock()
	defer s.tbriefs.mu.Unlock()
	tb := s.tbriefs.briefs[s.tbriefs.links[todoID].Brief]
	if tb == nil {
		t.Fatal("task has no brief")
	}
	tb.rec.Goal = goal
}

func landingBoolPtr(v bool) *bool { return &v }

// runLandingReview drives task_review for the guarded task and returns the error.
func runLandingReview(t *testing.T, s *Service, todoID string, fields map[string]any) error {
	t.Helper()
	_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todoID, fields))
	return err
}

func TestAcceptLandingGuardsIntegration(t *testing.T) {
	t.Run("off preserves acceptance", func(t *testing.T) {
		s, _, todo := acceptanceGapTask(t, "The analysis is ready.")
		setBriefGoal(t, s, todo.ID, "Get the fix merged upstream")
		if err := runLandingReview(t, s, todo.ID, map[string]any{"verdict": reviewAccepted, "note": "done", "checks": metChecks()}); err != nil {
			t.Fatalf("guards off must preserve historical acceptance: %v", err)
		}
	})
	for _, tc := range []struct {
		name, setting, note, goal, want, reply string
	}{
		{"G1 refuses without PR", "accept_goal_landing_check", "committed locally", "可合入上游", "goal landing not evidenced", "Implemented locally, committed."},
		{"G2 refuses local commit", "accept_unlanded_followup_required", "已在本地提交", "修复登录 bug 并提交代码", "unlanded delivery needs a follow-up", "Done. " + gapReport("Artifact", "commit a1b2c3d")},
		{"G3 refuses chat handoff", "handoff_requires_structure", "PR、Issue、CI 由主对话收口", "", "cross-conversation handoff is only a chat statement", "The work is done."},
	} {
		t.Run(tc.name+"-refuse", func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, tc.reply)
			setSettings(t, s, func(v *Settings) {
				switch tc.setting {
				case "accept_goal_landing_check":
					v.AcceptGoalLandingCheck = landingBoolPtr(true)
				case "accept_unlanded_followup_required":
					v.AcceptUnlandedFollowupRequired = landingBoolPtr(true)
				case "handoff_requires_structure":
					v.HandoffRequiresStructure = landingBoolPtr(true)
				}
			})
			if tc.goal != "" {
				setBriefGoal(t, s, todo.ID, tc.goal)
			}
			err := runLandingReview(t, s, todo.ID, map[string]any{"verdict": reviewAccepted, "note": tc.note, "checks": metChecks()})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q refusal, got %v", tc.want, err)
			}
			if todoNow(s, todo.ID).DoneAt != nil {
				t.Fatal("refusal must not close the task")
			}
		})
	}
	for _, tc := range []struct {
		name, setting, note, goal, scope string
	}{
		{"G1 follow-up passes", "accept_goal_landing_check", "local work done", "可合入上游", "Push branch and open PR"},
		{"G2 follow-up passes", "accept_unlanded_followup_required", "local commit", "修复登录 bug", "Push and open PR"},
		{"G3 follow-up passes", "handoff_requires_structure", "PR 由主对话收口", "", "Close PR and CI in main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply := "The work is done."
			if tc.setting == "accept_unlanded_followup_required" {
				reply = "Done. " + gapReport("Artifact", "commit a1b2c3d")
			}
			s, _, todo := acceptanceGapTask(t, reply)
			setSettings(t, s, func(v *Settings) {
				switch tc.setting {
				case "accept_goal_landing_check":
					v.AcceptGoalLandingCheck = landingBoolPtr(true)
				case "accept_unlanded_followup_required":
					v.AcceptUnlandedFollowupRequired = landingBoolPtr(true)
				case "handoff_requires_structure":
					v.HandoffRequiresStructure = landingBoolPtr(true)
				}
			})
			if tc.goal != "" {
				setBriefGoal(t, s, todo.ID, tc.goal)
			}
			next := createRequestAndPiece(t, s, "conv1", tc.scope, "", todo.ID, nil)
			if err := runLandingReview(t, s, todo.ID, map[string]any{
				"verdict": reviewAccepted, "note": tc.note, "checks": metChecks(),
				"deferred_scope": tc.scope, "follow_up_todo_id": next.ID,
			}); err != nil {
				t.Fatalf("linked follow-up must pass: %v", err)
			}
		})
	}
}
