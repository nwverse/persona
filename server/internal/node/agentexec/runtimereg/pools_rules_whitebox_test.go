package runtimereg

import "testing"

// TestCleanRuntimePoolsBoundsTheReport is the moved bounds case from the node
// root package (runtime_pools_test.go): the report is trimmed to the cap and
// names are whitespace-trimmed. The nil-registry half stayed in the root
// package because it drives the root registry receiver.
func TestCleanRuntimePoolsBoundsTheReport(t *testing.T) {
	in := make([]PoolReport, maxPoolReports+3)
	for i := range in {
		in[i] = PoolReport{Name: " p ", Limit: 1}
	}
	out := CleanPoolReports(in)
	if len(out) != maxPoolReports || out[0].Name != "p" {
		t.Fatalf("clean = %+v", out)
	}
}

// TestCleanPoolReportsValidatesEachField pins the well-formedness predicate the
// node event path relied on: a non-empty bounded name, a positive limit and
// non-negative counts. Every accepted record survives; every rejected one does
// not.
func TestCleanPoolReportsValidatesEachField(t *testing.T) {
	good := PoolReport{Name: "shared", Limit: 4, Busy: 1, Waiting: 2}
	if got := CleanPoolReports([]PoolReport{good}); len(got) != 1 || got[0] != good {
		t.Fatalf("well-formed pool dropped or changed: %+v", got)
	}
	for _, bad := range []PoolReport{
		{Name: "", Limit: 1},
		{Name: "   ", Limit: 1},
		{Name: string(make([]byte, maxPoolNameLength+1)), Limit: 1},
		{Name: "p", Limit: 0},
		{Name: "p", Limit: -1},
		{Name: "p", Limit: 1, Busy: -1},
		{Name: "p", Limit: 1, Waiting: -1},
	} {
		if got := CleanPoolReports([]PoolReport{bad}); len(got) != 0 {
			t.Fatalf("malformed pool %+v was kept: %+v", bad, got)
		}
	}
}
