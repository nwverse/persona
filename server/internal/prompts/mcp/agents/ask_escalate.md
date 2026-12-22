{{if .Sota}}Escalate card to owner (secrets/spend/delete/outward/irreversible/goal). Pass todo_id or interaction_id.{{else}}Escalate routed cards only for owner decisions (secrets, spend, delete, outward, irreversible, goal changes); else use interaction_answer. Pass todo_id or interaction_id. Decisions need recommend, prior_decision, new_context (personal/secret/form exempt). Ask once.{{template "shared/mcp_language" .}}{{end}}

```json
{
  "type": "object",
  "required": ["reason"],
  "properties": {
    "links": {
      "type": "array",
      "maxItems": 4,
      "items": {
        "type": "object",
        "required": [
          "label",
          "url"
        ],
        "properties": {
          "label": {
            "type": "string"
          },
          "url": {
            "type": "string"
          }
        }
      }
    },
    "link": {"type": "string"},
    "todo_id": {
      "type": "string"
    },
    "interaction_id": {
      "type": "string"
    },
    "reason": {
      "type": "string"{{if not .Sota}},
      "description": "owner decision and why"{{end}}
    },
    "recommend": {
      "type": "string"{{if not .Sota}},
      "description": "recommendation"{{end}}
    },
    "prior_decision": {
      "type": "string"{{if not .Sota}},
      "description": "prior stance/date or none"{{end}}
    },
    "new_context": {
      "type": "string"{{if not .Sota}},
      "description": "change/gap since prior"{{end}}
    },
    "why_owner": {
      "type": "string",
      "enum": ["irreversible", "visible_to_others", "priority", "acceptance", "only_owner_knows"]{{if not .Sota}},
      "description": "irreversible/visible_to_others/only_owner_knows push; others wait"{{end}}
    },
    "p0": {
      "type": "boolean"{{if not .Sota}},
      "description": "urgent; pushes under grading"{{end}}
    }
  }
}
```
