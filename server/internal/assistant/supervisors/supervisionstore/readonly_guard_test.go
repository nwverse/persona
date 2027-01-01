package supervisionstore

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type launchRecords struct {
	row   *db.CustodyRow
	saved []db.CustodyRow
}

func (r *launchRecords) Custody(context.Context, string, string) (*db.CustodyRow, error) {
	return r.row, nil
}

func (r *launchRecords) PutCustody(_ context.Context, row db.CustodyRow) error {
	r.saved = append(r.saved, row)
	return nil
}

func TestKeepReadonlyGuardIsNoOp(t *testing.T) {
	raw, err := json.Marshal(assistantwire.ResolvedLaunchWire{
		Machine: "box", Runtime: "claude", Capability: "readonly", ReadonlyMode: "prompt",
	})
	if err != nil {
		t.Fatal(err)
	}
	st := &launchRecords{row: &db.CustodyRow{ChildMachine: "box", ChildSession: "s1", ResolvedLaunch: raw}}
	logs := 0
	KeepReadonlyGuard(t.Context(), st, "box", "s1",
		assistantwire.ResolvedLaunchWire{Machine: "box", Runtime: "claude", Capability: "readonly"},
		func(string, ...any) { logs++ })
	if len(st.saved) != 0 || logs != 0 {
		t.Fatalf("KeepReadonlyGuard must be a no-op: saves=%d logs=%d", len(st.saved), logs)
	}
}
