package archive

import (
	"slices"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/assistant/nativearchive"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestNativeArchiveInFlightRefusalDoesNotReplaceNewWish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft, rows := archiveFixture(t)
		row := rows[1]
		nn := playNativeNode(ft, "mac")
		started, release := make(chan struct{}), make(chan struct{})
		nn.set(func(method string) (any, error) {
			if method == nativearchive.SessionArchive {
				close(started)
				<-release
				return nil, &rpc.Error{Code: "identity_conflict", Message: "ambiguous session"}
			}
			return map[string]any{"native": "done", "already": true}, nil
		})
		ft.o.native.Wanted(row, true)
		<-started
		ft.o.native.Wanted(row, false)
		close(release)
		synctest.Wait()
		if got := ft.o.native.View("mac", row.SessionID); got == nil || got.State != nativearchive.Done || got.Archived {
			t.Fatalf("newer unarchive wish: %+v", got)
		}
		if calls := nn.calls(); !slices.Equal(calls, []string{nativearchive.SessionArchive + " " + row.SessionID, nativearchive.SessionUnarchive + " " + row.SessionID}) {
			t.Fatalf("archive wishes: %v", calls)
		}
	})
}
