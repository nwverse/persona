package codexrewrite

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReadThreadTitleIndex(t *testing.T) {
	write := func(t *testing.T, content string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "session_index.jsonl")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	entry := func(id, name string) string {
		return fmt.Sprintf(`{"id":%q,"thread_name":%q}`, id, name)
	}
	oversizedMalformed := `{"id":"big","thread_name":"` + strings.Repeat("x", (1<<20)+128*1024)
	oversizedValidName := strings.Repeat("z", (1<<20)+1024)
	mediumName := strings.Repeat("m", 128*1024)

	t.Run("oversized line followed by valid title and rename", func(t *testing.T) {
		p := write(t, strings.Join([]string{
			entry("t1", "first"),
			oversizedMalformed,
			entry("t1", "renamed"),
			entry("t2", "after"),
		}, "\n")+"\n")
		titles, former := ReadThreadTitleIndex(p, nil)
		if titles["t1"] != "renamed" || titles["t2"] != "after" {
			t.Fatalf("titles = %v, want t1=renamed t2=after", titles)
		}
		if !slices.Equal(former["t1"], []string{"first"}) {
			t.Fatalf("former[t1] = %v, want [first]", former["t1"])
		}
	})

	t.Run("oversized valid JSON line is skipped without dropping later entry", func(t *testing.T) {
		p := write(t, entry("big", oversizedValidName)+"\n"+entry("t3", "kept")+"\n")
		titles, former := ReadThreadTitleIndex(p, nil)
		if _, ok := titles["big"]; ok {
			t.Fatalf("oversized entry should be skipped, got titles[big] len=%d", len(titles["big"]))
		}
		if titles["t3"] != "kept" || len(former) != 0 {
			t.Fatalf("titles=%v former=%v, want t3=kept and empty former", titles, former)
		}
	})

	t.Run("oversized line at EOF without newline", func(t *testing.T) {
		p := write(t, entry("t1", "before")+"\n"+oversizedMalformed)
		titles, _ := ReadThreadTitleIndex(p, nil)
		if len(titles) != 1 || titles["t1"] != "before" {
			t.Fatalf("titles = %v, want only t1=before", titles)
		}
	})

	t.Run("multi-chunk line under 1 MiB and final line without newline", func(t *testing.T) {
		p := write(t, entry("m", mediumName)+"\n"+entry("last", "tail"))
		titles, _ := ReadThreadTitleIndex(p, nil)
		if titles["m"] != mediumName || titles["last"] != "tail" {
			t.Fatalf("unexpected titles: len(m)=%d last=%q", len(titles["m"]), titles["last"])
		}
	})

	t.Run("blank and malformed lines are skipped", func(t *testing.T) {
		p := write(t, "\n{not json\n"+entry("t1", "  ")+"\n"+entry("t1", "trimmed ")+"\n"+entry("t1", "trimmed")+"\n")
		titles, former := ReadThreadTitleIndex(p, nil)
		if titles["t1"] != "trimmed" || len(former["t1"]) != 0 {
			t.Fatalf("titles=%v former=%v, want t1=trimmed with no former", titles, former)
		}
	})
}
