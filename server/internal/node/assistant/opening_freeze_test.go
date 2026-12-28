package assistant

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

func genRole(t *rapid.T, label string) assistantwire.SupervisionRole {
	return rapid.SampledFrom([]assistantwire.SupervisionRole{
		assistantwire.SupervisionRoleNone,
		assistantwire.SupervisionRoleMain,
		assistantwire.SupervisionRoleLeader,
		assistantwire.SupervisionRoleSide,
		assistantwire.SupervisionRoleBackground,
	}).Draw(t, label)
}

func genOpeningInputs(t *rapid.T, prefix string) OpeningInputs {
	fixed := rapid.StringN(0, 64, 64).Draw(t, prefix+"_fixed")
	sup := rapid.StringN(0, 64, 64).Draw(t, prefix+"_sup")
	role := genRole(t, prefix+"_role")
	style := rapid.StringN(0, 48, 48).Draw(t, prefix+"_style")
	sys := rapid.StringN(0, 48, 48).Draw(t, prefix+"_sys")
	return NewOpeningInputs(fixed, sup, role, style, sys)
}

func roundTripOpeningRecord(t interface{ Fatalf(string, ...any) }, rec *OpeningRecord) *OpeningRecord {
	if rec == nil {
		return nil
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal OpeningRecord: %v", err)
	}
	var decoded OpeningRecord
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal OpeningRecord: %v", err)
	}
	return &decoded
}

