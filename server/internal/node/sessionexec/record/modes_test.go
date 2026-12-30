package record

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestReadonlyWriteMode(t *testing.T) {
	tests := []struct {
		name     string
		dispatch bool
		enforced bool
		mode     string
		want     string
	}{
		{name: "not bound keeps mode", mode: proto.ModeBypass, want: proto.ModeBypass},
		{name: "dispatch default allowed", dispatch: true, mode: proto.ModeDefault, want: proto.ModeDefault},
		{name: "enforced plan allowed", enforced: true, mode: proto.ModePlan, want: proto.ModePlan},
		{name: "dispatch bypass dropped", dispatch: true, mode: proto.ModeBypass, want: ""},
		{name: "enforced accept edits dropped", enforced: true, mode: "acceptEdits", want: ""},
		{name: "empty stays empty", dispatch: true, mode: "", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReadonlyWriteMode(tc.dispatch, tc.enforced, tc.mode); got != tc.want {
				t.Fatalf("ReadonlyWriteMode(%q) = %q, want %q", tc.mode, got, tc.want)
			}
		})
	}
}

func TestPreserveOrClearPlanThen(t *testing.T) {
	t.Run("preserve_on_plan_and_clear_on_nonplan", func(t *testing.T) {
		got, changed := PreserveOrClearPlanThen(proto.ModeBypass, "", "", proto.ModePlan, false)
		if !changed || got != proto.ModeBypass {
			t.Fatalf("PreserveOrClearPlanThen(bypass->plan) = (%q, %v), want (%q, true)", got, changed, proto.ModeBypass)
		}
		got, changed = PreserveOrClearPlanThen("", "", "acceptEdits", proto.ModePlan, false)
		if !changed || got != "acceptEdits" {
			t.Fatalf("PreserveOrClearPlanThen(fallback acceptEdits->plan) = (%q, %v)", got, changed)
		}
		got, changed = PreserveOrClearPlanThen(proto.ModePlan, proto.ModeBypass, "", "acceptEdits", false)
		if !changed || got != "" {
			t.Fatalf("PreserveOrClearPlanThen(plan->acceptEdits) = (%q, %v), want empty clear", got, changed)
		}
		got, changed = PreserveOrClearPlanThen("", proto.ModeBypass, proto.ModePlan, "acceptEdits", false)
		if !changed || got != "" {
			t.Fatalf("PreserveOrClearPlanThen(fallback plan->acceptEdits) = (%q, %v), want empty clear", got, changed)
		}
	})

	t.Run("readonly", func(t *testing.T) {
		if got, changed := PreserveOrClearPlanThen(proto.ModeBypass, "", "", proto.ModePlan, true); changed || got != "" {
			t.Fatalf("PreserveOrClearPlanThen(readonly) = (%q, %v)", got, changed)
		}
	})
}

func TestEnterPlanState(t *testing.T) {
	then, self, changed := EnterPlanState(proto.ModeBypass, "", "", false, false)
	if !changed || !self || then != proto.ModeBypass {
		t.Fatalf("EnterPlanState(bypass) = (%q, %v, %v), want (%q, true, true)", then, self, changed, proto.ModeBypass)
	}
	then, self, changed = EnterPlanState(proto.ModePlan, "", proto.ModePlan, false, false)
	if changed || self || then != "" {
		t.Fatalf("EnterPlanState(already plan) = (%q, %v, %v), want (\"\", false, false)", then, self, changed)
	}
}

