//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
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

func TestAcceptanceGapEvidenceBoundaries(t *testing.T) {
	for _, tc := range []struct {
		text string
		gap  bool
	}{
		{"待验证", true}, {"仍缺截图", true}, {"本地通过；仍缺截图", true}, {"现场效果待验证", true}, // i18n-ignore: agent evidence
		{"待办已全部完成", false}, // i18n-ignore: completed work is not a gap
		{"pending", true}, {"not yet", true}, {"not yet done", true}, {"CI pending", true},
		{"Local checks passed. CI pending", true}, {"No pending work remains", false}, {"No CI pending", false},
		{"All checks passed; no pending work remains", false}, {"No tests pending", false}, {"There is no verification pending", false},
		{"No pending work remains; CI pending", true},
		{"Not run", true}, {"Missing: live check", true}, {"Tests not yet run", true},
		{"Local checks passed; pending verification on device", true}, {"未验证线上效果", true}, // i18n-ignore: agent evidence
		{"The hypothesis does not hold", false}, {"The experiment was inconclusive", false},
		{"Verified the missing-field regression", false}, {"No missing evidence", false},
		// A leading negation covers only its own clause; a contrasting clause after
		// "but"/"however" can still carry an explicit gap (ARK review on 69da60a).
		{"Nothing failed but verification is pending", true},
		{"No blockers yet but CI pending", true},
		{"No tests failed however CI pending", true},
		// Copula-less completions are still completions, not pending gaps.
		{"Pending checks complete", false}, {"Pending items resolved", false}, {"Pending tests finished", false},
		// ARK review on 536e6b8: any explicit "<noun> pending" / "still pending",
		// not only the ci/checks/verification nouns.
		{"deployment pending", true}, {"screenshots pending", true},
		{"CI is still pending", true}, {"checks are still pending", true}, {"The build is still pending", true},
		// ...but negated or completed pending wording stays safe.
		{"No deployment pending", false}, {"Nothing is pending", false}, {"All reviews are complete", false},
		// Mid-sentence direct negation of the pending tail must not be generic gaps.
		{"It is not pending", false}, {"Deployment is not still pending", false},
		// The negation scope hole also applies to and/yet/while joins (ARK on 536e6b8).
		{"Nothing failed and verification is pending", true},
		{"Nothing failed while verification is pending", true},
		{"No blockers, yet CI pending", true},
		// "not yet" must keep matching after teaching the splitter about "yet".
		{"Tests are not yet complete", true}, {"not yet done", true},
		// Splitting on and/while must not turn a completed second clause into a gap.
		{"No errors and all checks pass", false},
		{"Nothing failed and deployment is complete", false},
		{"No blockers while the release is live", false},
	} {
		if got := acceptanceEvidenceHasGap(tc.text); got != tc.gap {
			t.Errorf("%q: gap=%v want %v", tc.text, got, tc.gap)
		}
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
func TestReviewHasLandingEvidence(t *testing.T) {
	checks := []ReviewCheck{{Criterion: "c", Met: true}}
	if reviewHasLandingEvidence(Todo{}, "", nil, checks) {
		t.Fatal("empty delivery must have no landing evidence")
	}
	if !reviewHasLandingEvidence(Todo{PRURL: "https://github.com/o/r/pull/7"}, "", nil, checks) {
		t.Fatal("task PRURL must count")
	}
	if !reviewHasLandingEvidence(Todo{}, "https://github.com/o/r/pull/8", nil, checks) {
		t.Fatal("review link PR must count")
	}
	withArtifact := []ReviewCheck{{Criterion: "c", Met: true, Artifacts: []assistantwire.CriterionArtifact{{
		Kind: assistantwire.CriterionArtifactKindPr, URL: "https://github.com/o/r/pull/9",
	}}}}
	if !reviewHasLandingEvidence(Todo{}, "", nil, withArtifact) {
		t.Fatal("pr criterion artifact must count")
	}
	deployArtifact := []ReviewCheck{{Criterion: "c", Met: true, Artifacts: []assistantwire.CriterionArtifact{{
		Kind: assistantwire.CriterionArtifactKindDeploy, Build: "b-1",
	}}}}
	if !reviewHasLandingEvidence(Todo{}, "", nil, deployArtifact) {
		t.Fatal("deploy criterion artifact must count")
	}
}

func TestCloseoutWeakArtifact(t *testing.T) {
	report := gapReport("Artifact", "commit abc1234")
	if weak, phrase := closeoutWeakArtifact(report); !weak {
		t.Fatalf("commit artifact must be weak, phrase=%q", phrase)
	}
	prReport := "The PR is merged.\n\n### Persona 工作报告\n\n- Status: done\n- Merged: yes\n- Deployed: n/a\n- Artifact: pr https://github.com/o/r/pull/1\n\n---" // i18n-ignore: fixture report
	if weak, _ := closeoutWeakArtifact(prReport); weak {
		t.Fatal("merged PR artifact must not be weak")
	}
}

// setBriefGoal mutates the task's existing committed brief in place, the same
// way scope/goal edits reach it in tests (putTaskBrief cannot relink a todo
// that already has a brief).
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

func TestAcceptLandingGuardsOffByDefault(t *testing.T) {
	s, _, todo := acceptanceGapTask(t, "The analysis is ready.")
	// No setSettings: all pointers nil => guards off.
	setBriefGoal(t, s, todo.ID, "Get the fix merged upstream")
	_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted, "note": "done", "checks": metChecks(),
	}))
	if err != nil {
		t.Fatalf("guards off must preserve historical acceptance: %v", err)
	}
}

