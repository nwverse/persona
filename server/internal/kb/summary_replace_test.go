package kb

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const previousSummaryTestFile = ".summary.prev.md"

// fullSummary is a multi-section project page of about 4 KB; word marks its text for searches.
func fullSummary(word string) string {
	var b strings.Builder
	b.WriteString("# Atlas\n")
	for _, section := range []string{"Goal", "Status", "Decisions", "Risks", "Next steps"} {
		b.WriteString("\n## " + section + "\n" + strings.Repeat("- "+word+" keeps the current state of this section.\n", 16))
	}
	return strings.TrimSpace(b.String()) + "\n"
}

// summaryEdit sends fields as the JSON kb_update and HTTP PUT decode.
func summaryEdit(t *testing.T, e *Engine, kind, id string, fields map[string]any) error {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	var u UserUpdate
	if err := json.Unmarshal(raw, &u); err != nil {
		t.Fatal(err)
	}
	_, err = e.ApplyUser(kind, id, u)
	return err
}

func summaryEditOK(t *testing.T, e *Engine, kind, id string, fields map[string]any) {
	t.Helper()
	if err := summaryEdit(t, e, kind, id, fields); err != nil {
		t.Fatal(err)
	}
}

// summaryEntity makes a project or chat whose summary.md the pipeline wrote.
func summaryEntity(t *testing.T, e *Engine, kind, summary string) {
	t.Helper()
	var err error
	if kind == KindProject {
		err = e.Store.PutProject(&Project{Slug: "atlas", Name: "Atlas", Status: "active"})
	} else {
		err = e.Store.PutChat(&Chat{ID: "atlas", Name: "Atlas"})
	}
	if err != nil {
		t.Fatal(err)
	}
	if summary != "" {
		if err := e.Store.PutSummary(kind, "atlas", summary); err != nil {
			t.Fatal(err)
		}
	}
}

func previousSummary(t *testing.T, e *Engine, kind string) string {
	t.Helper()
	raw, err := os.ReadFile(e.Store.Path(kind, "atlas", previousSummaryTestFile))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(raw)
}

func TestManualSummaryDrasticShrinkNeedsConfirmation(t *testing.T) {
	full := fullSummary("Foundation")
	for _, kind := range []string{KindProject, KindChat} {
		for name, op := range map[string]string{"unkeyed": "", "keyed": "turn-1"} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				e := editEngine(t)
				summaryEntity(t, e, kind, full)
				meta, err := os.ReadFile(e.Store.Path(kind, "atlas", "meta.json"))
				if err != nil {
					t.Fatal(err)
				}
				edit := map[string]any{"summary": "Fixed the login bug this turn."}
				if kind == KindProject {
					edit["log"] = "Fixed the login bug."
				}
				if op != "" {
					edit["op_id"] = op
				}
				err = summaryEdit(t, e, kind, "atlas", edit)
				if err == nil {
					t.Fatal("a one-line recap replaced the whole summary")
				}
				// Only a project has a log to send progress to.
				if !strings.Contains(err.Error(), "confirm_shrink=true") || strings.Contains(err.Error(), "log") != (kind == KindProject) {
					t.Fatalf("the error does not name the ways out %s have: %q", kind, err)
				}
				// A refused edit is not half applied: no lock, no log line, no snapshot.
				after, err := os.ReadFile(e.Store.Path(kind, "atlas", "meta.json"))
				if err != nil {
					t.Fatal(err)
				}
				if string(after) != string(meta) || e.Store.Summary(kind, "atlas") != full ||
					fileExists(e.Store.Path(kind, "atlas", "log.md")) || previousSummary(t, e, kind) != "" {
					t.Fatalf("the refused edit changed the entry:\n%s", after)
				}
				// The same operation goes through once confirmed.
				edit["confirm_shrink"] = true
				summaryEditOK(t, e, kind, "atlas", edit)
				if got := e.Store.Summary(kind, "atlas"); got != "Fixed the login bug this turn.\n" {
					t.Fatalf("confirmed summary = %q", got)
				}
				if previousSummary(t, e, kind) != full {
					t.Fatal("the confirmed replacement did not keep the version before it")
				}
			})
		}
	}
}

