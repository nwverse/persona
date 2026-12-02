package assistant

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type timelineEvalDataset struct {
	Version     int                    `json:"version"`
	Description string                 `json:"description"`
	Thresholds  timelineEvalThresholds `json:"thresholds"`
	Scenarios   []timelineEvalScenario `json:"scenarios"`
}

type timelineEvalThresholds struct {
	DecisionPrecisionMin   float64 `json:"decision_precision_min"`
	DecisionRecallMin      float64 `json:"decision_recall_min"`
	ConclusionPrecisionMin float64 `json:"conclusion_precision_min"`
	ConclusionRecallMin    float64 `json:"conclusion_recall_min"`
	NoiseFPRMax            float64 `json:"noise_fpr_max"`
	DensityMin             float64 `json:"density_min"`
	DensityMax             float64 `json:"density_max"`
	ValidJSONRateMin       float64 `json:"valid_json_rate_min"`
}

type timelineEvalScenario struct {
	ID    string             `json:"id"`
	Title string             `json:"title"`
	Turns []timelineEvalTurn `json:"turns"`
}

type timelineEvalTurn struct {
	ID        string   `json:"id"`
	Lang      string   `json:"lang"`
	Ask       string   `json:"ask"`
	Answer    string   `json:"answer"`
	Card      string   `json:"card,omitempty"`
	Expected  []string `json:"expected"`
	NoiseTrap string   `json:"noise_trap,omitempty"`
	Note      string   `json:"note,omitempty"`
}

type timelineEvalPrediction struct {
	Marks     []string
	ValidJSON bool
}

type timelineEvalClassMetrics struct {
	TP, FP, FN int
	Precision  float64
	Recall     float64
}

type timelineEvalReport struct {
	TotalTurns    int
	MarkedTurns   int
	Density       float64
	NoiseTraps    int
	NoiseFP       int
	NoiseFPR      float64
	ValidJSON     int
	ValidJSONRate float64
	Decision      timelineEvalClassMetrics
	Conclusion    timelineEvalClassMetrics
}

func loadTimelineEvalDataset(t *testing.T) timelineEvalDataset {
	t.Helper()
	path := filepath.Join("..", "..", "..", "spec", "fixtures", "timeline-importance", "eval-cases.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read eval dataset: %v", err)
	}
	var ds timelineEvalDataset
	if err := json.Unmarshal(raw, &ds); err != nil {
		t.Fatalf("unmarshal eval dataset: %v", err)
	}
	return ds
}

func scoreTimelineImportanceEval(ds timelineEvalDataset, preds map[string]timelineEvalPrediction) timelineEvalReport {
	var rep timelineEvalReport
	scoreClass := func(m *timelineEvalClassMetrics, want, got bool) {
		switch {
		case want && got:
			m.TP++
		case !want && got:
			m.FP++
		case want && !got:
			m.FN++
		}
	}
	for _, sc := range ds.Scenarios {
		for _, turn := range sc.Turns {
			rep.TotalTurns++
			pred := preds[turn.ID]
			if pred.ValidJSON {
				rep.ValidJSON++
			}
			gotMarks := filterModelImportanceMarks(pred.Marks)
			if len(gotMarks) > 0 {
				rep.MarkedTurns++
			}
			wantDec := slices.Contains(turn.Expected, proto.MarkDecision)
			gotDec := slices.Contains(gotMarks, proto.MarkDecision)
			scoreClass(&rep.Decision, wantDec, gotDec)

			wantCon := slices.Contains(turn.Expected, proto.MarkConclusion)
			gotCon := slices.Contains(gotMarks, proto.MarkConclusion)
			scoreClass(&rep.Conclusion, wantCon, gotCon)

			if turn.NoiseTrap != "" && len(turn.Expected) == 0 {
				rep.NoiseTraps++
				if len(gotMarks) > 0 {
					rep.NoiseFP++
				}
			}
		}
	}
	finalize := func(m *timelineEvalClassMetrics) {
		if m.TP+m.FP > 0 {
			m.Precision = float64(m.TP) / float64(m.TP+m.FP)
		} else if m.FN == 0 {
			m.Precision = 1
		}
		if m.TP+m.FN > 0 {
			m.Recall = float64(m.TP) / float64(m.TP+m.FN)
		} else {
			m.Recall = 1
		}
	}
	finalize(&rep.Decision)
	finalize(&rep.Conclusion)
	if rep.TotalTurns > 0 {
		rep.Density = float64(rep.MarkedTurns) / float64(rep.TotalTurns)
		rep.ValidJSONRate = float64(rep.ValidJSON) / float64(rep.TotalTurns)
	}
	if rep.NoiseTraps > 0 {
		rep.NoiseFPR = float64(rep.NoiseFP) / float64(rep.NoiseTraps)
	}
	return rep
}