func TestClaudeStartModeAndBackfill(t *testing.T) {
	for _, in := range []string{"", "plan", "default", "acceptEdits", "auto", "bypassPermissions"} {
		if got := ClaudeStartMode(in, true); got != "default" {
			t.Fatalf("ClaudeStartMode(%q, true) = %q, want default", in, got)
		}
		if got := StoredClaudeMode(in, true); got != "plan" {
			t.Fatalf("StoredClaudeMode(%q, true) = %q, want plan", in, got)
		}
	}
	if got := ClaudeStartMode("plan", false); got != "plan" {
		t.Fatalf("ClaudeStartMode(plan, false) = %q, want plan", got)
	}
	if got := BackfillClaudeMode("plan", true, true, true); got != "default" {
		t.Fatalf("BackfillClaudeMode(plan, explicit, ro) = %q, want default", got)
	}
	if got := BackfillClaudeMode("", false, true, true); got != "default" {
		t.Fatalf("BackfillClaudeMode('', !explicit, ro) = %q, want default", got)
	}
	if got := BackfillClaudeMode("plan", true, false, true); got != "plan" {
		t.Fatalf("BackfillClaudeMode(plan, explicit, !ro) = %q, want plan", got)
	}
	if got := BackfillClaudeMode("bad", true, true, false); got != "" {
		t.Fatalf("BackfillClaudeMode(bad, explicit, ro, invalid) = %q, want empty", got)
	}
}

// A write changes what it asks for and nothing else, and says whether it did. The session may be bound read-only, either
// way, after a runtime was asked for more: that late answer keeps the mode and still records the effort.
func TestApplyModeWrite(t *testing.T) {
	type row struct {
		mode                     string
		explicit                 bool
		effort, model, then, cwd string
		self                     bool
	}
	modes := []string{"", proto.ModeDefault, proto.ModePlan, "acceptEdits", proto.ModeBypass}
	rapid.Check(t, func(t *rapid.T) {
		word := func(name string, of ...string) string { return rapid.SampledFrom(of).Draw(t, name) }
		was := row{
			mode: word("mode", modes...), explicit: rapid.Bool().Draw(t, "explicit"), effort: word("effort", "", "low", "high"),
			model: word("model effort", "", "low", "high"), then: word("then", "", "acceptEdits"), cwd: word("cwd", "", "/was"),
			self: rapid.Bool().Draw(t, "self"),
		}
		dispatch, runtime := rapid.Bool().Draw(t, "dispatch"), word("runtime", "", "bound")
		mode, effort, cwd := word("asked mode", modes...), word("asked effort", "", "low", "high"), word("asked cwd", "", "/asked")
		explicit, model := rapid.Bool().Draw(t, "asked explicit"), rapid.Bool().Draw(t, "asked model effort")

		got := was
		changed := ApplyModeWrite(&got.mode, &got.explicit, &got.effort, &got.model, &got.then, &got.self,
			dispatch, runtime, &got.cwd, mode, effort, "", cwd, explicit, model)

		want := was
		refused := (dispatch || runtime != "") && mode != "" && mode != proto.ModeDefault && mode != proto.ModePlan
		if mode != "" && !refused {
			want.mode, want.explicit, want.self = mode, was.explicit || explicit, false
			want.then, _ = PreserveOrClearPlanThen(was.mode, was.then, "", mode, dispatch)
		}
		if effort != "" {
			want.effort = effort
			if model {
				want.model = effort
			}
		}
		if was.cwd == "" {
			want.cwd = cwd
		}
		if got != want || changed != (got != was) {
			t.Fatalf("asked for %q %q of %+v: %+v, changed %v, want %+v", mode, effort, was, got, changed, want)
		}
	})
}

