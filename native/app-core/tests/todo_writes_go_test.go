// Go test overlay: call the actual hub deciders and capture the event emitted
// by busTodoAnswerDelivery. No duplicated settlement predicate in this adapter.
package hub

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/hub/clientop/clientopstore"
	"github.com/nwverse/persona/server/internal/proto"
)

type nativeWrite struct {
	ID     string `json:"op_id"`
	Route  string
	Status int
}

type nativeOutcome struct {
	ID        string                  `json:"op_id"`
	State     proto.MessageSendStatus `json:"state"`
	Receipt   string                  `json:"receipt"`
	Retention string                  `json:"retention"`
	SettledAt *int                    `json:"settled_at,omitempty"`
}

func nativeRelay(t *testing.T, raw json.RawMessage) (*nativeOutcome, nativeWrite, string) {
	t.Helper()
	var write nativeWrite
	if err := json.Unmarshal(raw, &write); err != nil {
		t.Fatal(err)
	}
	kind := map[string]string{"message": todoRouteOp, "answer": todoAnswerOp}[write.Route]
	if kind == "" {
		t.Fatal("unknown route")
	}
	if write.ID == "" {
		return nil, write, kind
	}
	if !clientop.IsUUID(write.ID) {
		t.Fatal("invalid operation id in trace")
	}
	result := &nativeOutcome{ID: strings.ToLower(write.ID), State: todoSendOutcome(write.Status, raw),
		Receipt: todoReceiptState(write.Status, raw), Retention: "keep"}
	if clientOpRetry(kind, raw) {
		result.Retention = "forget"
	}
	return result, write, kind
}

func TestNativeTodoWriteReader(t *testing.T) {
	dir := os.Getenv("PERSONA_CONTRACT_TRACE")
	data, err := os.ReadFile(filepath.Join(dir, "requests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var batch struct {
		Outcome []json.RawMessage
		Settle  []struct {
			Write     json.RawMessage
			Todo      string `json:"todo_id"`
			Manager   string
			Reference string `json:"delivery_ref"`
			Events    []json.RawMessage
		}
	}
	if err := json.Unmarshal(data, &batch); err != nil {
		t.Fatal(err)
	}
	var outcomes, settlements []*nativeOutcome
	for _, raw := range batch.Outcome {
		result, _, _ := nativeRelay(t, raw)
		outcomes = append(outcomes, result)
	}
	synctest.Test(t, func(t *testing.T) {
		for _, in := range batch.Settle {
			result, write, kind := nativeRelay(t, in.Write)
			if result == nil {
				t.Fatal("settlement needs an op id")
			}
			request := httptest.NewRequest("POST", "/", nil)
			flight := &todoFlight{todo: in.Todo, op: result.ID, manager: in.Manager}
			request = request.WithContext(context.WithValue(request.Context(), todoFlightKey{}, flight))
			var reply map[string]any
			if err := json.Unmarshal(in.Write, &reply); err != nil {
				t.Fatal(err)
			}
			reply["delivery_ref"] = in.Reference
			body, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			saved, err := json.Marshal(clientOpResult{Settle: todoSettleOf(request, write.Status, body)})
			if err != nil {
				t.Fatal(err)
			}
			store := &clientOpsStore{ops: map[string]clientopstore.ClientOp{}}
			if result.Retention == "keep" {
				store.ops[result.ID] = clientopstore.ClientOp{ID: result.ID, Kind: kind, State: result.Receipt, Result: saved}
			}
			app := &client{out: make(chan []byte, 4), role: roleFull, urlFeatures: map[string]bool{proto.FeatureTodoSendState: true}}
			h := &Hub{store: store, clients: map[*client]struct{}{app: {}}}
			for i, raw := range in.Events {
				var sender struct{ Role, Manager string }
				if err := json.Unmarshal(raw, &sender); err != nil {
					t.Fatal(err)
				}
				h.busTodoAnswerDelivery(&busConn{ident: db.BusIdentity{Role: sender.Role, ID: sender.Manager}}, raw)
				synctest.Wait()
				for len(app.out) > 0 {
					var event proto.TodoSendState
					if err := json.Unmarshal(<-app.out, &event); err != nil {
						t.Fatal(err)
					}
					if result.SettledAt != nil || string(event.ClientOpID) != result.ID || string(event.TodoID) != in.Todo {
						t.Fatal("duplicate or misdirected event")
					}
					result.State, result.SettledAt = event.State, &i
				}
			}
			if op, ok := store.ops[result.ID]; ok {
				result.Receipt = op.State
			}
			settlements = append(settlements, result)
		}
	})
	for key, rows := range map[string][]*nativeOutcome{"outcome": outcomes, "settle": settlements} {
		encoded, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, key+".json"), encoded, 0600); err != nil {
			t.Fatal(err)
		}
	}
}
