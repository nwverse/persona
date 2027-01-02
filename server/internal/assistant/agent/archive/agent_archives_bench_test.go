package archive

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/proto"
)

func BenchmarkApplyArchives_500Sessions(b *testing.B) {
	ctx := context.Background()
	f := newFixture(nil)
	st, s := f.st, f.o
	at := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	archive := map[string]archiveread.Record{}
	list := make([]proto.Session, 500)
	for i := range list {
		sid := fmt.Sprintf("claude-11111111-2222-4333-8444-%012d", i)
		sess := proto.Session{
			MachineID: "box",
			SessionID: sid,
			Cwd:       "/code/example",
			Agent:     "claude",
			Status:    proto.StatusIdle,
			Title:     "Example session",
			UpdatedAt: at,
		}
		if i < 20 {
			sess.SetAliases([]string{fmt.Sprintf("pane-w1-p%02d", i)})
		}
		list[i] = sess
		if i < 50 {
			archive[archiveread.RuntimeListID("box", sid)] = archiveread.Record{
				Session:   archiveread.KeepSession(archiveread.Snapshot(sess)),
				Archived:  i < 25,
				ChangedAt: at,
			}
		}
	}
	for i := range 200 {
		sid := fmt.Sprintf("archived-tail-%04d", i)
		sess := archiveread.Snapshot(proto.Session{
			MachineID: "box",
			SessionID: sid,
			Cwd:       "/code/example",
			Agent:     "claude",
			UpdatedAt: at,
		})
		archive[archiveread.RuntimeListID("box", sid)] = archiveread.Record{
			Session:   archiveread.KeepSession(sess),
			Archived:  true,
			ChangedAt: at,
		}
	}
	if err := st.PutSetting(ctx, SettingKey, archive); err != nil {
		b.Fatal(err)
	}

	mark := s.Mark()
	if _, _, err := s.applyArchives(ctx, "box", list, mark, true); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, _, err := s.applyArchives(ctx, "box", list, mark, true); err != nil {
			b.Fatal(err)
		}
	}
}
