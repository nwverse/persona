package transcript

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func BenchmarkNavigationProjection(b *testing.B) {
	rows := navigationTestRows(navigationTestItems())
	refs := []proto.UserInputRef{{ID: "u1#0", Seq: 1}}
	for _, tc := range []struct {
		name       string
		metaOnly   bool
		highlights bool
	}{
		{"plain", false, false},
		{"meta", true, false},
		{"highlights-full", false, true},
		{"highlights-meta", true, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				NavigationUserInputs(rows, "h1", tc.metaOnly, tc.highlights, nil, nil)
			}
		})
	}
	b.Run("preview", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			NavigationInputPreviews(rows, refs, false)
		}
	})
}
