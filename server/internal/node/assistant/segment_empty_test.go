package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/rpc"
)

type emptySegmentFake struct {
	agent, runtime string
	err            error
	asked          *int
}

func (f emptySegmentFake) SegmentRuntime(launcher string) bool { return launcher == f.runtime }
func (f emptySegmentFake) SegmentAgent(context.Context, string) (string, error) {
	if f.asked != nil {
		*f.asked++
	}
	return f.agent, f.err
}

func TestEmptySegment(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		agent                 string
		empty, retired, there bool // there: a connected runtime runs the launcher
		known, reopens        bool
		code                  string
	}{
		{name: "claude", agent: "claude", empty: true, known: true, reopens: true},
		{name: "retired claude", agent: "claude", empty: true, retired: true, known: true},
		{name: "codex", agent: "codex", empty: true, known: true, code: "missing_generation"},
		{name: "another agent", agent: "agy", empty: true},
		{name: "a runtime's", agent: "claude", empty: true, there: true},
		{name: "has had a message", agent: "claude"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := emptySegmentFake{agent: tc.agent}
			if tc.there {
				d.runtime = "team"
			}
			s := emptyState(tc.empty, tc.retired)
			known, err := EmptySegmentResumable(t.Context(), d, s)
			code := ""
			if err != nil {
				code, _, _ = onWire(err)
			}
			if reopens, unsure := EmptySegmentReopens(t.Context(), d, s); known != tc.known || code != tc.code || reopens != tc.reopens || unsure != nil {
				t.Fatalf("known %v (%q), reopens %v (%v)", known, code, reopens, unsure)
			}
		})
	}
}

const probeWords = `launcher "team" probe did not answer; refusing to start a session`

func emptyState(waiting, retired bool) EmptySegment {
	return EmptySegment{launcher: "team", waiting: waiting, retired: retired}
}

// onWire is err as another process reads it (rpc.Peer): its code, words and data.
func onWire(err error) (code, message, data string) {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code, re.Message, string(re.Data)
	}
	return "", err.Error(), ""
}

// An engine that can't be told now is neither a yes nor a no, also when a name comes with the error.
func TestEmptySegmentLauncherUnidentified(t *testing.T) {
	failed := func(cause error) error {
		return nodekit.PreparationFailed(fmt.Errorf(probeWords+": %w", cause))
	}
	timedOut := errors.Join(context.DeadlineExceeded, errors.New("signal: killed"))
	for _, tc := range []struct {
		name string
		err  error
		data string // what a refused send still says of delivery
	}{
		{"the shell exits", failed(errors.New("exit status 23")), ""},
		{"the launcher list is not here yet", failed(nodekit.NotReady(errors.New("no agent seen"))), `{"delivered":"none","retryable":true}`},
		{"a shared probe runs out of its own time", failed(timedOut), `{"delivered":"none","retryable":true}`},
		{"another code", &rpc.Error{Code: "conversation_deleted", Message: probeWords}, ""},
	} {
		for _, agent := range []string{"", "claude", "codex"} {
			t.Run(tc.name+", named "+agent, func(t *testing.T) {
				d := emptySegmentFake{agent: agent, err: tc.err}
				known, err := EmptySegmentResumable(t.Context(), d, emptyState(true, false))
				if known || err == nil {
					t.Fatalf("resumable: known %v, %v", known, err)
				}
				code, words, data := onWire(err)
				if code != CodeSegmentLauncherUnidentified || data != tc.data {
					t.Errorf("resumable says %q %s, want data %s", code, data, tc.data)
				}
				reopens, unsure := EmptySegmentReopens(t.Context(), d, emptyState(true, false))
				if reopens || unsure == nil {
					t.Fatalf("reopens %v, %v", reopens, unsure)
				}
				asked, askedWords, askedData := onWire(unsure)
				if asked != CodeSegmentLauncherUnidentified || askedData != "" {
					t.Errorf("reopens says %q %s", asked, askedData)
				}
				for _, said := range []string{words, askedWords, err.Error(), unsure.Error()} {
					for _, inner := range []string{"team", "probe", "exit status", "signal", "deadline", "agent seen"} {
						if strings.Contains(said, inner) {
							t.Errorf("%q passes on %q", said, inner)
						}
					}
				}
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(unsure, context.DeadlineExceeded) {
					t.Error("the probe's time limit reads as the caller's")
				}
			})
		}
	}
}

