package archive

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	SweepEvery       = 5 * time.Minute
	autoArchiveBatch = 20
)

// SessionLinks builds the archive's task links from one consistent read of the task book.
func SessionLinks(h TodoLinks) archiveread.SessionLinks {
	in, active := h.TodoInputs()
	return archiveread.BuildSessionLinks(in, active, taskapp.NormalizePRURL)
}

func (s *Owner) autoArchiveHost(h AutoHost) archiveread.SweepHost {
	return archiveread.SweepHost{
		Policy: h.AutoArchivePolicy, TodosReady: h.TodosLoaded, Links: func() archiveread.SessionLinks { return SessionLinks(h) }, Filed: h.FiledSessions,
		Devices: func(ctx context.Context) []string {
			var ids []string
			for _, d := range h.DeviceList(ctx) {
				if d.Reachable {
					ids = append(ids, d.ID)
				}
			}
			return ids
		},
		Sessions:  h.Sessions,
		Canonical: h.Canonical,
		Pinned:    h.PinnedSessions, Snoozed: h.SnoozedSession,
		Target: s.agentArchiveTarget,
		Archive: func(ctx context.Context, row proto.Session) error {
			return s.Record(idleclose.WithArchiveSource(ctx, &proto.ArchiveSource{Kind: proto.ArchiveSourceAutoClosed, Action: proto.ArchiveActionAutoClosed}), row, true)
		},
		Publish: func(m string) { h.PublishList(m) },
		Logf:    h.Logf,
	}
}

func (s *Owner) Candidates(ctx context.Context, h AutoHost, now time.Time) [][2]string {
	return archiveread.Candidates(ctx, now, s.autoArchiveHost(h))
}

func (s *Owner) ArchiveClosed(ctx context.Context, h AutoHost, now time.Time) int {
	return archiveread.ArchiveClosed(ctx, now, autoArchiveBatch, s.autoArchiveHost(h))
}
