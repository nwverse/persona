package outboundcomposeadapt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

// docPreparePrivacyHost is an optional narrow capability satisfied by assistant's
// outboundComposeHost without widening outboundcomposeadapt.Host's locked 4-method surface.
type docPreparePrivacyHost interface {
	DocPreparePrivate(ctx context.Context, machine, session, content string) bool
}

// DocPrepareToolName is the domain-neutral conditional MCP tool exposed to Assistant and Worker
// Agent sessions whenever outbound document composition is active (shadow or enforce).
const DocPrepareToolName = "outbound_doc_prepare"

// WireComposeMode converts a Core outboundcompose.Mode into the compact proto wire enum propagated
// on AssistantLark: omitted ("") when off or invalid, otherwise "shadow" or "enforce".
func WireComposeMode(mode outboundcompose.Mode) proto.OutboundComposeMode {
	switch outboundcompose.NormalizeMode(mode) {
	case outboundcompose.ModeShadow:
		return proto.OutboundComposeModeShadow
	case outboundcompose.ModeEnforce:
		return proto.OutboundComposeModeEnforce
	default:
		return ""
	}
}

var docPrepareToolSchema = json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "title": {"type": "string", "description": "Document title."},
    "raw_body": {"type": "string", "description": "Draft Markdown body for Phase 1 prepare, or the expected written document for Phase 2 readback."},
    "purpose": {"type": "string", "enum": ["inform", "ask", "review", "signoff", "handoff", "proposal_review"], "description": "Communication purpose."},
    "operation": {"type": "string", "enum": ["create", "update", "new", "full_draft", "partial_edit", "block_replace", "meeting_notes", "table", "raw_dump"], "description": "Document write operation (create or update)."},
    "audience_register": {"type": "string", "enum": ["engineer", "executive"], "description": "Target reader register."},
    "doc_key": {"type": "string", "description": "Optional document URL or identifier."},
    "chat_title": {"type": "string", "description": "Optional related discussion title."},
    "ask": {"type": "string", "description": "Optional concrete decision or action requested from readers."},
    "base_revision": {"type": "string", "description": "Optional expected remote revision token for optimistic-lock conflict detection."},
    "current_revision": {"type": "string", "description": "Optional current remote revision token to compare against base_revision."},
    "verbatim": {"type": "boolean", "description": "Set true to preserve raw_body verbatim without rewriting while still issuing a valid action_id."},
    "user_edited": {"type": "boolean", "description": "Set true when the body was already manually edited by the user."},
    "intent": {
      "type": "object",
      "additionalProperties": false,
      "properties": {
        "purpose": {"type": "string", "enum": ["inform", "ask", "review", "signoff", "handoff"]},
        "requested_action": {"type": "string"},
        "disclosable_facts": {"type": "array", "items": {"type": "string"}},
        "refs": {
          "type": "array",
          "items": {
            "type": "object",
            "additionalProperties": false,
            "properties": {
              "id": {"type": "string"},
              "title": {"type": "string"},
              "url": {"type": "string"},
              "missing_url_reason": {"type": "string"}
            }
          }
        },
        "decision_evidence": {"type": "string"},
        "audience_hint": {"type": "string"}
      }
    },
    "action_id": {"type": "string", "description": "Phase 2 readback only: existing action_id returned by Phase 1."},
    "written_content": {"type": "string", "description": "Phase 2 readback only: remote document content read back after writing."},
    "readback_format": {"type": "string", "enum": ["markdown", "xml"], "description": "Phase 2 readback content format (default markdown)."}
  }
}`)

func docPrepareToolDefinition() proto.Tool {
	return proto.Tool{
		Name: DocPrepareToolName,
		Description: "Prepare or verify an external document before writing via a document CLI or API (pure read/prepare tool with zero external write side effects). " +
			"Phase 1 (prepare): pass title, raw_body (or structured intent), purpose, operation (create|update), and optional audience_register, doc_key, base_revision, current_revision, or verbatim; returns an action_id (obe_<32hex>) and final_doc to write with PERSONA_OUTBOUND_ACTION_ID=<action_id> in the command environment (reuse the same action_id across sequential block writes for the same document). " +
			"Phase 2 (optional readback verify): pass action_id with written_content, raw_body (final_doc), and readback_format (markdown|xml) for zero-LLM block-level verification.",
		InputSchema: docPrepareToolSchema,
	}
}

// DocPrepareTools returns the conditional outbound_doc_prepare MCP tool when outbound document
// composition is active (shadow or enforce), or nil when off (zero prompt/golden growth by default).
func (c *Component) DocPrepareTools(ctx context.Context) []proto.Tool {
	if c == nil || c.docBriefMode(ctx) == outboundcompose.ModeOff {
		return nil
	}
	return []proto.Tool{docPrepareToolDefinition()}
}

type docPrepareToolResponse struct {
	ActionID         connectorwire.OutboundEventID     `json:"action_id"`
	FinalDoc         string                            `json:"final_doc"`
	Applied          bool                              `json:"applied"`
	Mode             string                            `json:"mode"`
	Status           string                            `json:"status"`
	Reason           string                            `json:"reason,omitempty"`
	Outcome          string                            `json:"outcome,omitempty"`
	AudienceRegister string                            `json:"audience_register,omitempty"`
	RawBodySHA256    string                            `json:"raw_body_sha256,omitempty"`
	FinalDocSHA256   string                            `json:"final_doc_sha256,omitempty"`
	PreSendWarnings  []string                          `json:"pre_send_warnings,omitempty"`
	ReadbackVerdict  *assistantwire.DocReadbackVerdict `json:"readback_verdict,omitempty"`
	ProtocolNote     string                            `json:"protocol_note"`
}

// CallDocPrepareTool executes the domain-neutral outbound_doc_prepare MCP tool for either an
// Assistant or Worker Agent session. It performs zero external writes, refuses calls when
// outbound document composition is off, and always issues a valid obe_<32hex> action_id on every
// non-error, non-conflict response (including verbatim, owner-private, ineligible, and degraded paths).
func (c *Component) CallDocPrepareTool(ctx context.Context, machine, session string, args json.RawMessage) proto.ToolResult {
	if c == nil || c.docBriefMode(ctx) == outboundcompose.ModeOff {
		return proto.TextResult("unknown tool "+DocPrepareToolName, true)
	}
	if len(args) > docBriefHTTPMaxBytes {
		return proto.TextResult("outbound_doc_prepare request exceeds maximum size", true)
	}
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 {
		return proto.TextResult("outbound_doc_prepare requires a JSON object", true)
	}
	var in assistantwire.OutboundDocBriefRequest
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return proto.TextResult("invalid outbound_doc_prepare arguments: "+err.Error(), true)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return proto.TextResult("outbound_doc_prepare accepts exactly one JSON object", true)
	}
	in.Operation = normalizeMCPDocOperation(in.Operation)
	req, ok := buildDocBriefRequestFromWire(in, true, WithDocBriefMachineSession(machine, session))
	if !ok {
		return proto.TextResult("invalid outbound_doc_prepare request: provide raw_body or structured intent (or action_id + written_content for Phase 2 readback)", true)
	}
	if c.docPrepareIsPrivate(ctx, machine, session, in, req) {
		req.privacyScope = visiblewrite.PrivacyOwnerPrivate
	}
	res := c.PrepareControlledDoc(ctx, req)
	if res.InvalidActionID() {
		return proto.TextResult("invalid action_id: foreign-channel or already-used action_id cannot be reused for fresh preparation", true)
	}
	if res.RevisionConflict() {
		return proto.TextResult("revision conflict: base_revision does not match current_revision; re-read the remote document before retrying", true)
	}
	mode := outboundcompose.NormalizeMode(res.Outcome().Mode())
	reason := res.Outcome().FallbackReason().String()
	if mode == outboundcompose.ModeOff {
		reason = "mode_off"
	}
	finalDoc := res.FinalDoc()
	actionID := res.ActionID()
	isPhase2 := in.WrittenContent != "" && in.Intent == nil && in.ActionID != ""
	status := classifyDocPrepareStatus(mode, in, res, isPhase2)
	note := "Write final_doc to the target document with PERSONA_OUTBOUND_ACTION_ID=" + actionID +
		" in the command environment (reuse this same action_id across sequential block writes for the same document). " +
		"Optional: call outbound_doc_prepare again with action_id, raw_body (final_doc), written_content, and readback_format for zero-LLM Phase 2 readback verification."
	if isPhase2 {
		note = "Phase 2 readback verification completed (0 LLM calls)."
	}
	payload := docPrepareToolResponse{
		ActionID:         connectorwire.OutboundEventID(actionID),
		FinalDoc:         finalDoc,
		Applied:          res.Applied(),
		Mode:             mode.String(),
		Status:           status,
		Reason:           reason,
		Outcome:          res.Outcome().Kind().String(),
		AudienceRegister: req.AudienceRegister().String(),
		RawBodySHA256:    sha256HexString(in.RawBody),
		FinalDocSHA256:   sha256HexString(finalDoc),
		PreSendWarnings:  res.PreSendWarnings(),
		ReadbackVerdict:  res.ReadbackVerdict(),
		ProtocolNote:     note,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return proto.TextResult("failed to encode outbound_doc_prepare response", true)
	}
	return proto.TextResult(string(encoded), false)
}

func (c *Component) docPrepareIsPrivate(ctx context.Context, machine, session string, in assistantwire.OutboundDocBriefRequest, req DocBriefRequest) bool {
	var intent outboundcompose.OutboundIntent
	if req.intent != nil {
		intent = *req.intent
	}
	content := JoinPrivacyText(strings.Join([]string{in.Title, in.ChatTitle, in.Ask, in.RawBody}, "\n"), intent)
	if outboundtext.PrivacySignal(content) {
		return true
	}
	if c.host != nil {
		if ph, ok := c.host.(docPreparePrivacyHost); ok && ph.DocPreparePrivate(ctx, machine, session, content) {
			return true
		}
		if todo, ok := c.host.ActiveTodoContext(ctx, machine, session, ""); ok && todo.Restricted() {
			return true
		}
	}
	return false
}

func normalizeMCPDocOperation(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "create":
		return outboundcompose.DocOpNew.String()
	case "update":
		return outboundcompose.DocOpFullDraft.String()
	default:
		return raw
	}
}

func classifyDocPrepareStatus(mode outboundcompose.Mode, in assistantwire.OutboundDocBriefRequest, res ControlledDocResult, isPhase2 bool) string {
	if isPhase2 {
		if v := res.ReadbackVerdict(); v != nil {
			switch v.Status {
			case assistantwire.DocReadbackStatusPassed:
				return "readback_verified"
			case assistantwire.DocReadbackStatusWarned:
				return "readback_warned"
			case assistantwire.DocReadbackStatusError:
				return "readback_error"
			}
		}
		return "readback_verified"
	}
	if mode == outboundcompose.ModeShadow {
		return "shadow"
	}
	if in.Verbatim || in.UserEdited {
		return "verbatim"
	}
	if res.Applied() {
		return "composed"
	}
	if res.Degraded() || res.Outcome().Kind() == outboundcompose.OutcomeSkippedUnconfigured {
		return "degraded"
	}
	return "passthrough"
}
