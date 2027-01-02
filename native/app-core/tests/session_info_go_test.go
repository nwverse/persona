// Loaded via go test -overlay in the real hub session cache, not a simulated resolver.
package sessioncache

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestNativeSessionInfoReader(t *testing.T) {
	dir := os.Getenv("PERSONA_CONTRACT_TRACE")
	data, err := os.ReadFile(filepath.Join(dir, "requests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var trace struct {
		Server []struct {
			Target struct {
				MachineID string `json:"machine_id"`
				SessionID string `json:"session_id"`
			}
			Owner         string
			Listed        bool
			Row           proto.Session
			DeletedLedger map[string]time.Time `json:"deleted_ledger"`
			CallError     *rpc.Error           `json:"call_error"`
			RawBody       json.RawMessage      `json:"raw_body"`
		}
	}
	if err := json.Unmarshal(data, &trace); err != nil {
		t.Fatal(err)
	}
	type reply struct {
		Outcome string          `json:"outcome"`
		Status  int             `json:"http_status,omitempty"`
		Body    json.RawMessage `json:"body,omitempty"`
		Code    string          `json:"code,omitempty"`
	}
	var results []reply
	for _, r := range trace.Server {
		var failure error
		if r.CallError != nil {
			failure = r.CallError
		}
		body, err := ResolveInfo(r.RawBody, failure, r.Row, r.Listed, r.Target.MachineID, r.Target.SessionID, r.Owner, r.DeletedLedger)
		out := reply{Status: 200, Body: body}
		// Identify the actual branch by the reply, not the input's eligibility.
		switch {
		case err != nil:
			var rpcErr *rpc.Error
			if status, code, _, ok := InfoHTTPError(err); ok {
				out.Status, out.Code = status, code
				out.Outcome = map[int]string{410: "deleted", 404: "hidden", 502: "identity_mismatch"}[status]
			} else if errors.As(err, &rpcErr) {
				out.Status, out.Code, out.Outcome = 0, rpcErr.Code, "rpc_error"
			} else {
				t.Fatalf("unmapped error: %v", err)
			}
		case failure != nil:
			out.Outcome = "archived_snapshot"
		case bytes.Equal(body, r.RawBody):
			out.Outcome = "passthrough"
		case r.Listed:
			out.Outcome = "archived_overlay"
		default:
			out.Outcome = "synthesized_unlisted"
		}
		results = append(results, out)
	}
	encoded, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "server.json"), encoded, 0600); err != nil {
		t.Fatal(err)
	}
}
