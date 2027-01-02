package lists

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"testing"
	"time"
)

var raceEnabled bool

const listAllocationChild = "PERSONA_TEST_LIST_ALLOCATION_CHILD"

func isolatedListAllocation(t *testing.T) bool {
	t.Helper()
	if os.Getenv(listAllocationChild) == t.Name() {
		return true
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.count=1", "-test.timeout=50s")
	cmd.Env = append(os.Environ(), listAllocationChild+"="+t.Name(), "GOMAXPROCS=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("isolated list allocation check: %v\n%s", err, output)
	}
	return false
}

// allocated is how many bytes f allocates, averaged over runs. Reads are seconds apart, collections in between:
// whatever an encoder keeps pooled is gone by the next one.
func allocated(f func()) int {
	const runs = 20
	var total uint64
	for range runs {
		runtime.GC()
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		f()
		runtime.ReadMemStats(&after)
		total += after.TotalAlloc - before.TotalAlloc
	}
	return int(total / runs)
}
