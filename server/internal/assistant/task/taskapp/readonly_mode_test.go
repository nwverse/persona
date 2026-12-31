package taskapp

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestGuidedTier1ReadonlyContinuation(t *testing.T) {
	for flags := 0; flags < 16; flags++ {
		if ReadonlyContinuationMode(flags&1 != 0, flags&2 != 0, flags&4 != 0, flags&8 != 0) != (flags == 15) {
			t.Fatal(flags)
		}
	}
}

func TestAllowReadonlyContinuation(t *testing.T) {
	for flags := 0; flags < 64; flags++ {
		auto := flags&1 != 0
		indep := flags&2 != 0
		within := flags&4 != 0
		stopped := flags&8 != 0
		hasActive := flags&16 != 0
		trusted := flags&32 != 0
		want := (auto && indep && within) || (stopped && !hasActive && indep && within && trusted)
		guidedChecked := false
		got := AllowReadonlyContinuation(auto, indep, within, hasActive, func() (proto.Session, bool, bool, error) {
			guidedChecked = true
			return proto.Session{}, stopped, true, nil
		}, func() bool { return trusted })
		if got != want {
			t.Fatalf("flags=%d (auto=%v indep=%v within=%v stopped=%v hasActive=%v trusted=%v): got %v, want %v", flags, auto, indep, within, stopped, hasActive, trusted, got, want)
		}
		if auto && indep && within && guidedChecked {
			t.Fatalf("autonomous continuation should not require stopped predecessor probe")
		}
	}
	if AllowReadonlyContinuation(false, true, true, false, func() (proto.Session, bool, bool, error) {
		return proto.Session{}, true, true, errors.New("probe failed")
	}, func() bool { return true }) {
		t.Fatal("guided continuation must fail closed on presence error")
	}
	if AllowReadonlyContinuation(false, true, true, false, func() (proto.Session, bool, bool, error) {
		return proto.Session{}, true, false, nil
	}, func() bool { return true }) {
		t.Fatal("guided continuation must fail closed when predecessor is unlisted")
	}
}

func TestReadonlyPlanAutoStartAllowed(t *testing.T) {
	for flags := 0; flags < 32; flags++ {
		ro := flags&1 != 0
		eligible := flags&2 != 0
		hardGate := flags&4 != 0
		fresh := flags&8 != 0
		auto := flags&16 != 0
		want := !ro || eligible || (!hardGate && fresh && auto)
		if got := ReadonlyPlanAutoStartAllowed(ro, eligible, hardGate, fresh, auto); got != want {
			t.Fatalf("flags=%d (ro=%v eligible=%v hardGate=%v fresh=%v auto=%v): got %v, want %v", flags, ro, eligible, hardGate, fresh, auto, got, want)
		}
	}
}
