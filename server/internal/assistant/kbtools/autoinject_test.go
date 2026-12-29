package kbtools

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/memoryhost"
)

func TestAutoInjectTraceRecordsFirstReasonAndElapsed(t *testing.T) {
	ctx, finish := BeginAutoInject(context.Background())
	NoteAutoInjectReason(ctx, injectTimeout)
	NoteAutoInjectReason(ctx, injectSourceBackoff) // must not overwrite
	finish(nil, 0)

	tr := injectTraceFrom(ctx)
	if got := tr.reasonOr("fallback"); got != injectTimeout {
		t.Fatalf("first reason = %q, want %q", got, injectTimeout)
	}
}

func TestAutoInjectTraceSkipsLogWhenEntriesDelivered(t *testing.T) {
	var logs []string
	_, finish := BeginAutoInject(context.Background())
	finish(func(format string, args ...any) { logs = append(logs, format) }, 3)
	if len(logs) != 0 {
		t.Fatalf("successful injection logged a zero reason: %v", logs)
	}
}

func TestAssemblyGateReasonOrder(t *testing.T) {
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"meeting wins", AssemblyGateReason(true, true, false, false, false, false, false, false), InjectMeetingRoom},
		{"space policy", AssemblyGateReason(false, true, false, false, false, false, false, false), InjectSpacePolicyBlocked},
		{"classification pending", AssemblyGateReason(false, false, false, true, false, false, false, false), InjectTopicUnclassified},
		{"named space", AssemblyGateReason(false, false, true, true, false, true, false, false), InjectSpaceScoped},
		{"not eligible", AssemblyGateReason(false, false, true, false, false, false, false, false), InjectNotEligible},
		{"eligible", AssemblyGateReason(false, false, true, true, false, false, false, false), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Fatalf("got %q, want %q", tc.got, tc.want)
			}
		})
	}
}

func TestClassifyPrimaryReadsDistinguishesEmptyAndBackoff(t *testing.T) {
	ctx := withInjectTrace(context.Background())

	classifyPrimaryReads(ctx, []extmgr.MemorySourceRead{{Extension: "hindsight-memory", Err: memoryhost.ErrSourceBackoff}})
	if got := injectTraceFrom(ctx).reasonOr(""); got != injectSourceBackoff {
		t.Fatalf("backoff reason = %q", got)
	}

	ctx2 := withInjectTrace(context.Background())
	classifyPrimaryReads(ctx2, []extmgr.MemorySourceRead{{
		Extension: "hindsight-memory",
		Pages:     []wire.MemoryEntriesResult{{Tagged: true, Entries: nil}},
	}})
	if got := injectTraceFrom(ctx2).reasonOr(""); got != injectSourceEmpty {
		t.Fatalf("empty healthy read reason = %q, want %q", got, injectSourceEmpty)
	}

	ctx3 := withInjectTrace(context.Background())
	timeoutCtx, cancel := context.WithTimeout(ctx3, time.Millisecond)
	defer cancel()
	<-timeoutCtx.Done()
	classifyPrimaryReads(timeoutCtx, nil)
	if got := injectTraceFrom(timeoutCtx).reasonOr(""); got != injectTimeout {
		t.Fatalf("timeout reason = %q", got)
	}
}

func TestEmitAutoInjectNeverContainsContent(t *testing.T) {
	var line string
	emitAutoInject(func(format string, args ...any) {
		line = strings.TrimSpace(fmt.Sprintf(format, args...))
	}, "source_backoff", 12*time.Millisecond)
	if !strings.Contains(line, "reason=source_backoff") || !strings.Contains(line, "elapsed_ms=12") {
		t.Fatalf("unexpected log line: %q", line)
	}
}