func TestMergeStop(t *testing.T) {
	t.Run("higher incoming timestamp advances stop watermark", func(t *testing.T) {
		cause, at := proto.StopUnknown, int64(10)
		MergeStop(&cause, &at, proto.StopTaskCompleted, 100)
		if cause != proto.StopTaskCompleted || at != 100 {
			t.Fatalf("got %s@%d, want %s@100", cause, at, proto.StopTaskCompleted)
		}
	})
	t.Run("equal timestamp prefers StopUser over non-user", func(t *testing.T) {
		cause, at := proto.StopIdle, int64(50)
		MergeStop(&cause, &at, proto.StopUser, 50)
		if cause != proto.StopUser || at != 50 {
			t.Fatalf("got %s@%d, want %s@50", cause, at, proto.StopUser)
		}
		MergeStop(&cause, &at, proto.StopIdle, 50)
		if cause != proto.StopUser || at != 50 {
			t.Fatalf("non-user overwrote StopUser on tie: %s@%d", cause, at)
		}
	})
	t.Run("zero-timestamp ties in both directions", func(t *testing.T) {
		for _, nonUser := range []proto.StopCause{proto.StopUnknown, proto.StopIdle, proto.StopTaskCompleted} {
			// Forward: non-user@0 + StopUser@0 -> StopUser@0
			cause, at := nonUser, int64(0)
			MergeStop(&cause, &at, proto.StopUser, 0)
			if cause != proto.StopUser || at != 0 {
				t.Fatalf("forward zero tie %s@0 + StopUser@0 = %s@%d, want %s@0", nonUser, cause, at, proto.StopUser)
			}
			// Reverse: StopUser@0 + non-user@0 -> StopUser@0
			cause, at = proto.StopUser, int64(0)
			MergeStop(&cause, &at, nonUser, 0)
			if cause != proto.StopUser || at != 0 {
				t.Fatalf("reverse zero tie StopUser@0 + %s@0 = %s@%d, want %s@0", nonUser, cause, at, proto.StopUser)
			}
		}
		// Distinct non-user ties at 0 preserve the existing cause in both directions.
		cause, at := proto.StopIdle, int64(0)
		MergeStop(&cause, &at, proto.StopTaskCompleted, 0)
		if cause != proto.StopIdle || at != 0 {
			t.Fatalf("non-user zero tie forward: got %s@%d, want %s@0", cause, at, proto.StopIdle)
		}
		cause, at = proto.StopTaskCompleted, int64(0)
		MergeStop(&cause, &at, proto.StopIdle, 0)
		if cause != proto.StopTaskCompleted || at != 0 {
			t.Fatalf("non-user zero tie reverse: got %s@%d, want %s@0", cause, at, proto.StopTaskCompleted)
		}
		// Positive timestamp still overrides zero-timestamp StopUser (newer clear).
		cause, at = proto.StopUser, int64(0)
		MergeStop(&cause, &at, proto.StopUnknown, 1)
		if cause != proto.StopUnknown || at != 1 {
			t.Fatalf("newer clear over zero StopUser: got %s@%d, want %s@1", cause, at, proto.StopUnknown)
		}
	})
	t.Run("older incoming timestamp does not regress newer stop", func(t *testing.T) {
		cause, at := proto.StopUser, int64(200)
		MergeStop(&cause, &at, proto.StopIdle, 100)
		if cause != proto.StopUser || at != 200 {
			t.Fatalf("got %s@%d, want %s@200", cause, at, proto.StopUser)
		}
	})
}