func TestManualSummaryShrinkThresholds(t *testing.T) {
	full := fullSummary("Foundation")
	sections := "## Goal\nShip.\n\n## Status\n"
	for _, tc := range []struct {
		name, old, next string
		refused         bool
	}{
		{"first write", "", "Short.", false},
		{"small page", strings.Repeat("a", 900), "Short.", false},
		{"ordinary edit", full, strings.Replace(full, "## Risks", "## Open risks", 1), false},
		{"a third that keeps sections", full, sections + strings.Repeat("s", len(full)/3), false},
		{"a third that drops every section", full, strings.Repeat("s", len(full)/3), true},
		{"more than half without sections", full, strings.Repeat("s", len(full)*2/3), false},
		{"under a quarter with sections", full, sections + strings.Repeat("s", len(full)/10), true},
		{"unstructured page cut to a third", strings.Repeat("a", 3000), strings.Repeat("b", 1000), false},
		{"blank", full, " \n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := editEngine(t)
			summaryEntity(t, e, KindProject, tc.old)
			if err := summaryEdit(t, e, KindProject, "atlas", map[string]any{"summary": tc.next}); (err != nil) != tc.refused {
				t.Fatalf("refused = %v, want %v: %v", err != nil, tc.refused, err)
			}
		})
	}
}

// The size cap used to be checked after the metadata was written, which locked a summary that was never saved.
func TestOversizedSummaryIsRefusedBeforeLocking(t *testing.T) {
	e := editEngine(t)
	summaryEntity(t, e, KindProject, "Current state.")
	if err := summaryEdit(t, e, KindProject, "atlas", map[string]any{"summary": strings.Repeat("a", SummaryMaxBytes+1), "log": "Long day"}); err == nil {
		t.Fatal("an oversized summary was accepted")
	}
	if p := mustProject(t, e, "atlas"); len(p.LockedFields) != 0 || fileExists(e.Store.Path(KindProject, "atlas", "log.md")) {
		t.Fatalf("the refused write locked %v or logged", p.LockedFields)
	}
}

func TestManualSummaryKeepsOnePreviousVersion(t *testing.T) {
	for name, op := range map[string]string{"unkeyed": "", "keyed": "edit-"} {
		t.Run(name, func(t *testing.T) {
			e := editEngine(t)
			first, second, third := fullSummary("Firstborn"), fullSummary("Secondary"), fullSummary("Thirdhand")
			summaryEntity(t, e, KindProject, "")
			n := 0
			edit := func(text string) {
				t.Helper()
				n++
				fields := map[string]any{"summary": text}
				if op != "" {
					fields["op_id"] = op + string(rune('a'+n))
				}
				summaryEditOK(t, e, KindProject, "atlas", fields)
			}
			edit(first)
			if got := previousSummary(t, e, KindProject); got != "" {
				t.Fatalf("a first write kept %q", got)
			}
			edit(second)
			if previousSummary(t, e, KindProject) != first {
				t.Fatal("the replaced version was not kept")
			}
			edit(second) // nothing replaced: the copy must survive a repeated save
			if previousSummary(t, e, KindProject) != first {
				t.Fatal("saving the same text lost the previous version")
			}
			edit(third)
			if previousSummary(t, e, KindProject) != second {
				t.Fatal("the copy did not rotate")
			}
			entries, err := os.ReadDir(e.Store.Path(KindProject, "atlas"))
			if err != nil {
				t.Fatal(err)
			}
			kept := 0
			for _, entry := range entries {
				if strings.Contains(entry.Name(), "prev") {
					kept++
				}
			}
			if kept != 1 {
				t.Fatalf("%d previous versions on disk, want 1", kept)
			}
			// The pipeline's own rewrites neither rotate the copy nor use it.
			p := mustProject(t, e, "atlas")
			if p.LockedFields = nil; e.Store.putEntity(KindProject, "atlas", p, &p.Tagging, true) != nil {
				t.Fatal("unlock failed")
			}
			if err := e.Store.PutSummary(KindProject, "atlas", fullSummary("Automatic")); err != nil {
				t.Fatal(err)
			}
			if previousSummary(t, e, KindProject) != second {
				t.Fatal("an automatic rewrite rotated the copy")
			}
		})
	}
}

