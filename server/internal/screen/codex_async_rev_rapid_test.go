package screen

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func renderAsyncPane(
	prefixLines []string,
	questionLines []string,
	fixedChoices [][]string,
	editorLines []string,
	cursorIdx int,
	footer string,
) string {
	var out []string
	out = append(out, prefixLines...)
	out = append(out, "• Queued follow-up inputs", "")
	for _, ql := range questionLines {
		out = append(out, "  "+ql)
	}
	out = append(out, "")
	for i, lines := range fixedChoices {
		prefix := "    "
		if i == cursorIdx {
			prefix = "  › "
		}
		out = append(out, fmt.Sprintf("%s%d. %s", prefix, i+1, lines[0]))
		for _, cont := range lines[1:] {
			out = append(out, "       "+cont)
		}
	}
	editorNum := len(fixedChoices) + 1
	editorPrefix := "    "
	if cursorIdx == len(fixedChoices) {
		editorPrefix = "  › "
	}
	out = append(out, fmt.Sprintf("%s%d. %s", editorPrefix, editorNum, editorLines[0]))
	for _, cont := range editorLines[1:] {
		out = append(out, "       "+cont)
	}
	out = append(out, "", "  "+footer)
	return strings.Join(out, "\n") + "\n"
}

func wrapTokens(tokens []string, perLine []int) []string {
	var lines []string
	i := 0
	for _, take := range perLine {
		if i >= len(tokens) {
			break
		}
		end := min(len(tokens), i+take)
		lines = append(lines, strings.Join(tokens[i:end], " "))
		i = end
	}
	if i < len(tokens) {
		lines = append(lines, strings.Join(tokens[i:], " "))
	}
	return lines
}

var asyncFooters = []string{
	"enter submit   ⌃] skip   ⇧→ main prompt",
	"enter submit   ^] skip   shift+→ main prompt",
	"enter submit   ⌃] skip   shift+→ main prompt",
	"enter submit   ^] skip   ⇧→ main prompt",
	"enter submit   ^] skip\n  shift+→ main prompt",
	"enter submit   ⌃] skip   ⇧→\n  main prompt",
}

func drawWord(t *rapid.T, label string) string {
	return rapid.StringMatching(`[A-Za-z][A-Za-z0-9_-]{1,8}`).Draw(t, label)
}

func drawTokenList(t *rapid.T, label string, minLen, maxLen int) []string {
	n := rapid.IntRange(minLen, maxLen).Draw(t, label+"_n")
	out := make([]string, n)
	for i := range n {
		out[i] = drawWord(t, fmt.Sprintf("%s_%d", label, i))
	}
	return out
}

func drawWrapPlan(t *rapid.T, label string, totalTokens, maxLines int) []int {
	lines := rapid.IntRange(1, min(maxLines, totalTokens)).Draw(t, label+"_lines")
	if lines == 1 {
		return []int{totalTokens}
	}
	plan := make([]int, 0, lines)
	rem := totalTokens
	for l := 0; l < lines-1; l++ {
		maxTake := rem - (lines - 1 - l)
		take := rapid.IntRange(1, maxTake).Draw(t, fmt.Sprintf("%s_take_%d", label, l))
		plan = append(plan, take)
		rem -= take
	}
	plan = append(plan, rem)
	return plan
}