// TestOpeningRecordRapidInvariants proves that for any sequence of hub prompt updates,
// device/connector changes, direction-note/tone-card edits, first supervision transitions,
// evictions, process restarts, and node restarts (JSON persistence + monotonic merge), a
// conversation's opening record never changes unless context compaction occurred.
func TestOpeningRecordRapidInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		isolated := rapid.Bool().Draw(t, "isolated")
		legacy := rapid.Bool().Draw(t, "legacy")

		var stored *OpeningRecord
		var frozenBaseline OpeningInputs
		var hasBaseline bool
		var pendingCompaction bool
		var expectedRev int64

		if !legacy {
			initial := genOpeningInputs(t, "init")
			eff, rec := CaptureOpening(isolated, initial)
			if isolated {
				if rec != nil || eff != (OpeningInputs{}) {
					t.Fatalf("isolated creation must yield empty inputs and nil record, got %+v %+v", eff, rec)
				}
			} else {
				if rec == nil || rec.Revision() != 1 || rec.NeedsRefresh() || !rec.Frozen() {
					t.Fatalf("creation must freeze revision=1, got %+v", rec)
				}
				if eff != initial {
					t.Fatalf("creation effective inputs %+v != initial %+v", eff, initial)
				}
				stored = rec
				frozenBaseline = initial
				hasBaseline = true
				expectedRev = 1
			}
		}

		steps := rapid.IntRange(1, 40).Draw(t, "steps")
		for i := 0; i < steps; i++ {
			op := rapid.SampledFrom([]string{
				"send_after_env_change",
				"evict_and_restart_process",
				"node_restart_json_roundtrip",
				"concurrent_merge_older_peer_nil",
				"concurrent_merge_stale_copy",
				"compact",
			}).Draw(t, "op")

			switch op {
			case "send_after_env_change", "evict_and_restart_process":
				cur := genOpeningInputs(t, "cur")
				eff, next, frozen := ResolveOpening(stored, isolated, cur)
				switch {
				case isolated:
					if eff != (OpeningInputs{}) || next != nil || frozen {
						t.Fatalf("isolated session leaked opening: eff=%+v next=%+v frozen=%v", eff, next, frozen)
					}
				case !hasBaseline && !pendingCompaction:
					// Legacy session before its first compaction runs on current inputs with nil record.
					if eff != cur || next != nil || frozen {
						t.Fatalf("pre-compaction legacy session must stay unrecorded: eff=%+v next=%+v frozen=%v", eff, next, frozen)
					}
				case pendingCompaction:
					// First send after compaction replaces the frozen record and bumps revision.
					expectedRev++
					if eff != cur || next == nil || !frozen || next.Revision() != expectedRev || next.NeedsRefresh() {
						t.Fatalf("post-compaction send failed to adopt current: rev=%d want=%d next=%+v", next.Revision(), expectedRev, next)
					}
					stored = next
					frozenBaseline = cur
					hasBaseline = true
					pendingCompaction = false
				default:
					// Non-compacted frozen conversation MUST return exact captured baseline byte-for-byte.
					if eff != frozenBaseline {
						t.Fatalf("frozen opening drifted without compaction: got=%+v want=%+v", eff, frozenBaseline)
					}
					if next == nil || !frozen || next.Revision() != expectedRev || next.NeedsRefresh() {
						t.Fatalf("frozen record metadata drifted: got=%+v wantRev=%d", next, expectedRev)
					}
					stored = next
				}

			case "node_restart_json_roundtrip":
				// Simulate state.put -> Postgres -> state.load across a node restart or hub upgrade.
				stored = roundTripOpeningRecord(t, stored)
				if isolated && stored != nil {
					t.Fatalf("isolated session must remain nil across restart")
				}
				if hasBaseline && !pendingCompaction {
					if !stored.Frozen() || stored.Inputs() != frozenBaseline || stored.Revision() != expectedRev {
						t.Fatalf("node restart altered frozen record: got=%+v want=%+v rev=%d", stored.Inputs(), frozenBaseline, expectedRev)
					}
				}

			case "concurrent_merge_older_peer_nil":
				// An older node omitting opening_freeze must never erase a stored record.
				merged := MergeOpening(stored, nil)
				if !merged.Equal(stored) {
					t.Fatalf("older peer nil overwrote stored record: got=%+v want=%+v", merged, stored)
				}
				stored = merged

			case "concurrent_merge_stale_copy":
				// Merging a stale copy (same rev without needsRefresh, or lower rev) must not regress revision or clear needsRefresh.
				if stored != nil {
					stale := &OpeningRecord{
						version:           OpeningRecordVersion,
						revision:          stored.Revision(),
						fixedInstructions: "stale-copy",
						needsRefresh:      false,
					}
					if stored.Revision() > 1 && rapid.Bool().Draw(t, "lower_rev") {
						stale.revision = stored.Revision() - 1
					}
					if stale.revision < stored.Revision() {
						if merged := MergeOpening(stored, stale); !merged.Equal(stored) {
							t.Fatalf("lower-revision copy overwrote stored record")
						}
					} else if stored.NeedsRefresh() {
						if merged := MergeOpening(stored, stale); !merged.NeedsRefresh() {
							t.Fatalf("non-refresh copy cleared pending compaction refresh")
						}
					}
				}

			case "compact":
				stored = MarkOpeningCompacted(stored, isolated)
				if isolated {
					if stored != nil {
						t.Fatalf("isolated compaction must stay nil, got %+v", stored)
					}
				} else {
					pendingCompaction = true
					if stored == nil || !stored.NeedsRefresh() || stored.Revision() != expectedRev {
						t.Fatalf("compaction must mark needsRefresh at rev=%d, got %+v", expectedRev, stored)
					}
					if hasBaseline && stored.Inputs() != frozenBaseline {
						t.Fatalf("compaction mutated stored bytes before post-compaction adoption")
					}
				}
			}
		}
	})
}

