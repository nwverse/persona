package gitops

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func BenchmarkPassMemoVsFillGitPlace(b *testing.B) {
	home := b.TempDir()
	writeGitFile(&testing.T{}, filepath.Join(home, ".git"), "")
	repos := make([]string, 5)
	for i := range repos {
		repos[i] = filepath.Join(home, fmt.Sprintf("repo-%d", i))
		writeGitFile(&testing.T{}, filepath.Join(repos[i], ".git", "HEAD"), "ref: refs/heads/main\n")
	}
	old := gitPlaces
	gitPlaces = newGitPlaceCache(physicalGitPlace)
	defer func() { gitPlaces = old }()
	for _, r := range repos {
		_ = gitPlaces.read(r)
	}
	wsCwd := func(cwd string) string { return cwd }

	const rows = 300
	base := make([]proto.Session, rows)
	for i := range base {
		base[i] = proto.Session{SessionID: fmt.Sprintf("s%03d", i), Cwd: repos[i%len(repos)]}
	}

	b.Run("direct/300", func(b *testing.B) {
		list := make([]proto.Session, rows)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			copy(list, base)
			for i := range list {
				list[i].WorkspaceCwd = wsCwd(list[i].Cwd)
				FillGitPlace(&list[i])
			}
		}
	})
	b.Run("pass_memo/300", func(b *testing.B) {
		list := make([]proto.Session, rows)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			copy(list, base)
			var memo PassMemo
			for i := range list {
				memo.Fill(&list[i], wsCwd)
			}
		}
	})
}
