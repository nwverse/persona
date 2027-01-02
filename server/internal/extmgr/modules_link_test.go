package extmgr_test

// Link built-in modules from the external test package so persona_without_<id> tags reuse its compiled package.
import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/outboundreceipt"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule/integration"
	"github.com/nwverse/persona/server/internal/connector/sentstore"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	_ "github.com/nwverse/persona/server/internal/modules/all"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"testing"
	"time"
)

func TestCallerRolesEndToEnd(t *testing.T) {
	extmgr.CheckCallerRoleWrites(t, func(t *testing.T, h *extmgr.Manager) {
		integration.CallOwnerConnector(t, h, "ext_update", `{"text":"private sample"}`)
	})
}

type recoveryHost struct {
	approvaldurable.Host
	store *db.DB
	t     *testing.T
}

func (r recoveryHost) Store() platform.Store           { return r.store }
func (r recoveryHost) RunCtx() context.Context         { return r.t.Context() }
func (r recoveryHost) Logf(format string, args ...any) { r.t.Logf("recovery: "+format, args...) }

type recoveryBeforeSettle struct {
	*db.DB
	*sentstore.Store
	recover func()
	settles *int
}

func (s recoveryBeforeSettle) SetSentAsUserSettlementSeq(ctx context.Context, id int64, outcome, ref, action string, merge map[string]string) (int64, bool, error) {
	*s.settles++
	s.recover()
	return s.Store.SetSentAsUserSettlementSeq(ctx, id, outcome, ref, action, merge)
}
func (s recoveryBeforeSettle) SetSentAsUserOutcome(ctx context.Context, id int64, outcome string) error {
	*s.settles++
	s.recover()
	return s.Store.SetSentAsUserOutcome(ctx, id, outcome)
}
func TestRecoveryLeavesAnOutwardWriteInFlight(t *testing.T) {
	for _, c := range []struct {
		name, recoveryBoot string
		fails              bool
		want               connectorwire.SendFactOutcome
	}{
		{"this boot, the do returns", "", false, connectorwire.SendFactOutcomeSent},
		{"an earlier boot, the do returns", "boot_earlier", false, connectorwire.SendFactOutcomeSent},
		{"this boot, the do fails", "", true, connectorwire.SendFactOutcomeOutcomeUnknown},
		{"an earlier boot, the do fails", "boot_earlier", true, connectorwire.SendFactOutcomeOutcomeUnknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			var ix proto.Interaction
			var resolvedAt time.Time
			var pendingAtRecovery []string
			settles := 0
			type sentFactRec struct {
				row connectorwire.SentAsUser
				seq int64
			}
			var facts []sentFactRec
			h, database := extmgr.InstallOutwardPGForTest(t, func(row connectorwire.SentAsUser, seq int64) { facts = append(facts, sentFactRec{row, seq}) }, func(ctx context.Context, asked proto.Interaction, op approval.Operation) (approval.Outcome, error) {
				ix, resolvedAt = asked, time.Now()
				allow := true
				text, err := op.Apply(ctx, proto.Resolution{Allow: &allow})
				return approval.Outcome{Text: text}, err
			})
			ss := sentstore.NewFromDB(database)
			stray, err := ss.RecordSentAsUser(t.Context(), connectorwire.SentAsUser{At: time.Now(), Connector: "mcptest", Action: "mcptest_mail", Text: "stray", LetThrough: json.RawMessage(fmt.Sprintf(`{"kind":"card","outcome":"pending","boot_epoch":%q}`, outboundvoice.ProcessBootEpoch()))})
			if err != nil {
				t.Fatalf("stray row: %v", err)
			}
			recovery := approvaldurable.New(recoveryHost{store: database, t: t}, approvaldurable.WithCollaborators(nil, nil, nil, nil, nil, nil, nil, func() time.Duration { return 10 * time.Second }))
			if c.recoveryBoot != "" {
				recovery.SetBootEpoch(c.recoveryBoot)
			}
			extmgr.SetOutwardPGStoreForTest(h, recoveryBeforeSettle{DB: database, Store: ss, settles: &settles, recover: func() {
				rows, err := ss.SentAsUsersForInteractions(t.Context(), []string{ix.ID}, time.Now().Add(-time.Hour))
				if err != nil {
					t.Errorf("SentAsUsersForInteractions before recovery: %v", err)
					return
				}
				if len(rows) != 1 {
					t.Errorf("recovery read %d rows, want 1", len(rows))
					return
				}
				pendingAtRecovery = append(pendingAtRecovery, outwardPGOutcome(t, rows[0]))
				recovery.ReconcileInterruptedSends(t.Context())
			}})
			args := json.RawMessage(fmt.Sprintf(`{"to":"client@example.com","subject":"Signed contract","body":"Please see attached.","do_fail":%t}`, c.fails))
			if res, handled := h.CallTool(t.Context(), "server", "sess-recovery", "mcptest_mail", args, true); !handled || res.IsError != c.fails {
				t.Fatalf("mcptest_mail = handled:%v %+v, want a result that is an error only when the do fails", handled, res)
			}
			rows, err := ss.SentAsUsersForInteractions(t.Context(), []string{ix.ID}, time.Now().Add(-time.Hour))
			if err != nil || len(rows) != 1 {
				t.Fatalf("the write's rows: %d, err %v", len(rows), err)
			}
			row := rows[0]
			if !slices.Equal(pendingAtRecovery, []string{"pending"}) || settles != 1 {
				t.Fatalf("recovery saw the row as %q over %d settles, want it pending at the one settle", pendingAtRecovery, settles)
			}
			if got := outwardPGOutcome(t, row); got != string(c.want) {
				t.Fatalf("the write's outcome after recovery ran during its do = %q, want %q (let_through %s)", got, c.want, row.LetThrough)
			}
			if through := struct {
				BootEpoch string `json:"boot_epoch"`
			}{}; json.Unmarshal(row.LetThrough, &through) != nil || through.BootEpoch != outboundvoice.ProcessBootEpoch() {
				t.Fatalf("the row's boot_epoch = %q, want this process's %q", through.BootEpoch, outboundvoice.ProcessBootEpoch())
			}
			if outboundvoice.IsSendInFlight(row.ID) {
				t.Fatalf("row %d is still in flight after its settle", row.ID)
			}
			if len(facts) != 1 || facts[0].row.ID != row.ID || facts[0].seq != row.SettledSeq || row.SettledSeq <= 0 ||
				outwardPGOutcome(t, facts[0].row) != string(c.want) {
				t.Fatalf("send facts told = %+v, want row %d once with settled seq %d and outcome %q", facts, row.ID, row.SettledSeq, c.want)
			}
			delivered, err := ss.QuerySendFacts(t.Context(), sentstore.SendFactQuery{DeliveredOnly: true, Limit: 10})
			if err != nil {
				t.Fatalf("QuerySendFacts: %v", err)
			}
			if gotDelivered := slices.ContainsFunc(delivered, func(r connectorwire.SentAsUser) bool { return r.ID == row.ID }); gotDelivered == c.fails {
				t.Fatalf("delivered send facts hold the write: %v, want %v", gotDelivered, !c.fails)
			}
			allow := true
			receipts := outboundreceipt.SelectAll([]db.InteractionRecord{{Interaction: ix, Status: "resolved", Resolution: &proto.Resolution{Allow: &allow}, ResolvedAt: &resolvedAt}}, rows, resolvedAt.Add(-time.Second), time.Time{}, nil, nil)
			wantCode := map[bool]string{false: outboundreceipt.CodeActionCompleted, true: outboundreceipt.CodeUnknown}[c.fails]
			if len(receipts) != 1 || receipts[0].Code != wantCode {
				t.Fatalf("the card's receipt = %+v, want %q", receipts, wantCode)
			}
			strayRows, _, err := ss.SentAsUsers(t.Context(), 0, 10, "")
			if err != nil {
				t.Fatalf("SentAsUsers: %v", err)
			}
			wantStray := map[bool]string{false: "pending", true: string(connectorwire.SendFactOutcomeOutcomeUnknown)}[c.recoveryBoot != ""]
			for _, r := range strayRows {
				if r.ID == stray && outwardPGOutcome(t, r) != wantStray {
					t.Fatalf("the stray row's outcome = %q, want %q: recovery did not run as this case says", outwardPGOutcome(t, r), wantStray)
				}
			}
		})
	}
}
func outwardPGOutcome(t *testing.T, row connectorwire.SentAsUser) string {
	var through struct {
		Outcome string `json:"outcome"`
	}
	if err := json.Unmarshal(row.LetThrough, &through); err != nil {
		t.Fatalf("let_through %s: %v", row.LetThrough, err)
	}
	return through.Outcome
}
