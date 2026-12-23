package procinfo

import (
	"os"
	"testing"
	"time"
)

// The computer started before this process did.
func TestBooted(t *testing.T) {
	at := Booted()
	began, ok := StartTime(os.Getpid())
	if !ok {
		t.Skip("the system does not say when a process began")
	}
	if at.IsZero() || at.After(began.Add(time.Second)) {
		t.Errorf("booted %v, this process began %v", at, began)
	}
}