func TestPreviousSummaryStaysOutOfSearchAndReads(t *testing.T) {
	e := editEngine(t)
	summaryEntity(t, e, KindProject, fullSummary("Quokkas"))
	summaryEditOK(t, e, KindProject, "atlas", map[string]any{"summary": fullSummary("Wallabies")})
	if !strings.Contains(previousSummary(t, e, KindProject), "Quokkas") {
		t.Fatal("no previous version to look for")
	}
	rel := KindProject + "/atlas/" + previousSummaryTestFile
	if searchable(rel) || kbSearchAllowed(rel) {
		t.Fatal("the previous version is searchable")
	}
	for query, want := range map[string]bool{"Quokkas": false, "Wallabies": true} {
		out, _, _, _ := e.SearchCoverageText(query, "", true, 20, nil)
		if strings.Contains(out, query) != want || strings.Contains(out, previousSummaryTestFile) {
			t.Fatalf("search %s = %q", query, out)
		}
	}
	d, err := e.Get(KindProject, "atlas", 4000)
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(d); strings.Contains(string(raw), "Quokkas") || strings.Contains(string(raw), previousSummaryTestFile) {
		t.Fatalf("the entry shows its previous summary: %s", raw)
	}
}

func TestPreviousSummaryIsSealedLikeTheSummary(t *testing.T) {
	e := editEngine(t)
	codec := newTestAEADCodec(t, ScopePersonal)
	e.Store.SetBlobCodec(codec, nil)
	first := fullSummary("Confidential")
	summaryEntity(t, e, KindProject, first)
	summaryEditOK(t, e, KindProject, "atlas", map[string]any{"summary": fullSummary("Replacement")})
	raw := previousSummary(t, e, KindProject)
	if raw == "" || strings.Contains(raw, "Confidential") {
		t.Fatalf("the previous version is missing or in the clear: %.80q", raw)
	}
	// Copying the file over summary.md restores it, sealed or not.
	if err := os.WriteFile(e.Store.Path(KindProject, "atlas", "summary.md"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := e.Store.Summary(KindProject, "atlas"); got != first {
		t.Fatalf("restored summary = %.80q", got)
	}
}

// The copy may hold text worked out from the forgotten source, whoever wrote the page that replaced it.
func TestForgettingASourceRemovesThePreviousSummary(t *testing.T) {
	e := testEngine(t, nil)
	if err := e.Store.PutChat(&Chat{ID: "feed-chat", Source: "feed", Name: "Feed", Projects: []string{"atlas"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutProject(&Project{Slug: "atlas", Name: "Atlas", Status: "active", Chats: []string{"feed-chat"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutSummary(KindProject, "atlas", fullSummary("Foundation")); err != nil {
		t.Fatal(err)
	}
	mine := fullSummary("Handwritten")
	summaryEditOK(t, e, KindProject, "atlas", map[string]any{"summary": mine})
	if previousSummary(t, e, KindProject) == "" {
		t.Fatal("no previous version to forget")
	}
	if _, err := e.ForgetSource("feed"); err != nil {
		t.Fatal(err)
	}
	if previousSummary(t, e, KindProject) != "" || e.Store.Summary(KindProject, "atlas") != mine {
		t.Fatal("forgetting kept the previous version or removed the owner's own text")
	}
}

func TestSummaryPolicyAutoReturnsTheSummaryToTheRewrite(t *testing.T) {
	for name, op := range map[string]string{"unkeyed": "", "keyed": "resume"} {
		t.Run(name, func(t *testing.T) {
			e := testEngine(t, &scriptModel{replies: []string{`{"summary":"Rewritten from the timeline","one_line":"Line"}`}})
			dirtyProject(t, e, "atlas")
			summaryEditOK(t, e, KindProject, "atlas", map[string]any{"summary": "Recap", "goal": "Ship"})
			if e.RefreshProjects(t.Context(), 1) != 1 || e.Store.Summary(KindProject, "atlas") != "Recap\n" {
				t.Fatal("the lock did not hold")
			}
			resume := map[string]any{"summary_policy": "auto", "refresh": true}
			if op != "" {
				resume["op_id"] = op
			}
			summaryEditOK(t, e, KindProject, "atlas", resume)
			p := mustProject(t, e, "atlas")
			if slices.Contains(p.LockedFields, "summary") || !slices.Contains(p.LockedFields, "goal") || !p.Dirty {
				t.Fatalf("after auto: locked=%v dirty=%v", p.LockedFields, p.Dirty)
			}
			if e.RefreshProjects(t.Context(), 1) != 1 || !strings.Contains(e.Store.Summary(KindProject, "atlas"), "Rewritten from the timeline") {
				t.Fatalf("automatic rewriting did not resume: %q", e.Store.Summary(KindProject, "atlas"))
			}
			if p := mustProject(t, e, "atlas"); p.SummaryOrigin != OriginAgent {
				t.Fatalf("summary origin = %q", p.SummaryOrigin)
			}
		})
	}
}

func TestSummaryPolicyAutoEdges(t *testing.T) {
	t.Run("without refresh the rewrite is still due", func(t *testing.T) {
		e := testEngine(t, nil)
		summaryEntity(t, e, KindProject, "")
		summaryEditOK(t, e, KindProject, "atlas", map[string]any{"summary": "Mine"})
		summaryEditOK(t, e, KindProject, "atlas", map[string]any{"summary_policy": "auto"})
		if p := mustProject(t, e, "atlas"); len(p.LockedFields) != 0 || !p.Dirty || p.RefreshAsked {
			t.Fatalf("locked=%v dirty=%v refresh=%v", p.LockedFields, p.Dirty, p.RefreshAsked)
		}
	})
	t.Run("restoring text and resuming in one call", func(t *testing.T) {
		e := testEngine(t, nil)
		summaryEntity(t, e, KindProject, "")
		summaryEditOK(t, e, KindProject, "atlas", map[string]any{"summary": "Mine"})
		summaryEditOK(t, e, KindProject, "atlas", map[string]any{"summary": "Restored", "summary_policy": "auto"})
		if p := mustProject(t, e, "atlas"); len(p.LockedFields) != 0 || e.Store.Summary(KindProject, "atlas") != "Restored\n" {
			t.Fatalf("locked=%v", p.LockedFields)
		}
	})
	t.Run("off keeps the lock", func(t *testing.T) {
		e := testEngine(t, nil)
		summaryEntity(t, e, KindProject, "")
		summaryEditOK(t, e, KindProject, "atlas", map[string]any{"summary": "Mine", "summary_policy": "off"})
		if p := mustProject(t, e, "atlas"); !slices.Contains(p.LockedFields, "summary") {
			t.Fatal("off dropped the lock")
		}
	})
	t.Run("nothing locked asks for no rewrite", func(t *testing.T) {
		e := testEngine(t, nil)
		summaryEntity(t, e, KindProject, "")
		summaryEditOK(t, e, KindProject, "atlas", map[string]any{"summary_policy": "auto"})
		if mustProject(t, e, "atlas").Dirty {
			t.Fatal("auto on an unlocked summary asked for a model call")
		}
	})
	t.Run("an extension's hold is released too", func(t *testing.T) {
		e := testEngine(t, nil)
		summaryEntity(t, e, KindProject, "")
		if _, err := e.ApplyExtension(KindProject, "atlas", Update{Summary: "From the extension"}, ExtensionWrite{Extension: "example"}); err != nil {
			t.Fatal(err)
		}
		summaryEditOK(t, e, KindProject, "atlas", map[string]any{"summary_policy": "auto"})
		if p := mustProject(t, e, "atlas"); len(p.LockedFields) != 0 || len(p.Provenance) != 0 {
			t.Fatalf("locked=%v provenance=%v", p.LockedFields, p.Provenance)
		}
	})
	t.Run("a chat's summary", func(t *testing.T) {
		e := testEngine(t, nil)
		summaryEntity(t, e, KindChat, "")
		summaryEditOK(t, e, KindChat, "atlas", map[string]any{"summary": "Mine"})
		summaryEditOK(t, e, KindChat, "atlas", map[string]any{"summary_policy": "auto"})
		if c, _ := e.Store.Chat("atlas"); slices.Contains(c.LockedFields, "summary") {
			t.Fatal("the chat's summary stayed locked")
		}
	})
}

// An extension has no way to confirm, so its writes keep the version they replace instead of being refused.
func TestExtensionSummaryKeepsThePreviousVersion(t *testing.T) {
	e := testEngine(t, nil)
	full := fullSummary("Foundation")
	summaryEntity(t, e, KindProject, full)
	if _, err := e.ApplyExtension(KindProject, "atlas", Update{Summary: "Synced."}, ExtensionWrite{Extension: "example"}); err != nil {
		t.Fatal(err)
	}
	if previousSummary(t, e, KindProject) != full {
		t.Fatal("the extension's write kept no previous version")
	}
}

// A summary field is reported as not saved exactly where it does nothing.
func TestSummaryFieldsAreReportedOnlyWhereUnused(t *testing.T) {
	for _, tc := range []struct{ kind, fields, want string }{
		{KindProject, `{"summary_policy":"auto","confirm_shrink":true}`, ""},
		{KindProject, `{"summary_policy":"off"}`, ""},
		{KindChat, `{"summary_policy":"auto","confirm_shrink":true}`, ""},
		{KindChat, `{"summary_policy":"off"}`, "summary_policy"},
		{KindPerson, `{"summary_policy":"auto","confirm_shrink":true}`, "confirm_shrink,summary_policy"},
		{KindTopic, `{"confirm_shrink":true}`, "confirm_shrink"},
		{KindDoc, `{"confirm_shrink":false}`, ""},
	} {
		var u UserUpdate
		if err := json.Unmarshal([]byte(tc.fields), &u); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, f := range UserUnsupported(tc.kind, u) {
			got = append(got, f.Field)
		}
		if strings.Join(got, ",") != tc.want {
			t.Errorf("%s %s: reported %v, want %q", tc.kind, tc.fields, got, tc.want)
		}
	}
}

// A new project has no page to shrink, so create=true refuses confirm_shrink like the other summary fields.
func TestProjectCreateRefusesConfirmShrink(t *testing.T) {
	e := editEngine(t)
	err := summaryEdit(t, e, KindProject, "borealis", map[string]any{"create": true, "op_id": "turn-1", "confirm_shrink": true})
	if err == nil || !strings.Contains(err.Error(), "confirm_shrink") {
		t.Fatalf("create with confirm_shrink = %v", err)
	}
	if _, ok := e.Store.Project("borealis"); ok {
		t.Fatal("the refused create made a project")
	}
}

// A summary.md that links outside the entry is refused before anything is written: neither its size nor its text gets out.
func TestLinkedSummaryIsRefusedBeforeReading(t *testing.T) {
	outside := fullSummary("Secret")
	for _, kind := range []string{KindProject, KindChat} {
		for name, write := range map[string]func(*Engine) error{
			"recap": func(e *Engine) error { return summaryEdit(t, e, kind, "atlas", map[string]any{"summary": "Recap."}) },
			"confirmed": func(e *Engine) error {
				return summaryEdit(t, e, kind, "atlas", map[string]any{"summary": "Recap.", "confirm_shrink": true})
			},
			"keyed": func(e *Engine) error {
				return summaryEdit(t, e, kind, "atlas", map[string]any{"summary": "Recap.", "confirm_shrink": true, "op_id": "turn-1"})
			},
			"extension": func(e *Engine) error {
				_, err := e.ApplyExtension(kind, "atlas", Update{Summary: "Recap."}, ExtensionWrite{Extension: "example"})
				return err
			},
			"store": func(e *Engine) error { return e.Store.putSummary(kind, "atlas", "Recap.", true, UserWriter) },
		} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				e := editEngine(t)
				summaryEntity(t, e, kind, "")
				target := filepath.Join(t.TempDir(), "outside.md")
				if err := os.WriteFile(target, []byte(outside), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, e.Store.Path(kind, "atlas", "summary.md")); err != nil {
					t.Skipf("no symlinks here: %v", err)
				}
				meta, err := os.ReadFile(e.Store.Path(kind, "atlas", "meta.json"))
				if err != nil {
					t.Fatal(err)
				}
				err = write(e)
				if err == nil || strings.Contains(err.Error(), "bytes") {
					t.Fatalf("a linked summary.md: %v", err)
				}
				if got := previousSummary(t, e, kind); got != "" {
					t.Fatalf("the linked file was copied into the knowledge base: %.60q", got)
				}
				after, err := os.ReadFile(e.Store.Path(kind, "atlas", "meta.json"))
				if err != nil {
					t.Fatal(err)
				}
				if string(after) != string(meta) {
					t.Fatalf("the refused write changed the entry:\n%s", after)
				}
			})
		}
	}
}

type failSealOnSubstringCodec struct {
	*testAEADCodec
	failIfContains string
}

func (c *failSealOnSubstringCodec) Seal(ctx context.Context, scope KeyScope, aad, plaintext []byte) ([]byte, error) {
	if c.failIfContains != "" && strings.Contains(string(plaintext), c.failIfContains) {
		return nil, errors.New("injected summary write failure")
	}
	return c.testAEADCodec.Seal(ctx, scope, aad, plaintext)
}

// If replacing summary.md fails after the previous version is staged, the prior .summary.prev.md must stay intact and
// no temporary backup file may be left behind.
func TestFailedSummaryWritePreservesPreviousSummary(t *testing.T) {
	first, second, third := fullSummary("Firstborn"), fullSummary("Secondary"), fullSummary("Thirdhand")
	for _, kind := range []string{KindProject, KindChat} {
		for name, op := range map[string]string{"unkeyed": "", "keyed": "edit-"} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				e := editEngine(t)
				codec := &failSealOnSubstringCodec{testAEADCodec: newTestAEADCodec(t, ScopePersonal)}
				e.Store.SetBlobCodec(codec, nil)
				summaryEntity(t, e, kind, first)

				save := func(step, text string) error {
					fields := map[string]any{"summary": text}
					if op != "" {
						fields["op_id"] = op + step
					}
					return summaryEdit(t, e, kind, "atlas", fields)
				}
				if err := save("1", second); err != nil {
					t.Fatalf("replace with second: %v", err)
				}
				prevBefore := previousSummary(t, e, kind)
				if prevBefore == "" {
					t.Fatal("missing initial .summary.prev.md")
				}

				// Fail writeSummaryBytes for third while staging second succeeds.
				codec.failIfContains = "Thirdhand"
				if err := save("2", third); err == nil {
					t.Fatal("expected writeSummaryBytes failure, got nil")
				}
				if got := e.Store.Summary(kind, "atlas"); got != second {
					t.Fatalf("summary changed on failed write: %.80q", got)
				}
				if got := previousSummary(t, e, kind); got != prevBefore {
					t.Fatal("failed writeSummaryBytes overwrote existing .summary.prev.md")
				}

				// Also verify staging failure leaves both summary.md and .summary.prev.md intact.
				codec.failIfContains = "Secondary"
				if err := save("3", third); err == nil {
					t.Fatal("expected staging failure, got nil")
				}
				if got := e.Store.Summary(kind, "atlas"); got != second {
					t.Fatalf("summary changed on staging failure: %.80q", got)
				}
				if got := previousSummary(t, e, kind); got != prevBefore {
					t.Fatal("staging failure changed existing .summary.prev.md")
				}

				// No temporary backup files may remain beside summary.md.
				entries, err := os.ReadDir(e.Store.Path(kind, "atlas"))
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if strings.Contains(entry.Name(), ".tmp-") {
						t.Fatalf("leftover temp file on disk: %s", entry.Name())
					}
				}

				// Restoring .summary.prev.md over summary.md still recovers first.
				codec.failIfContains = ""
				if err := os.WriteFile(e.Store.Path(kind, "atlas", "summary.md"), []byte(prevBefore), 0o600); err != nil {
					t.Fatal(err)
				}
				if got := e.Store.Summary(kind, "atlas"); got != first {
					t.Fatalf("restored previous summary = %.80q, want first", got)
				}
			})
		}
	}
}

// If renaming the staged backup onto .summary.prev.md fails after summary.md was replaced, summary.md must roll back
// to the previous text, emit no summary change notification, clean up its temporary file, and preserve the previous
// summary when the same update is retried after clearing the obstruction.
func TestCommitPreviousSummaryFailureRollsBack(t *testing.T) {
	first, second, third := fullSummary("Firstborn"), fullSummary("Secondary"), fullSummary("Thirdhand")
	for _, kind := range []string{KindProject, KindChat} {
		for name, op := range map[string]string{"unkeyed": "", "keyed": "edit-"} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				e := editEngine(t)
				var summaryNotified bool
				e.Changed = func(c Change) {
					if c.Kind == kind && c.ID == "atlas" && c.What == "summary" {
						summaryNotified = true
					}
				}
				e.ObserveChanges()
				summaryEntity(t, e, kind, first)

				save := func(step, text string) error {
					fields := map[string]any{"summary": text}
					if op != "" {
						fields["op_id"] = op + step
					}
					return summaryEdit(t, e, kind, "atlas", fields)
				}
				if err := save("1", second); err != nil {
					t.Fatalf("replace with second: %v", err)
				}
				// Obstruct .summary.prev.md with a non-empty directory so os.Rename fails on every OS.
				prevPath := e.Store.Path(kind, "atlas", previousSummaryTestFile)
				if err := os.Remove(prevPath); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(prevPath, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(prevPath, "blocker"), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}

				summaryNotified = false
				if op == "" {
					verBefore := e.Store.MutationVersion()
					if err := e.Store.putSummary(kind, "atlas", third, true, UserWriter); err == nil {
						t.Fatal("expected putSummary commit rename failure, got nil")
					}
					if got := e.Store.MutationVersion(); got != verBefore {
						t.Fatalf("failed commit bumped MutationVersion from %d to %d", verBefore, got)
					}
					if summaryNotified {
						t.Fatal("failed putSummary commit emitted a summary change notification")
					}
					if got := e.Store.Summary(kind, "atlas"); got != second {
						t.Fatalf("putSummary did not roll back summary.md on commit failure: got %.80q", got)
					}
				}
				if err := save("2", third); err == nil {
					t.Fatal("expected commit rename failure, got nil")
				}
				if got := e.Store.Summary(kind, "atlas"); got != second {
					t.Fatalf("summary.md was not rolled back on commit failure: got %.80q", got)
				}
				if summaryNotified {
					t.Fatal("failed commit emitted a summary change notification for rolled-back content")
				}
				entries, err := os.ReadDir(e.Store.Path(kind, "atlas"))
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if strings.Contains(entry.Name(), ".tmp-") {
						t.Fatalf("leftover temp file after rollback: %s", entry.Name())
					}
				}

				// Once the obstruction is removed, retrying the same update saves third and keeps second in .summary.prev.md.
				if err := os.RemoveAll(prevPath); err != nil {
					t.Fatal(err)
				}
				if err := save("2", third); err != nil {
					t.Fatalf("retry after clearing obstruction: %v", err)
				}
				if got := e.Store.Summary(kind, "atlas"); got != third {
					t.Fatalf("retried summary = %.80q, want third", got)
				}
				if got := previousSummary(t, e, kind); got != second {
					t.Fatalf("retried .summary.prev.md = %.80q, want second", got)
				}
			})
		}
	}
}

