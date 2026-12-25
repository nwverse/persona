package assistant

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/commandgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// admissionKey identifies a command approval across runtime interaction and
// tool-use IDs. Retries of the same command join the card already waiting instead
// of creating another card and push. Cards without a canonical command input,
// extension/connector calls, owner decisions and questions keep their existing
// per-request identity.
func (s *Service) admissionKey(ix proto.Interaction) string {
	if ix.OwnerProposal || ix.ApprovalBatchID != "" || ix.ContinueApprovalID != "" || ix.OutwardWrite {
		return ""
	}
	if ix.Kind != proto.IxPermission && ix.Kind != proto.IxPlan {
		return ""
	}
	if !isCommandAdmissionTool(ix.ToolName) || len(ix.ToolInput) == 0 {
		return ""
	}
	source := inputCardSourceWithWhy(ix, false, "")
	if !isNonOwnerAgentCardSource(source) {
		return ""
	}

	fpIx := ix
	fpIx.MachineID = s.canonical(ix.MachineID)
	if fpIx.ExecutionCwd == "" {
		fpIx.ExecutionCwd = fpIx.Cwd
	}
	fp, err := commandgate.Fingerprint(fpIx)
	if err != nil {
		return ""
	}
	if ix.Kind == proto.IxPlan {
		fp += "|plan:" + ix.Plan
	}
	return admissionKeyHash(fp, ix)
}

func admissionKeyHash(fingerprint string, ix proto.Interaction) string {
	raw, err := json.Marshal(struct {
		Fingerprint   string `json:"fingerprint"`
		DecisionClass string `json:"decision_class"`
		Private       bool   `json:"private"`
		Reversible    string `json:"reversible,omitempty"`
	}{
		Fingerprint:   fingerprint,
		DecisionClass: string(ix.DecisionClass),
		Private:       ix.Private,
		Reversible:    reversibleKey(ix.Reversible),
	})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return "admission:" + hex.EncodeToString(sum[:])
}

func reversibleKey(v *bool) string {
	if v == nil {
		return ""
	}
	if *v {
		return "true"
	}
	return "false"
}

func isCommandAdmissionTool(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	switch name {
	case "bash", "shell", "run_command", "terminal":
		return true
	default:
		return strings.HasSuffix(name, "_bash")
	}
}