func TestAcceptGoalLandingGuardRefusesWithoutPR(t *testing.T) {
	s, _, todo := acceptanceGapTask(t, "Implemented locally, committed on the feature branch.")
	setSettings(t, s, func(v *Settings) { v.AcceptGoalLandingCheck = landingBoolPtr(true) })
	setBriefGoal(t, s, todo.ID, "可合入上游")
	_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted, "note": "committed locally", "checks": metChecks(),
	}))
	if err == nil || !strings.Contains(err.Error(), "goal landing not evidenced") {
		t.Fatalf("G1 must refuse goal-demands-merge without PR: %v", err)
	}
	if todoNow(s, todo.ID).DoneAt != nil {
		t.Fatal("refusal must not close the task")
	}
}

func TestAcceptGoalLandingGuardPassesWithFollowUp(t *testing.T) {
	s, _, todo := acceptanceGapTask(t, "Implemented locally.")
	setSettings(t, s, func(v *Settings) { v.AcceptGoalLandingCheck = landingBoolPtr(true) })
	setBriefGoal(t, s, todo.ID, "可合入上游")
	next := createRequestAndPiece(t, s, "conv1", "Push branch and open PR", "", todo.ID, nil)
	_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted, "note": "local work done", "checks": metChecks(),
		"deferred_scope": "Push branch and open PR", "follow_up_todo_id": next.ID,
	}))
	if err != nil {
		t.Fatalf("G1 must pass with linked follow-up: %v", err)
	}
}

func TestAcceptUnlandedFollowupGuardRefusesLocalCommit(t *testing.T) {
	reply := "Done. " + gapReport("Artifact", "commit a1b2c3d on feature branch")
	s, _, todo := acceptanceGapTask(t, reply)
	setSettings(t, s, func(v *Settings) { v.AcceptUnlandedFollowupRequired = landingBoolPtr(true) })
	setBriefGoal(t, s, todo.ID, "修复登录 bug 并提交代码")
	_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted, "note": "已在本地提交", "checks": metChecks(),
	}))
	if err == nil || !strings.Contains(err.Error(), "unlanded delivery needs a follow-up") {
		t.Fatalf("G2 must refuse local-only delivery without follow-up: %v", err)
	}
}

func TestAcceptUnlandedFollowupGuardPassesWithFollowUp(t *testing.T) {
	reply := "Done. " + gapReport("Artifact", "commit a1b2c3d on feature branch")
	s, _, todo := acceptanceGapTask(t, reply)
	setSettings(t, s, func(v *Settings) { v.AcceptUnlandedFollowupRequired = landingBoolPtr(true) })
	setBriefGoal(t, s, todo.ID, "修复登录 bug")
	next := createRequestAndPiece(t, s, "conv1", "Push and open PR", "", todo.ID, nil)
	_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted, "note": "local commit", "checks": metChecks(),
		"deferred_scope": "Push and open PR", "follow_up_todo_id": next.ID,
	}))
	if err != nil {
		t.Fatalf("G2 must pass with linked follow-up: %v", err)
	}
}

func TestAcceptStructuredHandoffGuard(t *testing.T) {
	t.Run("off keeps chat handoff accepted", func(t *testing.T) {
		s, _, todo := acceptanceGapTask(t, "The work is done.")
		_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted, "note": "PR、Issue、CI 由主对话收口", "checks": metChecks(),
		}))
		if err != nil {
			t.Fatalf("G3 off must preserve behavior: %v", err)
		}
	})
	t.Run("on refuses chat-only handoff", func(t *testing.T) {
		s, _, todo := acceptanceGapTask(t, "The work is done.")
		setSettings(t, s, func(v *Settings) { v.HandoffRequiresStructure = landingBoolPtr(true) })
		_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted, "note": "PR、Issue、CI 由主对话收口", "checks": metChecks(),
		}))
		if err == nil || !strings.Contains(err.Error(), "cross-conversation handoff is only a chat statement") {
			t.Fatalf("G3 must refuse chat-only handoff: %v", err)
		}
		if todoNow(s, todo.ID).DoneAt != nil {
			t.Fatal("refusal must not close the task")
		}
	})
	t.Run("on passes with linked follow-up", func(t *testing.T) {
		s, _, todo := acceptanceGapTask(t, "The work is done.")
		setSettings(t, s, func(v *Settings) { v.HandoffRequiresStructure = landingBoolPtr(true) })
		next := createRequestAndPiece(t, s, "conv1", "Close PR and CI in main", "", todo.ID, nil)
		_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted, "note": "PR 由主对话收口", "checks": metChecks(),
			"deferred_scope": "Close PR and CI in main", "follow_up_todo_id": next.ID,
		}))
		if err != nil {
			t.Fatalf("G3 must pass with structured follow-up: %v", err)
		}
	})
}
