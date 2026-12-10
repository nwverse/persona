//go:build !assistant_shard || assistant_repo_pr

package assistant

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestVisualEvidenceRejectionReasonsNamed covers every deterministic rejection class from #28548:
// outside the allowed roots, unreadable, too large and wrong type. Each leaves a stable code on the
// screenshot and the tool-result notice names its label and reason without echoing the path.
func TestVisualEvidenceRejectionReasonsNamed(t *testing.T) {
	s, _, todo, _, _ := conclusionService(t, true)
	ctx := context.Background()
	pngBytes := visualTestPNG(t)

	root := t.TempDir()
	s.visualEvidenceRoot = root
	s.decisionScratchRoot = ""

	outsideDir := t.TempDir()
	outsidePNG := filepath.Join(outsideDir, "outside.png")
	if err := os.WriteFile(outsidePNG, pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	badType := filepath.Join(root, "not-an-image.png")
	if err := os.WriteFile(badType, []byte("this is definitely not a PNG"), 0o644); err != nil {
		t.Fatal(err)
	}
	tooLarge := filepath.Join(root, "huge.png")
	if err := os.WriteFile(tooLarge, make([]byte, visualEvidenceMaxImageBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	dirAsImage := filepath.Join(root, "a-directory.png")
	if err := os.Mkdir(dirAsImage, 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		label string
		path  string
		code  string
	}{
		{"outside root", "Outside shot", outsidePNG, "invalid_path"},
		{"wrong type", "Text disguised", badType, "invalid_format"},
		{"too large", "Huge shot", tooLarge, "too_large"},
		{"not a regular file", "Directory shot", dirAsImage, "invalid_path"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ask := acceptAsk{VisualEvidence: &visualEvidence{
				Screenshots: []visualScreenshot{{Label: tc.label, Path: tc.path}},
			}}
			s.prepareVisualEvidence(ctx, todoNow(s, todo.ID), &ask)
			shot := ask.VisualEvidence.Screenshots[0]
			if shot.UploadError != tc.code {
				t.Fatalf("UploadError = %q, want %q (shot=%+v)", shot.UploadError, tc.code, shot)
			}
			if code := visualScreenshotRejectCode(shot); code != tc.code {
				t.Fatalf("reject code = %q, want %q", code, tc.code)
			}
			notice := visualEvidenceRejectionNotice(ask.VisualEvidence)
			if !strings.Contains(notice, tc.label) {
				t.Errorf("notice does not name label %q:\n%s", tc.label, notice)
			}
			if !strings.Contains(notice, "Visual evidence warning") || !strings.Contains(notice, "Image unavailable") {
				t.Errorf("notice lacks warning/marker wording:\n%s", notice)
			}
			if strings.Contains(notice, tc.path) {
				t.Errorf("notice must not contain the local path %q:\n%s", tc.path, notice)
			}
			view := ask.VisualEvidence.ToTodoView()
			if len(view.Screenshots) != 1 || !view.Screenshots[0].Unavailable {
				t.Fatalf("todo view must mark the shot unavailable: %+v", view.Screenshots)
			}
			if view.Screenshots[0].FileIndex != 0 {
				t.Fatalf("rejected shot must not get an image FileIndex: %+v", view.Screenshots[0])
			}
		})
	}
}

// TestTaskReviewVisualRejectionNoticeProbesUnprepared covers the can_wait / bot-unavailable path:
// when no prepared ask carries rejection codes yet, the notice classifies unresolved path shots
// read-only and still names the rejected item.
func TestTaskReviewVisualRejectionNoticeProbesUnprepared(t *testing.T) {
	s, _, todo, _, _ := conclusionService(t, true)
	outside := filepath.Join(t.TempDir(), "late-outside.png")
	if err := os.WriteFile(outside, visualTestPNG(t), 0o644); err != nil {
		t.Fatal(err)
	}
	cur := todoNow(s, todo.ID)
	ve := &visualEvidence{Screenshots: []visualScreenshot{{Label: "Late shot", Path: outside}}}
	notice := s.taskReviewVisualRejectionNotice(context.Background(), cur, ve)
	if !strings.Contains(notice, "Late shot") || !strings.Contains(notice, "Visual evidence warning") {
		t.Fatalf("probe notice must name the rejected item:\n%s", notice)
	}
	if strings.Contains(notice, outside) {
		t.Fatalf("notice must not echo the path:\n%s", notice)
	}
	// The probe is read-only: the fallback evidence stays without an error code.
	if ve.Screenshots[0].UploadError != "" {
		t.Fatalf("probe mutated fallback evidence: %+v", ve.Screenshots[0])
	}
}

// TestVisualEvidenceTransientFailureIsNotPermanentlyMarked ensures timeout/upload failures stay
// retryable and are not classified as deterministic "image unavailable" rejections.
func TestVisualEvidenceTransientFailureIsNotPermanentlyMarked(t *testing.T) {
	ve := &visualEvidence{Screenshots: []visualScreenshot{
		{Label: "Timeout shot", UploadError: "timeout"},
		{Label: "Upload failed shot", UploadError: "upload_failed"},
	}}
	if visualScreenshotRejectCode(ve.Screenshots[0]) != "" || visualScreenshotRejectCode(ve.Screenshots[1]) != "" {
		t.Fatalf("transient codes must not be deterministic rejections: %+v", ve.Screenshots)
	}
	if notice := visualEvidenceRejectionNotice(ve); notice != "" {
		t.Fatalf("transient failures must not produce the rejection notice: %s", notice)
	}
}