func checkTimelineEvalThresholds(rep timelineEvalReport, th timelineEvalThresholds) []string {
	var failures []string
	if rep.Decision.Precision < th.DecisionPrecisionMin {
		failures = append(failures, fmt.Sprintf("decision precision %.3f < %.3f", rep.Decision.Precision, th.DecisionPrecisionMin))
	}
	if rep.Decision.Recall < th.DecisionRecallMin {
		failures = append(failures, fmt.Sprintf("decision recall %.3f < %.3f", rep.Decision.Recall, th.DecisionRecallMin))
	}
	if rep.Conclusion.Precision < th.ConclusionPrecisionMin {
		failures = append(failures, fmt.Sprintf("conclusion precision %.3f < %.3f", rep.Conclusion.Precision, th.ConclusionPrecisionMin))
	}
	if rep.Conclusion.Recall < th.ConclusionRecallMin {
		failures = append(failures, fmt.Sprintf("conclusion recall %.3f < %.3f", rep.Conclusion.Recall, th.ConclusionRecallMin))
	}
	if rep.NoiseFPR > th.NoiseFPRMax {
		failures = append(failures, fmt.Sprintf("noise FPR %.3f > %.3f (%d/%d)", rep.NoiseFPR, th.NoiseFPRMax, rep.NoiseFP, rep.NoiseTraps))
	}
	if rep.Density < th.DensityMin || rep.Density > th.DensityMax {
		failures = append(failures, fmt.Sprintf("density %.3f outside [%.3f, %.3f]", rep.Density, th.DensityMin, th.DensityMax))
	}
	if rep.ValidJSONRate < th.ValidJSONRateMin {
		failures = append(failures, fmt.Sprintf("valid JSON rate %.3f < %.3f", rep.ValidJSONRate, th.ValidJSONRateMin))
	}
	return failures
}

func scenarioToTurnMaterials(sc timelineEvalScenario) []timelineTurnMaterial {
	out := make([]timelineTurnMaterial, 0, len(sc.Turns))
	for i, turn := range sc.Turns {
		ask := clipHeadTailRunes(turn.Ask, timelineAskHeadRunes, timelineAskTailRunes)
		ans := clipHeadTailRunes(turn.Answer, timelineAnswerHeadRunes, timelineAnswerTailRunes)
		card := clipRunes(turn.Card, timelineCardMaxRunes)
		out = append(out, timelineTurnMaterial{
			item:   proto.UserInputItemID(turn.ID),
			seq:    i*2 + 1,
			ask:    ask,
			answer: ans,
			card:   card,
			hash:   timelineTurnContentHash(ask, ans, card),
		})
	}
	return out
}

