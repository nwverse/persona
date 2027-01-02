package supervisequeue

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

type pausedSetupStepKind int

const (
	stepFailPausedReason pausedSetupStepKind = iota
	stepFailPausedDirect
	stepFailOrdinarySetup
	stepFailPlainStartFailed
	stepAdvanceShort
	stepAdvancePastUnbroken
	stepRetryNow
	stepResumeNamed
	stepResumeBroad
	stepDelivered
	stepKindCount
)

type pausedSetupMsg struct {
	id         string
	from       string
	tool       string
	mayBeThere bool
	queued     time.Time
}

func (m pausedSetupMsg) sentBy() Sender {
	return SentBy(m.id, m.from, m.tool, m.mayBeThere, m.queued)
}

type pausedSetupOracle struct {
	hasEntry      bool
	code          string
	fails         int
	paused        bool
	until         time.Time
	hasClock      bool
	clockCode     string
	clockWaitsFor string
	clockLast     time.Time
	timerArmed    bool
	ownerNotified map[string]bool
	unpausedBy    bool // true right after RetryNow cleared a paused entry
}

func oracleSetupDelay(base, maxCap time.Duration, fails int) time.Duration {
	if maxCap < base {
		maxCap = base
	}
	if fails < 1 {
		fails = 1
	}
	d := base
	for i := 1; i < fails; i++ {
		if d >= maxCap/2 {
			return maxCap
		}
		d *= 2
	}
	return min(d, maxCap)
}

