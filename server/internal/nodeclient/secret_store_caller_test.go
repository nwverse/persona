package nodeclient

import "testing"

func TestMCPCallParamsAttestsOnlyVerifiedNonAssistantSecretStoreCalls(t *testing.T) {
	for _, tc := range []struct {
		name      string
		tool      string
		assistant bool
		guest     bool
		want      bool
	}{
		{name: "agent secret store", tool: "secret_store", want: true},
		{name: "assistant secret store", tool: "secret_store", assistant: true},
		{name: "guest secret store", tool: "secret_store", guest: true},
		{name: "other tool", tool: "task_plan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := Request{Name: tc.tool, SessionID: "agent-1"}
			params := req.MCPCallParams("agent-1", tc.assistant, tc.guest, "")
			got, _ := params["verified_secret_store_caller"].(bool)
			if got != tc.want {
				t.Fatalf("attestation = %v, want %v (params %+v)", got, tc.want, params)
			}
		})
	}
}
