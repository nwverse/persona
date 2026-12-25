package gitops

import (
	"fmt"
	"strings"
	"testing"
)

func BenchmarkStatusFiles(b *testing.B) {
	for _, n := range []int{10, 300, 10000} {
		out := "# branch.head main\x00" + strings.Repeat("1 .M N... 100644 100644 100644 a b some path\x00", n)
		b.Run(fmt.Sprintf("watch/%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if len(FirstStatusFiles(out, 300)) != min(300, n) {
					b.Fatal("wrong prefix")
				}
			}
		})
		b.Run(fmt.Sprintf("full/%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if len(ParseStatusV2(out, &GitStatus{})) != n {
					b.Fatal("short status")
				}
			}
		})
	}
}