func runPausedSetupSequence(tb rapid.TB, hits map[string]int, steps []pausedSetupStepKind) {
	const (
		conv    = "conv"
		machine = "box"
		base    = 30 * time.Second
	)
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	queue := []pausedSetupMsg{{id: "m1", from: "lead", tool: "conversation_send", queued: now}}
	doubtedQueue := []pausedSetupMsg{
		{id: "m1", from: "lead", tool: "conversation_send", queued: now},
		{id: "m2", from: "lead", tool: "conversation_send", mayBeThere: true, queued: now},
	}
	queues := map[string][]pausedSetupMsg{conv: queue}

	setup := &SetupTracker{}
	offline := &OfflineTracker{}
	notified := map[string][]string{}
	holds := NewHeldQueues(setup, offline, &notified)

	var mu sync.Mutex
	var callbacks HoldCallbacks
	timers := HoldTimers{}
	defer callbacks.Close(&mu, &timers)

	oracle := pausedSetupOracle{ownerNotified: map[string]bool{}}

	wirePausedReasonErr := &rpc.Error{
		Code:    assistantwire.CodeAssistantStartFailed,
		Message: "Codex home mismatch",
		Data:    json.RawMessage(`{"reason":"codex_home_mismatch","delivered":"none","retryable":false}`),
	}
	wirePausedDirectErr := &rpc.Error{
		Code:    assistantwire.CodeCodexHomeMismatch,
		Message: "Codex home mismatch",
		Data:    json.RawMessage(`{"delivered":"none","retryable":false}`),
	}
	ordinarySetupErr := &rpc.Error{
		Code:    proto.CodeLauncherMissing,
		Message: "launcher missing",
		Data:    json.RawMessage(`{"delivered":"none"}`),
	}
	plainStartFailedErr := &rpc.Error{
		Code:    assistantwire.CodeAssistantStartFailed,
		Message: "process failed to start",
		Data:    json.RawMessage(`{"delivered":"none"}`),
	}

	assertInvariants := func(stepIdx int, kind pausedSetupStepKind) {
		if got := setup.Paused(conv); got != oracle.paused {
			tb.Fatalf("step %d (%d): setup.Paused = %v, want %v", stepIdx, kind, got, oracle.paused)
		}
		entry, hasEntry := setup.entries[conv]
		if hasEntry != oracle.hasEntry {
			tb.Fatalf("step %d (%d): hasEntry = %v, want %v (entry=%+v)", stepIdx, kind, hasEntry, oracle.hasEntry, entry)
		}
		if oracle.hasEntry {
			if entry.code != oracle.code || entry.fails != oracle.fails || entry.paused != oracle.paused {
				tb.Fatalf("step %d (%d): entry=%+v, want code=%q fails=%d paused=%v",
					stepIdx, kind, entry, oracle.code, oracle.fails, oracle.paused)
			}
			if oracle.paused {
				if !entry.until.IsZero() {
					tb.Fatalf("step %d (%d): paused entry has non-zero until=%v", stepIdx, kind, entry.until)
				}
				if got := setup.Remaining(conv, now); got != PausedWait {
					tb.Fatalf("step %d (%d): paused Remaining = %v, want PausedWait", stepIdx, kind, got)
				}
				if got := setup.RemainingForRelay(conv, now, false); got != PausedWait {
					tb.Fatalf("step %d (%d): paused RemainingForRelay(false) = %v, want PausedWait", stepIdx, kind, got)
				}
				if got := setup.RemainingForRelay(conv, now, true); got != PausedWait {
					tb.Fatalf("step %d (%d): paused RemainingForRelay(true) = %v, want PausedWait", stepIdx, kind, got)
				}
			} else {
				if !entry.until.Equal(oracle.until) {
					tb.Fatalf("step %d (%d): entry.until = %v, want %v", stepIdx, kind, entry.until, oracle.until)
				}
				wantRem := time.Duration(0)
				if !oracle.until.IsZero() {
					if d := oracle.until.Sub(now); d > 0 {
						wantRem = d
					}
				}
				if got := setup.Remaining(conv, now); got != wantRem {
					tb.Fatalf("step %d (%d): Remaining = %v, want %v", stepIdx, kind, got, wantRem)
				}
			}
		} else if got := setup.Remaining(conv, now); got != 0 {
			tb.Fatalf("step %d (%d): untracked Remaining = %v, want 0", stepIdx, kind, got)
		}

		mu.Lock()
		armed := timers[conv] != nil
		mu.Unlock()
		if armed != oracle.timerArmed {
			tb.Fatalf("step %d (%d): timer armed = %v, want %v", stepIdx, kind, armed, oracle.timerArmed)
		}
		if oracle.paused && armed {
			tb.Fatalf("step %d (%d): paused hold must never keep a scheduled timer", stepIdx, kind)
		}

		wantOnlyChange := oracle.hasClock && oracle.clockWaitsFor != waitsPassing &&
			(oracle.paused || now.Sub(oracle.clockLast) <= unbroken)
		if got := OnlyChangeHelps(holds, conv, queue, pausedSetupMsg.sentBy, now); got != wantOnlyChange {
			tb.Fatalf("step %d (%d): OnlyChangeHelps = %v, want %v (paused=%v clockLast=%v now=%v waitsFor=%q)",
				stepIdx, kind, got, wantOnlyChange, oracle.paused, oracle.clockLast, now, oracle.clockWaitsFor)
		}
		if OnlyChangeHelps(holds, conv, doubtedQueue, pausedSetupMsg.sentBy, now) {
			tb.Fatalf("step %d (%d): OnlyChangeHelps must stay false when any message mayBeThere", stepIdx, kind)
		}

		wantBehind := oracle.hasClock && PaceOf(oracle.clockCode).together &&
			(oracle.paused || now.Sub(oracle.clockLast) <= unbroken)
		behind := holds.Behind(conv, "probe", now, func() {})
		if (behind != "") != wantBehind {
			tb.Fatalf("step %d (%d): Behind = %q, want non-empty=%v", stepIdx, kind, behind, wantBehind)
		}
		if wantBehind && !strings.Contains(behind, "("+oracle.clockCode+")") {
			tb.Fatalf("step %d (%d): Behind = %q, want code (%s)", stepIdx, kind, behind, oracle.clockCode)
		}
	}

	recordPaused := func(stepIdx int, kind pausedSetupStepKind, err error, branch string) {
		raw, coded := ErrorCode(err)
		if got := ClassifyRelayFailure(err, raw, coded, "switching", assistantwire.CodeMachineOffline, assistantwire.CodeNodeClosed); got != FailureSetup {
			tb.Fatalf("step %d: paused failure classified as %d, want FailureSetup", stepIdx, got)
		}
		if !SendNotTaken(err, FailureSetup, raw, assistantwire.CodeMachineOffline) {
			tb.Fatalf("step %d: paused failure SendNotTaken=false", stepIdx)
		}
		if got := HeldCode(err); got != assistantwire.CodeCodexHomeMismatch || !PausedSetupCode(got) {
			tb.Fatalf("step %d: HeldCode=%q, want paused %q", stepIdx, got, assistantwire.CodeCodexHomeMismatch)
		}
		if got := SetupErrorCode(err); got != assistantwire.CodeCodexHomeMismatch {
			tb.Fatalf("step %d: SetupErrorCode=%q, want %q", stepIdx, got, assistantwire.CodeCodexHomeMismatch)
		}

		hadTimer := oracle.timerArmed
		wasUnpausedByRetry := oracle.unpausedBy
		staleMarks := oracle.hasClock && now.Sub(oracle.clockLast) > waitEnd
		if staleMarks {
			oracle.ownerNotified = map[string]bool{}
		}
		wantOwner := !oracle.ownerNotified[assistantwire.CodeCodexHomeMismatch]

		failed := RecordFailed(holds, conv, conv, machine, machine, queue[0].sentBy(), err, queues, pausedSetupMsg.sentBy, base, now)
		wait, _, _ := failed.Retry(base)
		if wait != PausedWait {
			tb.Fatalf("step %d: paused Retry wait = %v, want PausedWait", stepIdx, wait)
		}
		if failed.owner != wantOwner {
			tb.Fatalf("step %d: paused owner notify = %v, want %v", stepIdx, failed.owner, wantOwner)
		}
		mu.Lock()
		callbacks.ScheduleLocked(&mu, timers, conv, wait, func() {
			tb.Fatalf("step %d: paused hold timer must never fire", stepIdx)
		})
		mu.Unlock()

		if oracle.hasEntry && oracle.code == assistantwire.CodeCodexHomeMismatch {
			oracle.fails++
		} else {
			oracle.code = assistantwire.CodeCodexHomeMismatch
			oracle.fails = 1
		}
		oracle.hasEntry = true
		oracle.paused = true
		oracle.until = time.Time{}
		oracle.hasClock = true
		oracle.clockCode = assistantwire.CodeCodexHomeMismatch
		oracle.clockWaitsFor = assistantwire.CodeCodexHomeMismatch
		oracle.clockLast = now
		oracle.timerArmed = false
		oracle.ownerNotified[assistantwire.CodeCodexHomeMismatch] = true
		oracle.unpausedBy = false

		assertInvariants(stepIdx, kind)
		hits[branch]++
		if hadTimer {
			hits["paused_disarms_timer"]++
		}
		if wasUnpausedByRetry && !staleMarks && !failed.owner {
			hits["repause_after_retry_now"]++
		}
	}

	for i, kind := range steps {
		switch kind {
		case stepFailPausedReason:
			recordPaused(i, kind, wirePausedReasonErr, "paused_by_reason")

		case stepFailPausedDirect:
			recordPaused(i, kind, wirePausedDirectErr, "paused_by_direct_code")

		case stepFailOrdinarySetup:
			wasPaused := oracle.paused
			raw, coded := ErrorCode(ordinarySetupErr)
			if got := ClassifyRelayFailure(ordinarySetupErr, raw, coded, "switching", assistantwire.CodeMachineOffline, assistantwire.CodeNodeClosed); got != FailureSetup {
				tb.Fatalf("step %d: ordinary setup classified as %d, want FailureSetup", i, got)
			}
			if oracle.hasClock && now.Sub(oracle.clockLast) > waitEnd {
				oracle.ownerNotified = map[string]bool{}
			}
			failed := RecordFailed(holds, conv, conv, machine, machine, queue[0].sentBy(), ordinarySetupErr, queues, pausedSetupMsg.sentBy, base, now)
			wait, _, _ := failed.Retry(base)
			if oracle.hasEntry && oracle.code == proto.CodeLauncherMissing {
				oracle.fails++
			} else {
				oracle.code = proto.CodeLauncherMissing
				oracle.fails = 1
			}
			wantDelay := oracleSetupDelay(base, SetupBackoffMax, oracle.fails)
			if wait != wantDelay {
				tb.Fatalf("step %d: ordinary setup wait = %v, want %v", i, wait, wantDelay)
			}
			mu.Lock()
			callbacks.ScheduleLocked(&mu, timers, conv, wait, func() {})
			mu.Unlock()

			oracle.hasEntry = true
			oracle.paused = false
			oracle.until = now.Add(wantDelay)
			oracle.hasClock = true
			oracle.clockCode = proto.CodeLauncherMissing
			oracle.clockWaitsFor = proto.CodeLauncherMissing
			oracle.clockLast = now
			oracle.timerArmed = true
			oracle.ownerNotified[proto.CodeLauncherMissing] = true
			oracle.unpausedBy = false

			assertInvariants(i, kind)
			hits["ordinary_setup_backoff"]++
			if wasPaused {
				hits["ordinary_replaces_paused"]++
			}

		case stepFailPlainStartFailed:
			raw, coded := ErrorCode(plainStartFailedErr)
			if got := ClassifyRelayFailure(plainStartFailedErr, raw, coded, "switching", assistantwire.CodeMachineOffline, assistantwire.CodeNodeClosed); got != FailureNotNow {
				tb.Fatalf("step %d: plain assistant_start_failed classified as %d, want FailureNotNow", i, got)
			}
			if got := HeldCode(plainStartFailedErr); got != assistantwire.CodeAssistantStartFailed || PausedSetupCode(got) {
				tb.Fatalf("step %d: plain assistant_start_failed HeldCode=%q", i, got)
			}
			if oracle.hasClock && now.Sub(oracle.clockLast) > waitEnd {
				oracle.ownerNotified = map[string]bool{}
			}
			failed := RecordFailed(holds, conv, conv, machine, machine, queue[0].sentBy(), plainStartFailedErr, queues, pausedSetupMsg.sentBy, base, now)
			wait, _, _ := failed.Retry(base)
			if wait >= PausedWait {
				tb.Fatalf("step %d: plain assistant_start_failed returned PausedWait", i)
			}
			oracle.hasClock = true
			oracle.clockCode = assistantwire.CodeAssistantStartFailed
			oracle.clockWaitsFor = waitsPassing
			oracle.clockLast = now
			oracle.unpausedBy = false

			assertInvariants(i, kind)
			hits["plain_start_failed_not_paused"]++

		case stepAdvanceShort:
			now = now.Add(20 * time.Minute)
			assertInvariants(i, kind)

		case stepAdvancePastUnbroken:
			now = now.Add(4 * time.Hour)
			assertInvariants(i, kind)
			if oracle.hasClock && oracle.clockWaitsFor != waitsPassing && now.Sub(oracle.clockLast) > unbroken {
				if oracle.paused {
					hits["paused_allows_switch_past_3h"]++
				} else {
					hits["ordinary_expires_past_3h"]++
				}
			}

		case stepRetryNow:
			wasPaused := oracle.paused
			holds.RetryNow(conv)
			if oracle.hasEntry {
				oracle.until = time.Time{}
				oracle.fails = 0
				oracle.paused = false
			}
			oracle.unpausedBy = wasPaused
			assertInvariants(i, kind)
			if wasPaused {
				hits["retry_now_unpauses"]++
			}

		case stepResumeNamed:
			wasPaused := oracle.paused
			convs, _, _ := holds.Resume(conv, machine, func(a, b string) bool { return a == b })
			if !slices.Contains(convs, conv) {
				tb.Fatalf("step %d: Resume(%q) did not return %q: %v", i, conv, conv, convs)
			}
			mu.Lock()
			timers.StopLocked(conv)
			mu.Unlock()
			oracle.hasEntry = false
			oracle.code = ""
			oracle.fails = 0
			oracle.paused = false
			oracle.until = time.Time{}
			oracle.hasClock = false
			oracle.clockCode = ""
			oracle.clockWaitsFor = ""
			oracle.clockLast = time.Time{}
			oracle.timerArmed = false
			oracle.ownerNotified = map[string]bool{}
			oracle.unpausedBy = false

			assertInvariants(i, kind)
			if wasPaused {
				hits["resume_clears_pause"]++
			}

		case stepResumeBroad:
			wasPaused := oracle.paused
			convs, _, _ := holds.Resume("", machine, func(a, b string) bool { return a == b })
			if oracle.hasEntry && !Passes(oracle.code) && !slices.Contains(convs, conv) {
				tb.Fatalf("step %d: broad Resume(%q) did not clear %q (%q): %v", i, machine, conv, oracle.code, convs)
			}
			if oracle.hasEntry && !Passes(oracle.code) {
				oracle.hasEntry = false
				oracle.code = ""
				oracle.fails = 0
				oracle.paused = false
				oracle.until = time.Time{}
			}
			oracle.unpausedBy = false
			assertInvariants(i, kind)
			if wasPaused {
				hits["broad_resume_clears_entry"]++
			}

		case stepDelivered:
			wasPaused := oracle.paused
			Took(holds, conv, "m1", queue, pausedSetupMsg.sentBy, false)
			mu.Lock()
			timers.StopLocked(conv)
			mu.Unlock()
			oracle.hasEntry = false
			oracle.code = ""
			oracle.fails = 0
			oracle.paused = false
			oracle.until = time.Time{}
			oracle.hasClock = false
			oracle.clockCode = ""
			oracle.clockWaitsFor = ""
			oracle.clockLast = time.Time{}
			oracle.timerArmed = false
			oracle.ownerNotified = map[string]bool{}
			oracle.unpausedBy = false

			assertInvariants(i, kind)
			if wasPaused {
				hits["delivered_after_pause"]++
			}
		}
	}
}

