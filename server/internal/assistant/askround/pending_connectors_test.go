package askround

import (
	"strings"
	"testing"
)

func TestOwnPendingConnectorSummary(t *testing.T) {
	if got := FormatOwnPendingConnectors(nil); got != "" {
		t.Fatal(got)
	}
	got := FormatOwnPendingConnectors([]string{"", "<unsafe>", "ix_a", "ix_b", "ix_c", "ix_d", "ix_e", "ix_f"})
	if !strings.Contains(got, "ask_user_withdraw") || strings.Contains(got, "unsafe") || strings.Contains(got, "ix_f") || strings.Count(got, "\n- ") != 5 {
		t.Fatal(got)
	}
}
