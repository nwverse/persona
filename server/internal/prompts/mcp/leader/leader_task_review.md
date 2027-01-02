Review your direct task_plan workers. accepted requires one met check with evidence per criterion. cancelled closes task and Agent. rework states gaps in note/checks, capped at 10 total. Accept met criteria over low-value churn. needs_user routes approval waits with reason/recommend to your supervisor.{{template "shared/proposal_follow_up" .}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": [
    "todo_id",
    "verdict"
  ],
  "additionalProperties": false,
  "properties": {
    "delivery_review_key": {"type":"string","description":"Latest changed-delivery re-review request key"},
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
    "link": {"type":"string"},
    "todo_id": {
      "type": "string",
      "description": "the worker's task id, as the supervision message and task_plan's answer give it"
    },{{if .CoveredByTask}}
    "covered_by_todo_id": {"type":"string","description":"Optional: another open task already actively carrying the remaining work. Works with accepted or parked; records the worker as covered by it, sends no postponement card, and wakes you for a look-back when the covering task closes or is cancelled."},{{end}}
    "verdict": {
      "type": "string",
      "enum": ["accepted", "rework", "needs_user", "cancelled", "stage"]
    },
    "stage": {"type": "object"},
    "rework_kind": {
      "type": "string",
      "enum": ["external_input", "substantive_new", "repeated_error", "low_roi_edge"],
      "description": "external_input for external inputs or owner scope changes; substantive_new for progress, resets stalled count; other kinds or omission count toward stalled cap."
    },
    "quality_defect": {
      "type": "boolean",
      "description": "With substantive_new, mark a new defect against existing criteria or introduced by the worker. Counts for model escalation."
    },
    "note": {
      "type": "string",
      "description": "rework: what is missing, written to the worker; accepted and cancelled: one line of why"
    },
    "auto_review_waiver": {
      "type": "object",
      "additionalProperties": false,
      "required": ["reason"],
      "properties": {
        "reason": {
          "type": "string",
          "description": "accepted: why override a blocking/failed auto-review"
        }
      }
    },
    "checks": {
      "type": "array",
      "maxItems": 6,
      "items": {
        "type": "object",
        "required": ["criterion", "met"],
        "additionalProperties": false,
        "properties": {
          "criterion": {"type": "string", "description": "one of the task's done_when"},
          "met": {"type": "boolean"},
          "evidence": {"type": "string", "description": "what shows it, or what is missing"}
        }
      },
      "description": "each done_when with whether it is met, and the evidence"
    },
    "reason": {
      "type": "string",
      "description": "needs_user: one sentence on what is to be decided"
    },
    "headline": {"type":"string"},
    "options": {
      "type":"array", "minItems":2, "maxItems":4,
      "description":"Propose options to the supervisor.",
      "items":{"type":"object","required":["label","leads_to"],"additionalProperties":false,
        "properties":{"label":{"type":"string"},"leads_to":{"type":"string"}}}
    },
    "recommend": {
      "type": "string",
      "description": "needs_user: the option you recommend"
    },
    "deferred_scope": {
      "type": "string",
      "maxLength": 600
    },
    "follow_up_todo_id": {
      "type": "string"
    },
    "follow_up_mode": {
      "type": "string",
      "enum": ["done", "fix_now", "decide", "scheduled", "dropped"]
    }
  }
}
```