func TestWriteAssistantInstructionFilesConstantSharedStub(t *testing.T) {
	dir := t.TempDir()
	// Pre-create a user-owned rule file and a legacy Persona-generated rule file (with its marker).
	for _, tc := range []struct {
		sub    string
		header string
	}{
		{".claude/rules", assistantInstructionRuleMarker},
		{".agents/rules", AntigravityInstructionHeader + assistantInstructionRuleMarker},
	} {
		ruleDir := filepath.Join(dir, tc.sub)
		if err := os.MkdirAll(ruleDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ruleDir, "persona-assistant-000002.md"), []byte(tc.header+"stale persona rule\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ruleDir, "user-custom.md"), []byte("user rule\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	v1 := "# Prompt v1\nDevices: laptop-a\nConnector: off\n"
	if err := WriteAssistantInstructionFiles(dir, v1, v1+"(non-claude)\n"); err != nil {
		t.Fatal(err)
	}
	v2 := "# Prompt v2\nDevices: laptop-b, phone-c\nConnector: on\n"
	if err := WriteAssistantInstructionFiles(dir, v2, v2+"(non-claude)\n"); err != nil {
		t.Fatal(err)
	}

	for _, shared := range []string{"CLAUDE.md", "AGENTS.md"} {
		got, err := os.ReadFile(filepath.Join(dir, shared))
		if err != nil {
			t.Fatalf("read %s: %v", shared, err)
		}
		if string(got) != SharedAssistantStub {
			t.Fatalf("%s = %q, want constant SharedAssistantStub %q", shared, string(got), SharedAssistantStub)
		}
	}

	// Legacy Persona-generated rule files must be removed while user-owned rule files stay intact.
	for _, sub := range []string{".claude/rules", ".agents/rules"} {
		if _, err := os.Stat(filepath.Join(dir, sub, "persona-assistant-000002.md")); !os.IsNotExist(err) {
			t.Fatalf("expected legacy Persona rule under %s to be removed, err=%v", sub, err)
		}
		got, err := os.ReadFile(filepath.Join(dir, sub, "user-custom.md"))
		if err != nil || string(got) != "user rule\n" {
			t.Fatalf("user rule under %s altered: got=%q err=%v", sub, string(got), err)
		}
	}

	gotClaude, ok := ReadPreparedInstructions(dir, false)
	if !ok || gotClaude != v2 {
		t.Fatalf("prepared claude = %q (%v), want %q", gotClaude, ok, v2)
	}
	gotAgents, ok := ReadPreparedInstructions(dir, true)
	if !ok || gotAgents != v2+"(non-claude)\n" {
		t.Fatalf("prepared agents = %q (%v), want %q", gotAgents, ok, v2+"(non-claude)\n")
	}
}

func TestAppendSystemPromptArgsThresholds(t *testing.T) {
	dir := t.TempDir()
	seq := 0
	writeFile := func(body string) (string, error) {
		seq++
		p := filepath.Join(dir, "prompt-"+strings.Repeat("x", seq)+".md")
		return p, os.WriteFile(p, []byte(body), 0o600)
	}

	short := "short prompt"
	args, err := AppendSystemPromptArgs(nil, "linux", short, false, writeFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 2 || args[0] != "--append-system-prompt" || args[1] != short {
		t.Fatalf("unix short args = %v, want inline", args)
	}

	// Isolated guests/visitors never receive owner system prompt args.
	isoArgs, err := AppendSystemPromptArgs(nil, "linux", short, true, writeFile)
	if err != nil || len(isoArgs) != 0 {
		t.Fatalf("isolated args = %v (%v), want empty", isoArgs, err)
	}

	large := strings.Repeat("A", UnixInlinePromptMax+1024)
	args, err = AppendSystemPromptArgs(nil, "linux", large, false, writeFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 2 || args[0] != "--append-system-prompt-file" {
		t.Fatalf("unix large args = %v, want --append-system-prompt-file", args)
	}
	got, err := os.ReadFile(args[1])
	if err != nil {
		t.Fatalf("read prompt file: %v", err)
	}
	if string(got) != large {
		t.Fatalf("prompt file bytes drifted: got %d want %d", len(got), len(large))
	}

	winMedium := strings.Repeat("B", 3000)
	argsWin, err := AppendSystemPromptArgs(nil, "windows", winMedium, false, writeFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(argsWin) != 2 || argsWin[0] != "--append-system-prompt-file" {
		t.Fatalf("windows medium args = %v, want --append-system-prompt-file", argsWin)
	}
}
