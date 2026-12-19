package schedule

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
)

type radarAckTestHost struct {
	Host
	target string
}

func (h *radarAckTestHost) Store() platform.Store                 { return nil }
func (h *radarAckTestHost) Publish(context.Context)               {}
func (h *radarAckTestHost) Event(context.Context, map[string]any) {}
func (h *radarAckTestHost) ScheduleFailureTarget(context.Context, Task) (string, bool) {
	return h.target, true
}

func TestRoutineToolAcknowledgesAlertWithAudit(t *testing.T) {
	occurred := time.Date(2030, 1, 2, 4, 0, 0, 0, time.UTC)
	now := occurred.Add(time.Hour)
	host := &radarAckTestHost{target: "conv_supervisor"}
	component := &Component{host: host}
	component.sched.Loaded = true
	component.sched.Tasks = []Task{{ID: "routine_ack", Title: "Example", Enabled: true}}
	component.sched.now = func() time.Time { return now }

	alertID := string(RadarAlertFailure) + ":" + strconv.FormatInt(occurred.Unix(), 10)
	args := []byte(`{"id":"routine_ack","ack_alert":"` + alertID + `","ack_note":"resolved through the replacement run"}`)
	if _, err := component.ToolScheduleRoutine(context.Background(), "machine_example", "conv_other", args); err == nil {
		t.Fatal("a non-supervisor conversation acknowledged the alert")
	}
	out, err := component.ToolScheduleRoutine(context.Background(), "machine_example", "conv_supervisor", args)
	if err != nil || out == "" {
		t.Fatalf("acknowledge: %q %v", out, err)
	}
	ack := component.sched.Tasks[0].RadarFailureAck
	if ack == nil || ack.By != "conv_supervisor" || !ack.At.Equal(now) ||
		!ack.AlertAt.Equal(occurred) || ack.Note != "resolved through the replacement run" {
		t.Fatalf("persisted ack=%+v", ack)
	}
}
