package agy

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// AttachBackgroundMetadata joins locally verified log paths, daemon flags, timer expiry, and cron descriptions by ID.
// The companion owns the inventory after a rewind. Keep its rows and leave its cached slices untouched.
func AttachBackgroundMetadata(s *proto.Session, running, ended []proto.BackgroundTask) {
	type metadata struct {
		log       string
		daemon    bool
		expiresAt *time.Time
		cronDesc  string
	}
	local := make(map[proto.BackgroundTaskID]metadata)
	for _, tasks := range [][]proto.BackgroundTask{running, ended} {
		for _, task := range tasks {
			cronDesc := ""
			if task.Kind == proto.BackgroundTaskKindMonitor && HasValidCronDescription(task.Description) {
				cronDesc = task.Description
			}
			if task.OutputFile != "" || task.Daemon || task.ExpiresAt != nil || cronDesc != "" {
				local[task.ID] = metadata{task.OutputFile, task.Daemon, task.ExpiresAt, cronDesc}
			}
		}
	}
	if len(local) == 0 {
		return
	}
	attach := func(tasks []proto.BackgroundTask) []proto.BackgroundTask {
		tasks = slices.Clone(tasks)
		for i := range tasks {
			info := local[tasks[i].ID]
			tasks[i].OutputFile = info.log
			tasks[i].Daemon = tasks[i].Daemon || info.daemon
			if tasks[i].ExpiresAt == nil && info.expiresAt != nil {
				exp := *info.expiresAt
				tasks[i].ExpiresAt = &exp
			}
			if tasks[i].Kind == proto.BackgroundTaskKindMonitor && info.cronDesc != "" {
				tasks[i].Description = MergeCronDescription(tasks[i].Description, info.cronDesc)
			}
		}
		return tasks
	}
	s.Background = attach(s.Background)
	s.SetBackgroundEnded(attach(s.BackgroundEnded()))
}