// An external adapter's refusal is its own; the words wrapped around it are not passed on.
func TestEmptySegmentKeepsAnAdapterRefusal(t *testing.T) {
	refused := &rpc.Error{Code: "adapter_target_not_found", Message: "not found", Data: json.RawMessage(`{"delivered":"none"}`)}
	known, err := EmptySegmentResumable(t.Context(), emptySegmentFake{err: fmt.Errorf(probeWords+": %w", refused)}, emptyState(true, false))
	if known || err != error(refused) {
		t.Fatalf("known %v, %v", known, err)
	}
}

// The caller's own end is said as that, and before anything else that knows the conversation, also when the engine was
// told: a launcher known without a probe is named whatever became of the caller.
func TestEmptySegmentCallerEnded(t *testing.T) {
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	late, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer stop()
	for ctx, want := range map[context.Context]struct {
		cause error
		data  string
	}{
		cancelled: {context.Canceled, `{"delivered":"none","retryable":false}`},
		late:      {context.DeadlineExceeded, `{"delivered":"none","retryable":true,"stage":"preparation_timeout"}`},
	} {
		for _, d := range []emptySegmentFake{
			{agent: "claude"},
			{agent: "codex"},
			{agent: "agy"},
			{agent: "claude", err: fmt.Errorf(probeWords+": %w", ctx.Err())},
			{err: errors.New(probeWords)},
		} {
			t.Run(fmt.Sprintf("%v, named %q, failed %t", want.cause, d.agent, d.err != nil), func(t *testing.T) {
				known, err := EmptySegmentResumable(ctx, d, emptyState(true, false))
				if !known || err == nil {
					t.Fatalf("resumable: known %v, %v", known, err)
				}
				if code, words, data := onWire(err); !errors.Is(err, want.cause) || code != devicewire.CodeDeadline || data != want.data || strings.Contains(words, "team") {
					t.Errorf("resumable: %v (%s %s)", err, code, data)
				}
				if reopens, err := EmptySegmentReopens(ctx, d, emptyState(true, false)); reopens || err != want.cause {
					t.Errorf("reopens %v, %v; want %v", reopens, err, want.cause)
				}
			})
		}
	}
}

// Where the answer does not depend on the launcher, it is not asked for, and is the same for a caller that has ended.
func TestEmptySegmentDecidedWithoutTheLauncher(t *testing.T) {
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	asked := 0
	d := emptySegmentFake{agent: "claude", err: errors.New(probeWords), asked: &asked}
	connected := d
	connected.runtime = "team"
	for _, ctx := range []context.Context{t.Context(), ended} {
		for _, tc := range []struct {
			name string
			d    emptySegmentFake
			s    EmptySegment
		}{
			{"has had a message", d, emptyState(false, false)},
			{"a connected runtime's", connected, emptyState(true, false)},
		} {
			if known, err := EmptySegmentResumable(ctx, tc.d, tc.s); known || err != nil {
				t.Errorf("%s (caller: %v): resumable: known %v, %v", tc.name, ctx.Err(), known, err)
			}
			if reopens, err := EmptySegmentReopens(ctx, tc.d, tc.s); reopens || err != nil {
				t.Errorf("%s (caller: %v): reopens %v, %v", tc.name, ctx.Err(), reopens, err)
			}
		}
		if reopens, err := EmptySegmentReopens(ctx, d, emptyState(true, true)); reopens || err != nil {
			t.Errorf("retired (caller: %v): reopens %v, %v", ctx.Err(), reopens, err)
		}
	}
	if asked != 0 {
		t.Errorf("asked for the launcher %d times", asked)
	}
}