// When both committing .summary.prev.md and rolling back summary.md fail, the staged temporary file must remain on disk
// so the previous summary is not lost, and both errors must be reported.
func TestCommitPreviousSummaryDoubleFailureKeepsTempFile(t *testing.T) {
	dir := t.TempDir()
	summaryDir := filepath.Join(dir, "summary.md")
	prevDir := filepath.Join(dir, previousSummaryTestFile)
	for _, p := range []string{summaryDir, prevDir} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "blocker"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tmp, err := writeTempFileRaw(prevDir, []byte("precious old summary\n"))
	if err != nil {
		t.Fatal(err)
	}
	staged := stagedPreviousSummary{
		summaryPath: summaryDir,
		sealed:      []byte("precious old summary\n"),
		tmp:         tmp,
		dest:        prevDir,
	}
	err = staged.commit()
	if err == nil || !strings.Contains(err.Error(), "rollback") {
		t.Fatalf("double failure error = %v, want combined rollback error", err)
	}
	raw, readErr := os.ReadFile(tmp)
	if readErr != nil || string(raw) != "precious old summary\n" {
		t.Fatalf("staged temp backup lost on double failure: raw=%q err=%v", raw, readErr)
	}
}

// Orphan .summary.prev.md.tmp-* files left by a crash are swept on the next explicit replacement and when forgetting a source.
func TestOrphanPreviousSummaryTempsAreCleaned(t *testing.T) {
	t.Run("on next replacement", func(t *testing.T) {
		e := editEngine(t)
		summaryEntity(t, e, KindProject, fullSummary("Firstborn"))
		orphan := e.Store.Path(KindProject, "atlas", previousSummaryTestFile+".tmp-crash1")
		if err := os.WriteFile(orphan, []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
		summaryEditOK(t, e, KindProject, "atlas", map[string]any{"summary": fullSummary("Secondary")})
		if fileExists(orphan) {
			t.Fatal("stagePreviousSummary did not clean orphan temp file")
		}
	})
	t.Run("on forget source", func(t *testing.T) {
		e := testEngine(t, nil)
		if err := e.Store.PutChat(&Chat{ID: "feed-chat", Source: "feed", Name: "Feed", Projects: []string{"atlas"}}); err != nil {
			t.Fatal(err)
		}
		if err := e.Store.PutProject(&Project{Slug: "atlas", Name: "Atlas", Status: "active", Chats: []string{"feed-chat"}}); err != nil {
			t.Fatal(err)
		}
		if err := e.Store.PutSummary(KindProject, "atlas", fullSummary("Foundation")); err != nil {
			t.Fatal(err)
		}
		summaryEditOK(t, e, KindProject, "atlas", map[string]any{"summary": fullSummary("Handwritten")})
		orphan := e.Store.Path(KindProject, "atlas", previousSummaryTestFile+".tmp-crash2")
		if err := os.WriteFile(orphan, []byte("forgotten-secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := e.ForgetSource("feed"); err != nil {
			t.Fatal(err)
		}
		if fileExists(orphan) || previousSummary(t, e, KindProject) != "" {
			t.Fatal("forgetting a source left .summary.prev.md or orphan temp file behind")
		}
	})
}
