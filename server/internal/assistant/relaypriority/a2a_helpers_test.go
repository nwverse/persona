package relaypriority

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestWakeBookConcurrentSafety(t *testing.T) {
	var book WakeBook
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	target := [2]string{"mac", "asst-1"}

	var wg sync.WaitGroup
	var succeededMu sync.Mutex
	succeeded := 0
	for i := range 16 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			now := t0.Add(time.Duration(idx%4) * time.Second)
			ok, _ := book.Begin(target, "sender-1", now, 15*time.Second, 10*time.Minute, 6, 10)
			if ok {
				succeededMu.Lock()
				succeeded++
				succeededMu.Unlock()
				book.Finish(target, "sender-1", now, false)
			}
			_ = book.IsInFlight(target)
			_ = book.IsCoalesced(target, now, 15*time.Second)
			_, _ = book.CheckRate(target, "sender-1", now, 10*time.Minute, 6, 10)
		}(i)
	}
	wg.Wait()
	if succeeded != 1 {
		t.Fatalf("coalescing allowed %d concurrent wakes within window, want 1", succeeded)
	}
}

func TestCountDirectionTurns(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	sent := map[[2]string][]time.Time{
		{"a", "b"}: {t0.Add(time.Minute), t0.Add(3 * time.Minute)},
		{"b", "a"}: {t0.Add(2 * time.Minute), t0.Add(4 * time.Minute)},
	}
	if got := CountDirectionTurns("a", "b", t0.Add(5*time.Minute), time.Hour, nil, sent); got != 4 {
		t.Fatalf("CountDirectionTurns = %d, want 4", got)
	}
	// Owner speaking at t0+3m30s resets earlier turns.
	rounds := map[string]time.Time{"b": t0.Add(3*time.Minute + 30*time.Second)}
	if got := CountDirectionTurns("a", "b", t0.Add(5*time.Minute), time.Hour, rounds, sent); got != 1 {
		t.Fatalf("CountDirectionTurns after owner spoke = %d, want 1", got)
	}
}

func TestResolveLaunchPermissionModeAndListParams(t *testing.T) {
	sentinel := errors.New("invalid")
	if got, err := ResolveLaunchPermissionMode("plan", false, "", "s1", "", sentinel); err != nil || got != "plan" {
		t.Fatalf("plan mode = (%q, %v), want (plan, nil)", got, err)
	}
	if _, err := ResolveLaunchPermissionMode("bypassPermissions", true, "s1", "s1", "prompting", sentinel); !errors.Is(err, sentinel) {
		t.Fatalf("prompting requesting bypass = %v, want invalid", err)
	}
	if got, err := ResolveLaunchPermissionMode("bypassPermissions", true, "s1", "s1", "bypass", sentinel); err != nil || got != "bypassPermissions" {
		t.Fatalf("bypass requesting bypass = (%q, %v), want (bypassPermissions, nil)", got, err)
	}
	if limit, state, err := ParseA2AListParams(0, "", "TASK_STATE_WORKING", sentinel); err != nil || limit != 50 || state != "working" {
		t.Fatalf("ParseA2AListParams = (%d, %q, %v), want (50, working, nil)", limit, state, err)
	}
	if _, _, err := ParseA2AListParams(101, "", "", sentinel); !errors.Is(err, sentinel) {
		t.Fatalf("ParseA2AListParams(101) = %v, want invalid", err)
	}
}

func TestValidateA2ALaunchParams(t *testing.T) {
	errInv := errors.New("invalid")
	errUnavail := errors.New("unavailable")

	cwd, perm, err := ValidateA2ALaunchParams("caller-1", "box", "", "", "~/projects/app", " plan ", "box", "/home/me", true, errInv, errUnavail)
	if err != nil || cwd != "/home/me/projects/app" || perm != "plan" {
		t.Fatalf("valid tilde launch = (%q, %q, %v), want (/home/me/projects/app, plan, nil)", cwd, perm, err)
	}

	cases := []struct {
		name     string
		caller   string
		machine  string
		session  string
		ctxID    string
		cwd      string
		resolved string
		allowed  bool
		wantErr  error
	}{
		{"empty_caller", "", "box", "", "", "/code/app", "box", true, errInv},
		{"target_session_with_cwd", "caller-1", "box", "sess-1", "", "/code/app", "box", true, errInv},
		{"context_id_with_cwd", "caller-1", "box", "", "ctx-1", "/code/app", "box", true, errInv},
		{"missing_machine", "caller-1", "", "", "", "/code/app", "", false, errUnavail},
		{"machine_name_mismatch", "caller-1", "Box Display", "", "", "/code/app", "box", true, errUnavail},
		{"machine_disallowed", "caller-1", "box", "", "", "/code/app", "box", false, errUnavail},
		{"blank_cwd", "caller-1", "box", "", "", "   ", "box", true, errUnavail},
		{"control_char_cwd", "caller-1", "box", "", "", "/code/\x00app", "box", true, errUnavail},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := ValidateA2ALaunchParams(tc.caller, tc.machine, tc.session, tc.ctxID, tc.cwd, "", tc.resolved, "/home/me", tc.allowed, errInv, errUnavail); !errors.Is(err, tc.wantErr) {
				t.Fatalf("ValidateA2ALaunchParams(%s) err = %v, want %v", tc.name, err, tc.wantErr)
			}
		})
	}
}