func TestTimelineImportanceEvalDatasetIntegrityAndContextClipping(t *testing.T) {
	ds := loadTimelineEvalDataset(t)
	if len(ds.Scenarios) != 6 {
		t.Fatalf("scenario count = %d, want 6", len(ds.Scenarios))
	}
	seen := map[string]bool{}
	total := 0
	traps := map[string]int{}
	hasLongTailDecision := false
	hasDualHit := false
	for _, sc := range ds.Scenarios {
		mats := scenarioToTurnMaterials(sc)
		for i, turn := range sc.Turns {
			total++
			if seen[turn.ID] {
				t.Fatalf("duplicate turn id %q", turn.ID)
			}
			seen[turn.ID] = true
			if strings.TrimSpace(turn.Ask) == "" || strings.TrimSpace(turn.Answer) == "" {
				t.Fatalf("turn %s has empty ask or answer", turn.ID)
			}
			for _, m := range turn.Expected {
				if m != proto.MarkDecision && m != proto.MarkConclusion {
					t.Fatalf("turn %s has invalid expected mark %q", turn.ID, m)
				}
			}
			if turn.NoiseTrap != "" {
				traps[turn.NoiseTrap]++
				if len(turn.Expected) > 0 {
					t.Fatalf("noise trap turn %s must expect empty marks, got %v", turn.ID, turn.Expected)
				}
			}
			if len(turn.Expected) == 2 {
				hasDualHit = true
			}
			// Verify 5,000+ char long-input turn keeps its tail decision after head/tail clipping.
			if utf8.RuneCountInString(turn.Ask) >= 4000 && slices.Contains(turn.Expected, proto.MarkDecision) {
				hasLongTailDecision = true
				if !strings.Contains(mats[i].ask, "cap hotel spend at $600") {
					t.Fatalf("clipHeadTailRunes dropped tail decision in %s: %q", turn.ID, mats[i].ask)
				}
			}
			prev := buildTimelinePrevSummary(mats, i, nil)
			prevLen := 0
			for _, p := range prev {
				prevLen += utf8.RuneCountInString(p)
			}
			if prevLen > timelinePrevMaxRunes+10 {
				t.Fatalf("turn %s prev summary exceeded budget: %d runes", turn.ID, prevLen)
			}
		}
	}
	if total != 140 {
		t.Fatalf("total turns = %d, want 140", total)
	}
	for _, requiredTrap := range []string{"go_ahead", "lookup", "edit", "error", "interrupted", "permission", "polite_offer", "prompt_injection"} {
		if traps[requiredTrap] == 0 {
			t.Fatalf("missing required adversarial trap category %q", requiredTrap)
		}
	}
	if !hasLongTailDecision {
		t.Fatal("dataset must include a 4,000+ char turn with a decision at the tail")
	}
	if !hasDualHit {
		t.Fatal("dataset must include a dual [decision, conclusion] turn")
	}

	// Ground truth itself must satisfy density and threshold constraints.
	perfect := make(map[string]timelineEvalPrediction, total)
	for _, sc := range ds.Scenarios {
		for _, turn := range sc.Turns {
			perfect[turn.ID] = timelineEvalPrediction{Marks: turn.Expected, ValidJSON: true}
		}
	}
	rep := scoreTimelineImportanceEval(ds, perfect)
	if fails := checkTimelineEvalThresholds(rep, ds.Thresholds); len(fails) > 0 {
		t.Fatalf("ground truth failed thresholds: %v (report=%+v)", fails, rep)
	}
}

