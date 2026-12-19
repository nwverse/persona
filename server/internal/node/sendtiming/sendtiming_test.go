package sendtiming_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sendtiming"
)

// A mark is the node's send_timing line as it was before the span: the send's trace id, the phase, the milliseconds
// since the node received it and ok. Without telemetry and the hub's trace there is no span, and ending it does nothing.
func TestMarkLogsTheSendTimingLine(t *testing.T) {
	var lines []string
	logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	before := time.Now()
	timing := sendtiming.Begin(context.Background(), logf, "a1b2c3d4e5f60718")
	if timing.Start().Before(before) || timing.Start().After(time.Now()) {
		t.Errorf("Start %v is not when Begin ran", timing.Start())
	}
	timing.Mark("assistant_received", true)
	timing.Mark("input_written", false)
	timing.End(errors.New("refused"))
	if len(lines) != 2 ||
		!regexp.MustCompile(`^send_timing trace=a1b2c3d4e5f60718 phase=assistant_received elapsed_ms=\d+ ok=true$`).MatchString(lines[0]) ||
		!regexp.MustCompile(`^send_timing trace=a1b2c3d4e5f60718 phase=input_written elapsed_ms=\d+ ok=false$`).MatchString(lines[1]) {
		t.Errorf("logged %q", lines)
	}
}
