package larkxdm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadLarkxDMProjectSummariesOnlySelectedSummary(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct{ kind, slug, secret string }{
		{"projects", "allowed", "PUBLIC PROJECT SUMMARY"},
		{"projects", "unselected", "UNSELECTED PRIVATE SUMMARY"},
		{"topics", "topic-a", "PUBLIC TOPIC SUMMARY"},
	} {
		dir := filepath.Join(root, tc.kind, tc.slug)
		if err := os.MkdirAll(filepath.Join(dir, "messages"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "summary.md"), []byte(tc.secret), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "log.md"), []byte("PRIVATE LOG "+tc.slug), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "messages", "2026-01-01.md"), []byte("PRIVATE CHAT "+tc.slug), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := readProjectSummaries(root, "projects", []string{"allowed"})
	if err != nil || len(got) != 1 || !strings.Contains(got[0].Text, "PUBLIC PROJECT SUMMARY") {
		t.Fatalf("selected summary = %+v, err=%v", got, err)
	}
	joined := got[0].Text
	for _, forbidden := range []string{"PRIVATE", "log.md", "messages", "UNSELECTED"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("unexpected content %q in %q", forbidden, joined)
		}
	}
	if _, err := readProjectSummaries(root, "projects", []string{"../unselected"}); err == nil {
		t.Fatal("path traversal was accepted")
	}
	if _, err := readProjectSummaries(root, "chats", []string{"allowed"}); err == nil {
		t.Fatal("non-summary kind was accepted")
	}
}

func TestReadLarkxDMProjectSummaryRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "projects", "allowed"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.md"), []byte("OUTSIDE_SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(root, "projects", "allowed", "summary.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if got, err := readProjectSummaries(root, "projects", []string{"allowed"}); err == nil {
		t.Fatalf("symlink escape was accepted: %+v", got)
	}
}

func TestReadLarkxDMMemoryRejectsIndexAndUnselectedFiles(t *testing.T) {
	files := map[string]string{
		"MEMORY.md":  "PRIVATE INDEX",
		"shared.md":  "PUBLIC FACT",
		"private.md": "PRIVATE MEMORY",
	}
	got := readMemory(files, []string{"shared.md", "MEMORY.md", "../private.md"})
	if len(got) != 1 || got[0].ID != "memory/shared.md" || !strings.Contains(got[0].Text, "PUBLIC FACT") {
		t.Fatalf("memory = %+v", got)
	}
}

func TestLarkxDMMainSummariesAreOnlyPublishedValues(t *testing.T) {
	got := mainSummaries([]string{"approved summary"})
	if len(got) != 1 || got[0].Text != "approved summary" {
		t.Fatalf("published = %+v", got)
	}
}