// TestRapidCodexAsyncPaneDraftStableRevision exercises the async-pane revision
// invariant across randomized transcript prefixes/clocks, wrapping widths,
// option counts, cursor moves, footer variants, and local inline editor text:
//  1. Redrawing the same question and fixed choices with different transcript
//     clocks/prefixes, line wraps, cursor positions, wrapped footers, or inline
//     editor drafts keeps Dialog.Rev identical while preserving the live editor
//     label/detail and keeping Enter out of its keys.
//  2. Changing the question text, a fixed choice, or the fixed option count
//     produces a distinct Dialog.Rev (no silent collision across distinct prompts).
func TestRapidCodexAsyncPaneDraftStableRevision(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		qTokens := drawTokenList(t, "q", 2, 6)
		qTokens[len(qTokens)-1] += "?"

		// 1 to 7 fixed choices + 1 inline editor row => 2 to 8 numbered options (single-digit 1..9).
		fixedCount := rapid.IntRange(1, 7).Draw(t, "fixedCount")
		choiceTokens := make([][]string, fixedCount)
		for i := range fixedCount {
			choiceTokens[i] = drawTokenList(t, fmt.Sprintf("choice_%d", i), 1, 4)
		}

		// Draw two independent redraws of the exact same async question.
		drawVariant := func(tag string) (string, string, string) {
			clockSec := rapid.IntRange(1, 999).Draw(t, tag+"_clock")
			extraPrefix := rapid.IntRange(0, 3).Draw(t, tag+"_prefix")
			prefix := make([]string, 0, extraPrefix+2)
			for i := range extraPrefix {
				prefix = append(prefix, "  transcript line "+drawWord(t, fmt.Sprintf("%s_pre_%d", tag, i)))
			}
			prefix = append(prefix,
				fmt.Sprintf("• Waiting for background terminal (%ds • esc to interrupt)", clockSec),
				"  └ sleep 40 ;",
			)
			qWrap := wrapTokens(qTokens, drawWrapPlan(t, tag+"_qwrap", len(qTokens), 3))
			cWraps := make([][]string, fixedCount)
			for i := range fixedCount {
				cWraps[i] = wrapTokens(choiceTokens[i], drawWrapPlan(t, fmt.Sprintf("%s_cwrap_%d", tag, i), len(choiceTokens[i]), 3))
			}
			editorLineCount := rapid.IntRange(1, 3).Draw(t, tag+"_edlines")
			var editorLines []string
			if editorLineCount == 1 && rapid.Bool().Draw(t, tag+"_empty_editor") {
				editorLines = []string{"Other"}
			} else {
				editorLines = make([]string, editorLineCount)
				for i := range editorLineCount {
					editorLines[i] = strings.Join(drawTokenList(t, fmt.Sprintf("%s_ed_%d", tag, i), 1, 3), " ")
				}
			}
			cursor := rapid.IntRange(0, fixedCount).Draw(t, tag+"_cursor")
			footer := rapid.SampledFrom(asyncFooters).Draw(t, tag+"_footer")
			pane := renderAsyncPane(prefix, qWrap, cWraps, editorLines, cursor, footer)
			wantEditorLabel := editorLines[0]
			wantEditorDetail := joinWrapped(editorLines[1:])
			return pane, wantEditorLabel, wantEditorDetail
		}

		paneA, labelA, detailA := drawVariant("a")
		paneB, labelB, detailB := drawVariant("b")

		dA := ParseDialog(paneA)
		dB := ParseDialog(paneB)
		if dA == nil || dB == nil {
			t.Fatalf("async pane did not parse: dA=%+v dB=%+v\npaneA:\n%s\npaneB:\n%s", dA, dB, paneA, paneB)
		}
		if dA.Rev == "" || dA.Rev != dB.Rev {
			t.Fatalf("draft/redraw changed async pane Rev: %q vs %q\npaneA:\n%s\npaneB:\n%s", dA.Rev, dB.Rev, paneA, paneB)
		}
		if dA.Detail != "" || dB.Detail != "" {
			t.Fatalf("async pane leaked Detail: dA=%q dB=%q", dA.Detail, dB.Detail)
		}
		wantQ := strings.Join(qTokens, " ")
		if dA.Question != wantQ || dB.Question != wantQ {
			t.Fatalf("question mismatch: got %q and %q, want %q", dA.Question, dB.Question, wantQ)
		}

		// Live editor label, detail, kind, and keys stay intact so node draft detection still works.
		editorKey := fmt.Sprintf("%d", fixedCount+1)
		for tag, tc := range map[string]struct {
			d      *Dialog
			label  string
			detail string
		}{
			"a": {dA, labelA, detailA},
			"b": {dB, labelB, detailB},
		} {
			ed := tc.d.Option(editorKey)
			if ed == nil {
				t.Fatalf("%s: missing editor option %s in %+v", tag, editorKey, tc.d.Options)
			}
			if ed.Label != tc.label || ed.Detail != tc.detail {
				t.Fatalf("%s: editor = (%q, %q), want (%q, %q)", tag, ed.Label, ed.Detail, tc.label, tc.detail)
			}
			if ed.Kind == KindTypeSomething || slices.Contains(ed.Keys, "enter") {
				t.Fatalf("%s: editor mutated kind/keys: %+v", tag, ed)
			}
		}

		// Distinct prompt mutations must produce a different Rev.
		mutKind := rapid.IntRange(0, 2).Draw(t, "mutKind")
		mutQ := slices.Clone(qTokens)
		mutChoices := make([][]string, len(choiceTokens))
		for i := range choiceTokens {
			mutChoices[i] = slices.Clone(choiceTokens[i])
		}
		switch mutKind {
		case 0: // change question wording
			mutQ = append(mutQ, drawWord(t, "mut_q")+"?")
		case 1: // change one fixed choice
			idx := rapid.IntRange(0, fixedCount-1).Draw(t, "mut_idx")
			mutChoices[idx] = append(mutChoices[idx], drawWord(t, "mut_choice"))
		case 2: // add or remove a fixed choice
			if fixedCount < 7 {
				mutChoices = append(mutChoices, drawTokenList(t, "mut_extra_choice", 1, 3))
			} else {
				mutChoices = mutChoices[:fixedCount-1]
			}
		}
		mutChoiceLines := make([][]string, len(mutChoices))
		for i := range mutChoices {
			mutChoiceLines[i] = []string{strings.Join(mutChoices[i], " ")}
		}
		paneMut := renderAsyncPane(
			[]string{"• Waiting for background terminal (19s • esc to interrupt)"},
			[]string{strings.Join(mutQ, " ")},
			mutChoiceLines,
			[]string{"Other"},
			0,
			asyncFooters[0],
		)
		dMut := ParseDialog(paneMut)
		if dMut == nil {
			t.Fatalf("mutated async pane did not parse:\n%s", paneMut)
		}
		if dMut.Rev == dA.Rev {
			t.Fatalf("distinct async pane collided on Rev %q\npaneA:\n%s\npaneMut:\n%s", dA.Rev, paneA, paneMut)
		}
	})
}

