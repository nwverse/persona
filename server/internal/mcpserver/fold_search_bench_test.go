package mcpserver

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/toolfold"
)

func BenchmarkFoldSearchReply(b *testing.B) {
	var entries []toolfold.Entry
	for i := range 1000 {
		e := toolfold.NewEntry(fmt.Sprintf("tool_%03d", i), fmt.Sprintf("group_%d", i%16),
			"Search the workspace for matching documents.", []byte(`{"type":"object"}`))
		entries = append(entries, e.WithKeywords("lookup"))
	}
	for _, size := range []int{100, 1000} {
		st := newFoldState(entries[:size], nil)
		for _, tc := range []struct {
			name, query string
			names       []string
			compact     bool
		}{
			{"full", "documents", nil, false},
			{"compact", "documents", nil, true},
			{"miss", "no matches", nil, true},
			{"named", "", []string{"tool_001", "tool_090"}, false},
			{"index", "", nil, true},
		} {
			b.Run(fmt.Sprintf("%s/%d", tc.name, size), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					renderFoldSearchReply(st, tc.query, tc.names, 0, tc.compact)
				}
			})
		}
	}
}