func TestStartRendersOnlySelectedProjectAndTopicSummaries(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct{ kind, slug, text string }{
		{"projects", "selected-proj", "SELECTED PROJECT BASELINE FACT"},
		{"projects", "unselected-proj", "UNSELECTED PROJECT SECRET"},
		{"topics", "selected-topic", "SELECTED TOPIC BASELINE FACT"},
		{"topics", "unselected-topic", "UNSELECTED TOPIC SECRET"},
	} {
		dir := filepath.Join(root, tc.kind, tc.slug)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "summary.md"), []byte(tc.text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	h.knowledgeDir = root

	turn := basePhase1Turn()
	turn.ReadOnlyTools = true
	turn.ProjectSlugs = []string{"selected-proj"}
	turn.TopicSlugs = []string{"selected-topic"}
	if err := s.Start(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	if len(h.starts) != 1 {
		t.Fatalf("starts = %d, want 1", len(h.starts))
	}
	prompt := h.starts[0]
	for _, want := range []string{
		"--- projects/selected-proj ---",
		"SELECTED PROJECT BASELINE FACT",
		"--- topics/selected-topic ---",
		"SELECTED TOPIC BASELINE FACT",
		"Standard read-only tools and evidence discipline",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("rendered guest prompt missing %q:\n%s", want, prompt)
		}
	}
	for _, forbidden := range []string{
		"unselected-proj",
		"UNSELECTED PROJECT SECRET",
		"unselected-topic",
		"UNSELECTED TOPIC SECRET",
		"No owner material was provided.",
	} {
		if strings.Contains(prompt, forbidden) {
			t.Errorf("rendered guest prompt must not contain %q:\n%s", forbidden, prompt)
		}
	}

	// An empty selection with no other reference material renders the explicit empty-context notice.
	sEmpty, hEmpty, _ := newTestService("auto")
	delete(sEmpty.book.records, "u_guest/oc_dm")
	hEmpty.knowledgeDir = root
	emptyTurn := basePhase1Turn()
	emptyTurn.RequestID = "om_empty"
	if err := sEmpty.Start(context.Background(), emptyTurn); err != nil {
		t.Fatal(err)
	}
	if len(hEmpty.starts) != 1 {
		t.Fatalf("empty starts = %d, want 1", len(hEmpty.starts))
	}
	if !strings.Contains(hEmpty.starts[0], "No owner material was provided.") {
		t.Fatalf("empty selection should render no-material notice:\n%s", hEmpty.starts[0])
	}
	for _, forbidden := range []string{"SELECTED PROJECT BASELINE FACT", "SELECTED TOPIC BASELINE FACT"} {
		if strings.Contains(hEmpty.starts[0], forbidden) {
			t.Fatalf("empty selection leaked %q:\n%s", forbidden, hEmpty.starts[0])
		}
	}
}

type testDecodingHost struct {
	*testHost
	decode func(ctx context.Context, path string, raw []byte) ([]byte, error)
}

func (h *testDecodingHost) DecodeKnowledgeSummary(ctx context.Context, path string, raw []byte) ([]byte, error) {
	return h.decode(ctx, path, raw)
}

func TestReadLarkxDMProjectSummariesDecodesSealedAndRejectsOpaqueWithoutDecoder(t *testing.T) {
	root := t.TempDir()
	sealedBytes := []byte{0xff, 0x00, 0xfe, 0x42, 'S', 'E', 'A', 'L', 'E', 'D'}
	for _, tc := range []struct{ kind, slug string }{
		{"projects", "sealed-proj"},
		{"topics", "sealed-topic"},
	} {
		dir := filepath.Join(root, tc.kind, tc.slug)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "summary.md"), sealedBytes, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Without a SummaryDecoder, raw binary/sealed envelope bytes must fail explicitly instead of leaking ciphertext.
	if got, err := readProjectSummaries(root, "projects", []string{"sealed-proj"}); err == nil {
		t.Fatalf("expected error for sealed/non-UTF-8 summary without decoder, got %+v", got)
	}

	// With a SummaryDecoder, Service.Start renders the decoded plaintext Markdown.
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	h.knowledgeDir = root
	dh := &testDecodingHost{
		testHost: h,
		decode: func(_ context.Context, path string, raw []byte) ([]byte, error) {
			if string(raw) != string(sealedBytes) {
				t.Fatalf("unexpected raw bytes for %s: %x", path, raw)
			}
			if strings.Contains(path, "projects") {
				return []byte("DECODED PROJECT SUMMARY"), nil
			}
			return []byte("DECODED TOPIC SUMMARY"), nil
		},
	}
	s = &Service{}
	s.Bind(dh)
	turn := basePhase1Turn()
	turn.ReadOnlyTools = true
	turn.ProjectSlugs = []string{"sealed-proj"}
	turn.TopicSlugs = []string{"sealed-topic"}
	if err := s.Start(context.Background(), turn); err != nil {
		t.Fatalf("Start with SummaryDecoder: %v", err)
	}
	if len(h.starts) != 1 {
		t.Fatalf("starts = %d, want 1", len(h.starts))
	}
	prompt := h.starts[0]
	for _, want := range []string{"DECODED PROJECT SUMMARY", "DECODED TOPIC SUMMARY"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("guest prompt missing decoded summary %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "SEALED") {
		t.Errorf("guest prompt leaked sealed envelope bytes:\n%s", prompt)
	}

	// When the decoder returns an error, Start fails closed instead of leaking ciphertext.
	sFail, hFail, _ := newTestService("auto")
	delete(sFail.book.records, "u_guest/oc_dm")
	hFail.knowledgeDir = root
	dhFail := &testDecodingHost{
		testHost: hFail,
		decode: func(_ context.Context, _ string, _ []byte) ([]byte, error) {
			return nil, os.ErrPermission
		},
	}
	sFail = &Service{}
	sFail.Bind(dhFail)
	turnFail := basePhase1Turn()
	turnFail.RequestID = "om_fail"
	turnFail.ProjectSlugs = []string{"sealed-proj"}
	if err := sFail.Start(context.Background(), turnFail); err == nil {
		t.Fatalf("expected Start to fail closed when SummaryDecoder returns an error")
	}
	if len(hFail.starts) != 0 {
		t.Fatalf("expected no guest session start after SummaryDecoder failure, got %d", len(hFail.starts))
	}
}

