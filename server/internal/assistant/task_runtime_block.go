package assistant

import (
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
)

func blockStalledSignal(b stages.TaskRuntimeBlock, t todobook.Todo, now time.Time) supervisequeue.Signal {
	return supervisequeue.Signal{Todo: t.ID, Kind: supervisequeue.SigStalled, Report: supervisequeue.UpReportBlocked, Machine: b.Agent.MachineID,
		Session: b.Agent.SessionID, Key: blockKey(b), Detail: b.Reason, Minutes: int(now.Sub(b.Since).Minutes())}
}

func blockKey(b stages.TaskRuntimeBlock) string {
	return b.Agent.SessionID + "@blocked:" + b.Since.UTC().Format(time.RFC3339Nano) + ":" + b.Due.UTC().Format(time.RFC3339Nano)
}

func blockHealth(b stages.TaskRuntimeBlock, now time.Time) string {
	return fmt.Sprintf("blocked, waiting for %s, since %s", b.Reason, b.Since.In(now.Location()).Format("15:04"))
}
