package agy

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// scriptedTerminal shows what its CLI prints after each slash command.
type scriptedTerminal struct {
	lateTerminal
	prints map[string]string
	typed  []string
	out    string
}

func (s *scriptedTerminal) Prompt(_ context.Context, _, cmd string) error {
	s.typed = append(s.typed, cmd)
	s.out += s.prints[cmd]
	return nil
}

func (s *scriptedTerminal) Read(ctx context.Context, pane, source string, lines int) (string, error) {
	box, err := s.lateTerminal.Read(ctx, pane, source, lines)
	return s.out + box, err
}

// runOrder is what a switch records and announces, in order, "error" last when it fails.
func runOrder(t *testing.T, term *scriptedTerminal, req SwitchRequest, f SwitchFacts) []string {
	t.Helper()
	f.Screen, _ = term.Read(t.Context(), "p", "visible", 60)
	plan, err := PlanSwitch(req, f)
	if err != nil {
		t.Fatal(err)
	}
	names := map[SwitchChangeKind]string{SwitchChangeNote: "note", SwitchChangeMode: "mode", SwitchChangeNotify: "notify"}
	var order []string
	for change, err := range RunSwitch(t.Context(), term, "p", plan, time.Nanosecond) {
		if err != nil {
			order = append(order, "error")
			continue
		}
		order = append(order, names[change.Kind])
	}
	return order
}

// The sessions are announced after everything a switch recorded, so a list read then shows it: once after the
// permission mode, also when the mode fails, and after a model whose effort then failed.
func TestRunSwitchAnnouncesWhatItRecorded(t *testing.T) {
	const model, effort = "/model example-model", "/effort high"
	modelSet, effortSet := "> /model\n  ⎿  Model set to Example Model\n", "> /effort\n  ⎿  Effort set to high\n"
	cycle := func() lateTerminal { return lateTerminal{cycle: modeCycle()} }
	for name, tc := range map[string]struct {
		term scriptedTerminal
		req  SwitchRequest
		want []string
	}{
		"only the mode":              {scriptedTerminal{lateTerminal: cycle()}, SwitchRequest{Mode: proto.ModePlan}, []string{"mode", "notify"}},
		"a mode the CLI lacks":       {scriptedTerminal{lateTerminal: lateTerminal{cycle: []string{">"}}}, SwitchRequest{Mode: proto.ModePlan}, []string{"notify", "error"}},
		"only the model":             {scriptedTerminal{lateTerminal: cycle(), prints: map[string]string{model: modelSet}}, SwitchRequest{Model: "example-model"}, []string{"note", "notify"}},
		"model, effort and mode":     {scriptedTerminal{lateTerminal: cycle(), prints: map[string]string{model: modelSet, effort: effortSet}}, SwitchRequest{Model: "example-model", Effort: "high", Mode: proto.ModePlan}, []string{"note", "note", "mode", "notify"}},
		"an effort after the model":  {scriptedTerminal{lateTerminal: cycle(), prints: map[string]string{model: modelSet}}, SwitchRequest{Model: "example-model", Effort: "high"}, []string{"note", "notify", "error"}},
		"a model the CLI never took": {scriptedTerminal{lateTerminal: cycle()}, SwitchRequest{Model: "example-model", Mode: proto.ModePlan}, []string{"error"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := runOrder(t, &tc.term, tc.req, SwitchFacts{}); !slices.Equal(got, tc.want) {
				t.Fatalf("order = %v, want %v", got, tc.want)
			}
		})
	}
}

// The model a switch departs from is the companion's row before the transcript's last reply, as the list shows it.
func TestPlanSwitchDepartsFromTheRuntimeModel(t *testing.T) {
	for _, tc := range []struct {
		f    SwitchFacts
		want string
	}{
		{SwitchFacts{RuntimeModel: "row-model", HasRuntimeModel: true, TranscriptModel: "reply-model"}, "row-model"},
		{SwitchFacts{HasRuntimeModel: true, TranscriptModel: "reply-model"}, "reply-model"},
		{SwitchFacts{TranscriptModel: "reply-model"}, "reply-model"},
	} {
		plan, err := PlanSwitch(SwitchRequest{Model: "example-model"}, tc.f)
		if err != nil || plan.FromModel != tc.want {
			t.Errorf("from %q, error %v; want %q", plan.FromModel, err, tc.want)
		}
	}
}

func TestPrepareSwitchRefusesModesInBypass(t *testing.T) {
	for _, tc := range []struct {
		raw, mode, kind string
	}{
		{`{"permission_mode":"plan"}`, proto.ModeDefault, ""},
		{`{"permission_mode":"plan"}`, proto.ModeBypass, SwitchRejectModesUnsupported},
		{`{"permission_mode":"auto"}`, proto.ModeDefault, SwitchRejectModesUnsupported},
		{`{"permission_mode":"plan","model":"bad model"}`, proto.ModeBypass, SwitchRejectModesUnsupported},
		{`{"model":"example-model"}`, proto.ModeBypass, ""},
	} {
		_, err := PrepareSwitch(json.RawMessage(tc.raw), tc.mode)
		var rejected *SwitchRejection
		if kind := ""; errors.As(err, &rejected) {
			kind = rejected.Kind
			if kind != tc.kind {
				t.Errorf("%s in %s: %s, want %q", tc.raw, tc.mode, kind, tc.kind)
			}
		} else if err != nil || tc.kind != "" {
			t.Errorf("%s in %s: error %v, want %q", tc.raw, tc.mode, err, tc.kind)
		}
	}
}

// An effort variant is resolved by the first catalog that lists any model: the launcher's own, its runtime's, then the
// default runtime's.
func TestRuntimeModelEffortUsesTheFirstCatalog(t *testing.T) {
	source := func(ids ...string) CatalogSource {
		s := CatalogSource{OK: true}
		for _, id := range ids {
			s.Models = append(s.Models, proto.AgentModel{ID: id})
		}
		return s
	}
	own, other := source("example-low", "example-high"), source("other-high")
	for name, rows := range map[string]CatalogRows{
		"launcher":        {Launcher: own, NamedRuntime: other, DefaultRuntime: other},
		"named runtime":   {Launcher: source(), NamedRuntime: own, DefaultRuntime: other},
		"default runtime": {DefaultRuntime: own},
	} {
		if model, effort := RuntimeModelEffort(rows, "example", "high"); model != "example-high" || strings.TrimSpace(effort) != "" {
			t.Errorf("%s: %q with effort %q", name, model, effort)
		}
	}
	if model, effort := RuntimeModelEffort(CatalogRows{Launcher: other, NamedRuntime: own}, "example", "high"); model != "example" || effort != "high" {
		t.Errorf("a later catalog was asked: %q with effort %q", model, effort)
	}
}