func TestA2AIdleRejectsRunningCompaction(t *testing.T) {
	base := proto.Session{SessionID: "s1", Status: proto.StatusIdle}
	if !A2AIdle(base) {
		t.Fatal("plain idle session should be A2AIdle")
	}
	compacting := base
	compacting.Compaction = &proto.Compaction{State: proto.CompactionRunning}
	if A2AIdle(compacting) {
		t.Fatal("session with CompactionRunning must not be A2AIdle")
	}
	done := base
	done.Status = proto.StatusDone
	done.Compaction = &proto.Compaction{State: proto.CompactionDone}
	if !A2AIdle(done) {
		t.Fatal("settled session after compaction should be A2AIdle")
	}
}

func TestWaitingInRuntimeQueue(t *testing.T) {
	written := func(at ...int) *proto.SessionHierarchy { return &proto.SessionHierarchy{QueuedUnconfirmed: at} }
	for _, tc := range []struct {
		name    string
		queued  []string
		relayed uint16
		h       *proto.SessionHierarchy
		want    int
		idle    bool
	}{
		{name: "empty", idle: true},
		{name: "waiting", queued: []string{"a", "b"}, want: 2},
		{name: "written, not confirmed", queued: []string{"a"}, h: written(0), idle: true},
		{name: "one written, one waiting", queued: []string{"a", "b"}, h: written(0), want: 1},
		{name: "a relayed one still counts for A2A", queued: []string{"a", "relayed"}, relayed: 1, h: written(0)},
		{name: "positions outside the runtime's own part", queued: []string{"a", "relayed"}, relayed: 1, h: written(0, 0, 1, 7, -1)},
		{name: "relayed only", queued: []string{"relayed"}, relayed: 1},
		{name: "list cut away", relayed: 3, h: written(0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := proto.Session{Status: proto.StatusIdle, Queued: tc.queued, QueuedRelayed: tc.relayed, Hierarchy: tc.h}
			if got := WaitingInRuntimeQueue(c); got != tc.want {
				t.Errorf("WaitingInRuntimeQueue = %d, want %d", got, tc.want)
			}
			if got := A2AIdle(c); got != tc.idle {
				t.Errorf("A2AIdle = %t, want %t", got, tc.idle)
			}
		})
	}
}

// Whatever the row says, a message that still waits holds the queue, and one already written never does.
func TestWaitingInRuntimeQueueProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		queued := rapid.SliceOfN(rapid.StringN(0, 3, -1), 0, 6).Draw(t, "queued")
		relayed := rapid.Uint16Range(0, 8).Draw(t, "relayed")
		written := rapid.SliceOfN(rapid.IntRange(-2, 8), 0, 8).Draw(t, "written")
		c := proto.Session{Status: proto.StatusIdle, Queued: queued, QueuedRelayed: relayed, Hierarchy: &proto.SessionHierarchy{QueuedUnconfirmed: written}}

		own := max(0, len(queued)-int(relayed))
		want := 0
		for i := range own {
			if !slices.Contains(written, i) {
				want++
			}
		}
		if got := WaitingInRuntimeQueue(c); got != want {
			t.Fatalf("WaitingInRuntimeQueue = %d, want %d of the runtime's own %d", got, want, own)
		}
		if got := A2AIdle(c); got != (want == 0 && relayed == 0) {
			t.Fatalf("A2AIdle = %t with %d waiting and %d relayed", got, want, relayed)
		}
		c.Hierarchy = nil
		if got := WaitingInRuntimeQueue(c); got != own {
			t.Fatalf("with nothing unconfirmed %d wait, want all %d", got, own)
		}
	})
}