// TestCodexAsyncPaneEditorWrappingAndOptionBoundariesRegression pins concrete
// boundary regressions for the async-pane draft-stable revision rule:
//   - a wrapped local draft spanning multiple lines (including "Type something"
//     or "Chat about this" typed into the Other editor) keeps the same Rev as
//     the empty "Other" editor;
//   - a wrapped question and wrapped fixed option keep the same Rev across
//     transcript clock redraws;
//   - an option-count change (1 fixed option vs 2 fixed options) and a
//     single-choice text change always produce distinct revisions;
//   - a fixed choice whose label is "Other" does not collapse with the editor.
func TestCodexAsyncPaneEditorWrappingAndOptionBoundariesRegression(t *testing.T) {
	baseEmpty := renderAsyncPane(
		[]string{"• Waiting for background terminal (19s • esc to interrupt)", "  └ sleep 40 ;"},
		[]string{"Which color should palette.go", "use for Accent?"},
		[][]string{{"Red"}, {"Deep", "blue"}},
		[]string{"Other"},
		0,
		asyncFooters[0],
	)
	baseDialog := ParseDialog(baseEmpty)
	if baseDialog == nil {
		t.Fatal("base async pane did not parse")
	}

	for _, tc := range []struct {
		name        string
		pane        string
		wantLabel   string
		wantDetail  string
		wantSameRev bool
	}{
		{
			name: "wrapped_multiline_local_draft",
			pane: renderAsyncPane(
				[]string{"• Waiting for background terminal (42s • esc to interrupt)", "  └ sleep 40 ;"},
				[]string{"Which color should", "palette.go use for Accent?"},
				[][]string{{"Red"}, {"Deep blue"}},
				[]string{"Prefer muted", "slate with high", "contrast"},
				2,
				asyncFooters[4],
			),
			wantLabel:   "Prefer muted",
			wantDetail:  "slate with high contrast",
			wantSameRev: true,
		},
		{
			name: "draft_named_type_something",
			pane: renderAsyncPane(
				[]string{"• Waiting for background terminal (20s • esc to interrupt)"},
				[]string{"Which color should palette.go use for Accent?"},
				[][]string{{"Red"}, {"Deep blue"}},
				[]string{"Type something"},
				2,
				asyncFooters[1],
			),
			wantLabel:   "Type something",
			wantDetail:  "",
			wantSameRev: true,
		},
		{
			name: "draft_named_chat_about_this",
			pane: renderAsyncPane(
				[]string{"• Waiting for background terminal (21s • esc to interrupt)"},
				[]string{"Which color should palette.go use for Accent?"},
				[][]string{{"Red"}, {"Deep blue"}},
				[]string{"Chat about this"},
				2,
				asyncFooters[2],
			),
			wantLabel:   "Chat about this",
			wantDetail:  "",
			wantSameRev: true,
		},
		{
			name: "different_fixed_choice_text",
			pane: renderAsyncPane(
				[]string{"• Waiting for background terminal (19s • esc to interrupt)"},
				[]string{"Which color should palette.go use for Accent?"},
				[][]string{{"Red"}, {"Deep green"}},
				[]string{"Other"},
				0,
				asyncFooters[0],
			),
			wantLabel:   "Other",
			wantDetail:  "",
			wantSameRev: false,
		},
		{
			name: "fewer_fixed_choices",
			pane: renderAsyncPane(
				[]string{"• Waiting for background terminal (19s • esc to interrupt)"},
				[]string{"Which color should palette.go use for Accent?"},
				[][]string{{"Red"}},
				[]string{"Other"},
				0,
				asyncFooters[0],
			),
			wantLabel:   "Other",
			wantDetail:  "",
			wantSameRev: false,
		},
		{
			name: "extra_fixed_choice_named_other",
			pane: renderAsyncPane(
				[]string{"• Waiting for background terminal (19s • esc to interrupt)"},
				[]string{"Which color should palette.go use for Accent?"},
				[][]string{{"Red"}, {"Deep blue"}, {"Other"}},
				[]string{"Other"},
				0,
				asyncFooters[0],
			),
			wantLabel:   "Other",
			wantDetail:  "",
			wantSameRev: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseDialog(tc.pane)
			if got == nil {
				t.Fatalf("pane did not parse:\n%s", tc.pane)
			}
			if (got.Rev == baseDialog.Rev) != tc.wantSameRev {
				t.Fatalf("Rev=%q base=%q wantSame=%v", got.Rev, baseDialog.Rev, tc.wantSameRev)
			}
			editor := got.Options[len(got.Options)-1]
			if editor.Label != tc.wantLabel || editor.Detail != tc.wantDetail {
				t.Fatalf("editor=(%q, %q), want (%q, %q)", editor.Label, editor.Detail, tc.wantLabel, tc.wantDetail)
			}
			if tc.wantSameRev && (editor.Kind == KindTypeSomething || slices.Contains(editor.Keys, "enter")) {
				t.Fatalf("async editor must not be rewritten as Claude free-text: %+v", editor)
			}
		})
	}
}