func TestMergeStopProperties(t *testing.T) {
	causes := []proto.StopCause{
		proto.StopUnknown,
		proto.StopUser,
		proto.StopIdle,
		proto.StopTaskCompleted,
		proto.StopRestart,
		proto.StopExit,
		proto.StopTimeout,
		proto.StopResumeFailed,
		proto.StopCompactFailed,
		proto.StopUsageLimit,
		proto.StopTransientError,
		proto.StopCause("future_unknown"),
	}
	nonUserCauses := causes[0:1]
	nonUserCauses = append(append([]proto.StopCause{}, nonUserCauses...), causes[2:]...)
	type stamp struct {
		cause proto.StopCause
		at    int64
	}
	// Independent reference oracle matching Postgres PutNodeSession's ON CONFLICT rule:
	// strictly higher timestamp replaces (cause, at); strictly lower timestamp is ignored;
	// equal timestamp (including 0 == 0) lets StopUser win over non-user and keeps existing otherwise.
	oracleMerge := func(cur, in stamp) stamp {
		switch {
		case in.at > cur.at:
			return in
		case in.at < cur.at:
			return cur
		case cur.cause == proto.StopUser:
			return cur
		case in.cause == proto.StopUser:
			return in
		default:
			return cur
		}
	}
	drawStamp := func(t *rapid.T, label string) stamp {
		// Include 0 (zero value), small colliding values (to stress equal-timestamp ties),
		// and larger values (to cover clock rollbacks and newer clears).
		at := rapid.OneOf(
			rapid.Just(int64(0)),
			rapid.Int64Range(1, 8),
			rapid.Int64Range(9, 1_000_000),
		).Draw(t, label+".at")
		return stamp{
			cause: rapid.SampledFrom(causes).Draw(t, label+".cause"),
			at:    at,
		}
	}

	rapid.Check(t, func(t *rapid.T) {
		initial := drawStamp(t, "initial")
		n := rapid.IntRange(1, 24).Draw(t, "n")
		updates := make([]stamp, n)
		for i := range n {
			updates[i] = drawStamp(t, "u")
		}

		// Explicit zero-timestamp tie checks in both directions for drawn non-user causes.
		nuA := rapid.SampledFrom(nonUserCauses).Draw(t, "zeroNonUserA")
		nuB := rapid.SampledFrom(nonUserCauses).Draw(t, "zeroNonUserB")
		fwdCause, fwdAt := nuA, int64(0)
		MergeStop(&fwdCause, &fwdAt, proto.StopUser, 0)
		if fwdCause != proto.StopUser || fwdAt != 0 {
			t.Fatalf("zero tie forward %s@0 + StopUser@0 = %s@%d", nuA, fwdCause, fwdAt)
		}
		revUserCause, revUserAt := proto.StopUser, int64(0)
		MergeStop(&revUserCause, &revUserAt, nuA, 0)
		if revUserCause != proto.StopUser || revUserAt != 0 {
			t.Fatalf("zero tie reverse StopUser@0 + %s@0 = %s@%d", nuA, revUserCause, revUserAt)
		}
		tieCause, tieAt := nuA, int64(0)
		MergeStop(&tieCause, &tieAt, nuB, 0)
		if tieCause != nuA || tieAt != 0 {
			t.Fatalf("zero non-user tie %s@0 + %s@0 = %s@%d, want %s@0", nuA, nuB, tieCause, tieAt, nuA)
		}

		// Apply updates step by step and check exact (cause, at) equality against the independent oracle,
		// plus watermark monotonicity and idempotent duplicate reconnect replay.
		curCause, curAt := initial.cause, initial.at
		want := initial
		for step, u := range updates {
			prevAt := curAt
			MergeStop(&curCause, &curAt, u.cause, u.at)
			want = oracleMerge(want, u)
			if curCause != want.cause || curAt != want.at {
				t.Fatalf("step %d (%s@%d): got %s@%d, oracle want %s@%d", step, u.cause, u.at, curCause, curAt, want.cause, want.at)
			}
			if curAt < prevAt || curAt < u.at {
				t.Fatalf("step %d violated watermark monotonicity: prev=%d in=%d got=%d", step, prevAt, u.at, curAt)
			}
			// Idempotent reconnect replay of the same stamp must not alter state.
			MergeStop(&curCause, &curAt, u.cause, u.at)
			if curCause != want.cause || curAt != want.at {
				t.Fatalf("step %d duplicate replay changed state: got %s@%d, want %s@%d", step, curCause, curAt, want.cause, want.at)
			}
		}

		// Replaying the same updates in reverse order (out-of-order reconnect merge) must match the
		// independent reverse oracle and agree on watermark and StopUser tie winner.
		revCause, revAt := initial.cause, initial.at
		revWant := initial
		for i := len(updates) - 1; i >= 0; i-- {
			MergeStop(&revCause, &revAt, updates[i].cause, updates[i].at)
			revWant = oracleMerge(revWant, updates[i])
			if revCause != revWant.cause || revAt != revWant.at {
				t.Fatalf("reverse step %d: got %s@%d, oracle want %s@%d", i, revCause, revAt, revWant.cause, revWant.at)
			}
		}
		if revAt != curAt {
			t.Fatalf("reverse order watermark %d != forward %d", revAt, curAt)
		}
		if (curCause == proto.StopUser) != (revCause == proto.StopUser) {
			t.Fatalf("StopUser tie winner depended on merge order: forward=%s@%d reverse=%s@%d", curCause, curAt, revCause, revAt)
		}
	})
}
