package desktop

import (
	"fmt"
	"path/filepath"
	"testing"
)

func TestDesktopAssociationBounds(t *testing.T) {
	t.Run("transcripts per entry", func(t *testing.T) {
		e := ClaudeDesktopEntry{Transcript: "a6730000-0000-4000-8000-000000000001"}
		for i := 0; i < maxDesktopAssociationTranscripts+10; i++ {
			e.Prior = append(e.Prior, fmt.Sprintf("a6730000-0000-4000-8000-%012d", i+2))
		}
		e.Prior = append(e.Prior, "not-a-transcript", e.Transcript)
		got := desktopAssociationTranscripts(e)
		if len(got) != maxDesktopAssociationTranscripts || got[0] != e.Transcript {
			t.Fatalf("retained transcripts=%d, first=%q; want %d with current first", len(got), got[0], maxDesktopAssociationTranscripts)
		}
		seen := map[string]bool{}
		for _, id := range got {
			if seen[id] || !validID(id) {
				t.Fatalf("invalid or duplicate retained id %q", id)
			}
			seen[id] = true
		}
	})

	t.Run("entries", func(t *testing.T) {
		claudeDesktopFiles.Lock()
		oldAssociations, oldClock := claudeDesktopFiles.Associations, claudeDesktopFiles.AssociationClock
		claudeDesktopFiles.Associations, claudeDesktopFiles.AssociationClock = map[string]*ClaudeDesktopAssociation{}, 0
		claudeDesktopFiles.Unlock()
		t.Cleanup(func() {
			claudeDesktopFiles.Lock()
			claudeDesktopFiles.Associations, claudeDesktopFiles.AssociationClock = oldAssociations, oldClock
			claudeDesktopFiles.Unlock()
		})
		third := t.TempDir()
		restore := OverrideDirsForTest(func(string) []string { return []string{third} })
		t.Cleanup(restore)
		localID := func(i int) string { return fmt.Sprintf("96730000-0000-4000-8000-%012d", i) }
		for i := 0; i <= maxDesktopAssociations; i++ {
			transcript := fmt.Sprintf("96731000-0000-4000-8000-%012d", i)
			writeIndexEntryFixture(t, third, localID(i), transcript, false, nil, "")
		}
		ReadIndex("")
		claudeDesktopFiles.Lock()
		defer claudeDesktopFiles.Unlock()
		if got := len(claudeDesktopFiles.Associations); got != maxDesktopAssociations {
			t.Fatalf("retained entries=%d, want bound %d", got, maxDesktopAssociations)
		}
		indexDir := filepath.Join(third, "claude-code-sessions", "account", "org")
		if _, ok := claudeDesktopFiles.Associations[filepath.Join(indexDir, "deleted_"+localID(0))]; ok {
			t.Fatal("the oldest association was not evicted")
		}
		if _, ok := claudeDesktopFiles.Associations[filepath.Join(indexDir, "deleted_"+localID(maxDesktopAssociations))]; !ok {
			t.Fatal("the newest association was evicted")
		}
	})
}
