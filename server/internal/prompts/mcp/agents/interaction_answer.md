{{if .Sota}}Routed cards only. Answer with exact text/labels, or allow/deny with reason. Owner handles secrets, outward messages, spending, irreversible actions, trust/Bypass.{{else}}Answer routed cards as supervisor/reviewer (including routed internal assistant cards; never your own or a non-routed assistant card). Use wake-up IDs (maintenance session_id may be empty). Prefer answer_items (not with answers): exact question -> offered label(s), terminal label/number, or free text if optionless. Permissions/plans: allow+reason. Saved as task decisions. Owner handles secrets/forms, outward, spend, irreversible, trust/Bypass (ask_escalate).{{template "shared/mcp_language" .}}{{end}}

```json
{
  "type": "object",
  "required": ["machine", "session_id", "interaction_id"],
  "properties": {
    "machine": {
      "type": "string",
      "description": "{{if .Sota}}From agents_list.{{else}}from agents_list{{end}}"
    },
    "session_id": {
      "type": "string",
      "description": "{{if .Sota}}ID or 8-char prefix.{{else}}id/8-char prefix{{end}}"
    },
    "interaction_id": {
      "type": "string",
      "description": "{{if .Sota}}Card ID.{{else}}card id{{end}}"
    },
    "answer_items": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["question", "options"],
        "additionalProperties": false,
        "properties": {
          "question": { "type": "string" },
          "options": {
            "type": "array",
            "minItems": 1,
            "items": { "type": "string" }
          }
        }
      }
    },
    "answers": {
      "type": "object",
      "description": "{{if .Sota}}Legacy; exclusive with answer_items.{{else}}legacy; not with answer_items{{end}}"
    },
    "allow": {
      "type": "boolean",
      "description": "{{if .Sota}}Allow or deny permission/plan.{{else}}allow/deny permission/plan{{end}}"
    },
    "reason": {
      "type": "string",
      "description": "{{if .Sota}}Saved as task decision.{{else}}task decision reason{{end}}"
    }
  }
}
```
