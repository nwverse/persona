package kb

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestProjectSummaryLimitAndReadLimit(t *testing.T) {
	if got := ProjectSummaryLimit("short"); got != 1800 {
		t.Fatalf("ProjectSummaryLimit(short) = %d, want 1800", got)
	}
	if got := ProjectSummaryLimit(""); got != 1800 {
		t.Fatalf("ProjectSummaryLimit(empty) = %d, want 1800", got)
	}
	if got := ProjectSummaryLimit("long"); got != 3000 {
		t.Fatalf("ProjectSummaryLimit(long) = %d, want 3000", got)
	}
	if got := ProjectSummaryReadLimit(nil); got != 1800 {
		t.Fatalf("ProjectSummaryReadLimit(nil) = %d, want 1800", got)
	}

	shortProj := &Project{Slug: "short-proj", Name: "Short Project", Kind: "short"}
	wantShort := 1800 + utf8.RuneCountInString("# Short Project\n\n")
	if got := ProjectSummaryReadLimit(shortProj); got != wantShort {
		t.Fatalf("ProjectSummaryReadLimit(short) = %d, want %d", got, wantShort)
	}

	longProj := &Project{Slug: "long-proj", Name: "长期方向", Kind: "long"}
	wantLong := 3000 + utf8.RuneCountInString("# 长期方向\n\n")
	if got := ProjectSummaryReadLimit(longProj); got != wantLong {
		t.Fatalf("ProjectSummaryReadLimit(long) = %d, want %d", got, wantLong)
	}
}

func TestCommitProjectSummaryRoundTripsWithoutTruncation(t *testing.T) {
	for _, tc := range []struct {
		slug string
		name string
		kind string
	}{
		{slug: "short-proj", name: "Short Project", kind: "short"},
		{slug: "long-proj", name: "长期方向名称", kind: "long"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			e := projectMemoryEngine(t, t.TempDir())
			p := &Project{Slug: tc.slug, Name: tc.name, Kind: tc.kind, Status: "active", Dirty: true}
			if err := e.Store.PutProject(p); err != nil {
				t.Fatal(err)
			}

			bodyLimit := ProjectSummaryLimit(tc.kind)
			const tail = "\n\n## Next steps\nTAIL_NEXT\n## Risks\nTAIL_RISKS\n## My role\nTAIL_ROLE\n## People\nTAIL_PEOPLE"
			body := strings.Repeat("摘", bodyLimit-utf8.RuneCountInString(tail)) + tail
			if got := utf8.RuneCountInString(body); got != bodyLimit {
				t.Fatalf("test body runes = %d, want %d", got, bodyLimit)
			}

			frozen := e.projectInput(p)
			if err := e.commitProject(p, frozen, projectDigest{Summary: body, OneLine: "Overview", Kind: tc.kind}); err != nil {
				t.Fatal(err)
			}

			rawBytes, err := os.ReadFile(e.Store.Path(KindProject, tc.slug, "summary.md"))
			if err != nil {
				t.Fatal(err)
			}
			want := strings.TrimSpace(string(rawBytes))
			readLimit := ProjectSummaryReadLimit(p)
			got := e.Store.ProjectSummary(tc.slug, readLimit)
			if got != want {
				t.Fatalf("ProjectSummary truncated committed %s summary: got %d runes, want %d runes (suffix=%q)",
					tc.kind, utf8.RuneCountInString(got), utf8.RuneCountInString(want), got[max(0, len(got)-60):])
			}
			for _, marker := range []string{"TAIL_NEXT", "TAIL_RISKS", "TAIL_ROLE", "TAIL_PEOPLE"} {
				if !strings.Contains(got, marker) {
					t.Fatalf("committed %s summary lost tail marker %q", tc.kind, marker)
				}
			}

			// An oversized model reply clipped by commitProject must also round-trip without a second cut.
			p2, _ := e.Store.Project(tc.slug)
			p2.Dirty = true
			if err := e.Store.PutProject(p2); err != nil {
				t.Fatal(err)
			}
			frozen2 := e.projectInput(p2)
			oversized := strings.Repeat("文", bodyLimit+250)
			if err := e.commitProject(p2, frozen2, projectDigest{Summary: oversized, OneLine: "Overview 2", Kind: tc.kind}); err != nil {
				t.Fatal(err)
			}
			rawClipped, err := os.ReadFile(e.Store.Path(KindProject, tc.slug, "summary.md"))
			if err != nil {
				t.Fatal(err)
			}
			wantClipped := strings.TrimSpace(string(rawClipped))
			if gotClipped := e.Store.ProjectSummary(tc.slug, ProjectSummaryReadLimit(p2)); gotClipped != wantClipped {
				t.Fatalf("clipped committed %s summary was truncated again on read: got %d runes, want %d runes",
					tc.kind, utf8.RuneCountInString(gotClipped), utf8.RuneCountInString(wantClipped))
			}

			// Oversized manual summary.md still gets bounded at ProjectSummaryReadLimit.
			manual := strings.Repeat("手", readLimit+120) + "MANUAL_TAIL"
			if err := e.Store.PutSummary(KindProject, tc.slug, manual); err != nil {
				t.Fatal(err)
			}
			gotManual := e.Store.ProjectSummary(tc.slug, readLimit)
			if utf8.RuneCountInString(gotManual) != readLimit || !strings.HasSuffix(gotManual, "…") || strings.Contains(gotManual, "MANUAL_TAIL") {
				t.Fatalf("oversized manual %s summary not bounded at %d runes: got %d runes",
					tc.kind, readLimit, utf8.RuneCountInString(gotManual))
			}
		})
	}
}

func TestProjectSummaryIgnoresTrailingWhitespaceAtExactLimit(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	putMemoryProject(t, e, "persona")
	path := e.Store.Path(KindProject, "persona", "summary.md")
	if err := os.WriteFile(path, []byte("abcde  \n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := e.Store.ProjectSummary("persona", 5); got != "abcde" {
		t.Fatalf("ProjectSummary at exact limit with trailing whitespace = %q, want %q", got, "abcde")
	}
	if err := os.WriteFile(path, []byte("abcde  f\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := e.Store.ProjectSummary("persona", 5); got != "abcd…" {
		t.Fatalf("ProjectSummary with non-whitespace past limit = %q, want %q", got, "abcd…")
	}
}