func TestTimelineImportanceEvalScorerAndPipelineRoundTrip(t *testing.T) {
	ds := loadTimelineEvalDataset(t)
	ctx := t.Context()

	// 1. Verify scorer catches precision, noise-FPR, density, and invalid-JSON regressions.
	allDecision := make(map[string]timelineEvalPrediction, 140)
	for _, sc := range ds.Scenarios {
		for _, turn := range sc.Turns {
			allDecision[turn.ID] = timelineEvalPrediction{Marks: []string{proto.MarkDecision}, ValidJSON: true}
		}
	}
	badRep := scoreTimelineImportanceEval(ds, allDecision)
	badFails := checkTimelineEvalThresholds(badRep, ds.Thresholds)
	if len(badFails) < 4 {
		t.Fatalf("expected all-decision predictions to fail precision, recall, noise FPR, and density; got %v", badFails)
	}

	// 2. End-to-end deterministic round-trip through both single-turn and 8-turn batched judges.
	expectedByID := map[string][]string{}
	expectedByAsk := map[string][]string{}
	for _, sc := range ds.Scenarios {
		for _, turn := range sc.Turns {
			expectedByID[turn.ID] = turn.Expected
			expectedByAsk[clipHeadTailRunes(turn.Ask, timelineAskHeadRunes, timelineAskTailRunes)] = turn.Expected
		}
	}

	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, &highlightRichStore{memHistoryStore: newMemHistoryStore()})
	s.timelineImportanceChat = &stubTimelineChatModel{
		fn: func(_ int, req ai.Request) (ai.Reply, error) {
			if !req.DisableThinking || !req.BoundOutput {
				return ai.Reply{}, fmt.Errorf("missing DisableThinking/BoundOutput")
			}
			body := req.Messages[0].Content
			if strings.Contains(body, `"turns":[`) {
				var in timelineBatchInput
				if err := json.Unmarshal([]byte(body), &in); err != nil {
					return ai.Reply{}, err
				}
				var out timelineBatchOutput
				for _, item := range in.Turns {
					out.Results = append(out.Results, timelineBatchItemOutput{
						Turn:  item.Turn,
						Marks: expectedByID[string(item.Turn)],
					})
				}
				raw, _ := json.Marshal(out)
				return ai.Reply{Text: string(raw)}, nil
			}
			var in timelineSingleInput
			if err := json.Unmarshal([]byte(body), &in); err != nil {
				return ai.Reply{}, err
			}
			raw, _ := json.Marshal(timelineSingleOutput{Marks: expectedByAsk[in.Ask]})
			return ai.Reply{Text: string(raw)}, nil
		},
	}

	singlePreds := map[string]timelineEvalPrediction{}
	batchPreds := map[string]timelineEvalPrediction{}
	for _, sc := range ds.Scenarios {
		mats := scenarioToTurnMaterials(sc)
		cached := map[proto.UserInputItemID]db.TimelineTurnJudgment{}
		for i, mat := range mats {
			marks, _, err := s.judgeTimelineTurnSingle(ctx, mat, buildTimelinePrevSummary(mats, i, cached))
			if err != nil {
				t.Fatalf("single judge %s: %v", mat.item, err)
			}
			singlePreds[string(mat.item)] = timelineEvalPrediction{Marks: marks, ValidJSON: true}
		}
		idxs := make([]int, len(mats))
		for i := range mats {
			idxs[i] = i
		}
		for off := 0; off < len(idxs); off += timelineImportanceBatchSize {
			end := min(off+timelineImportanceBatchSize, len(idxs))
			rows, err := s.judgeTimelineTurnsBatch(ctx, wireids.MachineID("eval"), wireids.SessionID(sc.ID), "h-eval", "mock", mats, idxs[off:end], cached)
			if err != nil {
				t.Fatalf("batch judge %s[%d:%d]: %v", sc.ID, off, end, err)
			}
			for _, r := range rows {
				cached[r.ItemID] = r
				batchPreds[string(r.ItemID)] = timelineEvalPrediction{Marks: r.Marks, ValidJSON: true}
			}
		}
	}

	if fails := checkTimelineEvalThresholds(scoreTimelineImportanceEval(ds, singlePreds), ds.Thresholds); len(fails) > 0 {
		t.Fatalf("single pipeline eval failed: %v", fails)
	}
	if fails := checkTimelineEvalThresholds(scoreTimelineImportanceEval(ds, batchPreds), ds.Thresholds); len(fails) > 0 {
		t.Fatalf("batch pipeline eval failed: %v", fails)
	}
}
