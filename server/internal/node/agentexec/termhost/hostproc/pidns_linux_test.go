//go:build linux

package hostproc

import (
	"slices"
	"testing"
)

func TestParseStatusNSpid(t *testing.T) {
	got := ParseStatusNSpid([]byte("Name:\tclaude\nPid:\t3981990\nNSpid:\t3981990\t1802499\nUid:\t1000\n"))
	if !slices.Equal(got, []int{3981990, 1802499}) {
		t.Fatalf("ParseStatusNSpid = %v, want [3981990 1802499]", got)
	}
	if got := ParseStatusNSpid([]byte("Name:\tclaude\nNSpid:\t0\n")); got != nil {
		t.Fatalf("zero NSpid = %v, want nil", got)
	}
	if got := ParseStatusNSpid([]byte("Name:\tclaude\n")); got != nil {
		t.Fatalf("missing NSpid = %v, want nil", got)
	}
}

func TestPIDNSClassificationAndTranslation(t *testing.T) {
	const (
		hostNS      = "pid:[4026531836]"
		containerNS = "pid:[4026532850]"
	)
	pidNS := map[int]string{100: hostNS, 200: containerNS, 300: containerNS}
	nsPIDs := map[int][]int{100: {100}, 200: {200, 1}, 300: {300, 42}}
	restore := SetPIDNSReadersForTest(
		func() string { return hostNS },
		func(pid int) string { return pidNS[pid] },
		func(pid int) []int { return nsPIDs[pid] },
	)
	defer restore()

	if st, ns := ClassifyPeerPIDNS(100); !st.IsSame() || ns != "" {
		t.Fatalf("same ns = (%v, %q)", st, ns)
	}
	if st, ns := ClassifyPeerPIDNS(200); !st.IsForeign() || ns != containerNS {
		t.Fatalf("foreign ns = (%v, %q)", st, ns)
	}
	if st, ns := ClassifyPeerPIDNS(0); st != pidNSUnknown || ns != "" {
		t.Fatalf("zero peer = (%v, %q)", st, ns)
	}
	if got := ProcInnerNSPID(300); got != 42 {
		t.Fatalf("ProcInnerNSPID(300) = %d, want 42", got)
	}
	if got := ProcInnerNSPID(100); got != 0 {
		t.Fatalf("ProcInnerNSPID(100) = %d, want 0", got)
	}

	running := func() map[int]bool { return map[int]bool{100: true, 200: true, 300: true} }
	alive := func(pid int, start string) bool { return pid == 300 && start == "linux:99" }
	startMark := func(pid int) string { return "linux:99" }

	if got := TranslateNSPID(42, containerNS, alive, running, startMark); got != 300 {
		t.Fatalf("TranslateNSPID = %d, want 300", got)
	}
	if got, s := TranslatePeerPID(200, 42, "linux:orig", alive, running, startMark); got != 300 || s != "linux:orig" {
		t.Fatalf("TranslatePeerPID foreign = (%d, %q), want (300, linux:orig)", got, s)
	}
	if got, s := TranslatePeerPID(0, 42, "linux:orig", alive, running, startMark); got != 0 || s != "" {
		t.Fatalf("TranslatePeerPID unknown = (%d, %q), want (0, \"\")", got, s)
	}
	if got := TranslatePIDs(200, []int{1, 42, 999}, alive, running, startMark); !slices.Equal(got, []int{200, 300}) {
		t.Fatalf("TranslatePIDs = %v, want [200 300]", got)
	}
	if got, ok := TranslatePIDChecked(200, 42, alive, running, startMark); !ok || got != 300 {
		t.Fatalf("TranslatePIDChecked = (%d, %v), want (300, true)", got, ok)
	}
}