func TestRapidPausedSetupTransitions(t *testing.T) {
	required := []string{
		"paused_by_reason",
		"paused_by_direct_code",
		"paused_disarms_timer",
		"ordinary_setup_backoff",
		"ordinary_replaces_paused",
		"plain_start_failed_not_paused",
		"paused_allows_switch_past_3h",
		"ordinary_expires_past_3h",
		"retry_now_unpauses",
		"repause_after_retry_now",
		"resume_clears_pause",
		"broad_resume_clears_entry",
		"delivered_after_pause",
	}

	// Deterministic witnesses covering every critical transition and invariant.
	witnesses := [][]pausedSetupStepKind{
		{
			stepFailOrdinarySetup,
			stepAdvanceShort,
			stepFailPausedReason,    // disarms armed ordinary timer + pauses via reason
			stepAdvancePastUnbroken, // >3h while paused: OnlyChangeHelps & Behind stay true
			stepRetryNow,            // clears paused
			stepFailPausedDirect,    // re-pauses via direct code without duplicate owner push
			stepResumeNamed,         // setup/segment change clears pause and clock
			stepFailPausedReason,    // fresh notice after Resume
			stepDelivered,           // delivery clears pause completely
		},
		{
			stepFailPausedDirect,
			stepFailOrdinarySetup,   // ordinary setup replaces pause and arms backoff timer
			stepAdvancePastUnbroken, // >3h on ordinary setup expires OnlyChangeHelps & Behind
			stepFailPlainStartFailed,
			stepFailPausedReason,
			stepResumeBroad, // broad setup change clears paused entry on machine
		},
	}

	witnessHits := map[string]int{}
	for _, seq := range witnesses {
		runPausedSetupSequence(t, witnessHits, seq)
	}

	// Virtual-time check proving a paused hold fires zero callbacks even across 48 hours.
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var callbacks HoldCallbacks
		timers := HoldTimers{}
		fired := 0
		mu.Lock()
		callbacks.ScheduleLocked(&mu, timers, "conv", 30*time.Second, func() { fired++ })
		callbacks.ScheduleLocked(&mu, timers, "conv", PausedWait, func() { fired++ })
		mu.Unlock()
		<-time.After(48 * time.Hour)
		synctest.Wait()
		if fired != 0 {
			t.Fatalf("paused hold fired %d timer callbacks over 48h, want 0", fired)
		}
		callbacks.Close(&mu, &timers)
	})

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(8, 28).Draw(rt, "steps")
		seq := make([]pausedSetupStepKind, n)
		for i := range seq {
			seq[i] = pausedSetupStepKind(rapid.IntRange(0, int(stepKindCount)-1).Draw(rt, "action"))
		}
		runPausedSetupSequence(rt, genHits, seq)
	})

	// The deterministic witnesses must reach every branch, and so must the generator, which draws fewer examples under -short.
	requireHits := func(source string, hits map[string]int) {
		missing := slices.DeleteFunc(slices.Clone(required), func(name string) bool { return hits[name] > 0 })
		if len(missing) > 0 {
			t.Fatalf("%s branches never executed: %v (all hits: %v)", source, missing, hits)
		}
	}
	requireHits("deterministic witness", witnessHits)
	if !testing.Short() {
		requireHits("generator", genHits)
	}
}
