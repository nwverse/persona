package doctor

import (
	"bytes"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
)

// UpdateResponseWritten returns an rpc.Peer.LineWritten callback that invokes
// responseWritten once an accepted node.update.commit reply has been written in
// full to the transport, ignoring events, errors and non-accepted results.
func UpdateResponseWritten(responseWritten func(string)) func([]byte) {
	return func(b []byte) {
		if !bytes.Contains(b, []byte(`"accepted":true`)) {
			return
		}
		var response struct {
			ID     string                       `json:"id"`
			Result proto.NodeUpdateCommitResult `json:"result"`
			Error  json.RawMessage              `json:"error"`
		}
		if json.Unmarshal(b, &response) == nil && response.ID != "" && len(response.Error) == 0 && response.Result.Accepted {
			responseWritten(response.Result.ID)
		}
	}
}
