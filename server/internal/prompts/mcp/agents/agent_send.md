Main only: `communication_scope` asks phone approval without dispatch; retry after approval without it, optionally with `communication_authorization_id`. Bind the exact Agent, recipients, topic and expiry within 24h; format: `assistant.standing_authorizations`. Grants: `agent_communication`. Never invent consent.

Busy Agents may queue. resume/resume_why resume stopped or unknown Agents; user/exit stops need owner's Resume. Compact full contexts first; unused branches start on first send. /exit or /quit stops, keeps tab; only owner closes other chats' Agents. Unrelated work: agent_start; ask_user if unsure.

New work: done_when in text; give task unless already your open task. Keep own title/update criteria; scope changes restart user_check. Other titles/owners refused; failed sends create no task. Replies omit task; blank fields omitted. Reuse Agent/task for same-feature follow-ups.

dialog_open: dismiss_notice only for Enter-only notices; permissions/pickers need user or interaction_answer.
Use handoff for your stopped to-do; node ack starts result wait. Resume its open unassigned todo_id, never task.
wait_seconds observes up to 50s after dispatch. Inline observation: completed=this input's reply; question=pending interaction_id; timeout/cancelled/unavailable/interrupted/failed plus known input/session IDs. Never answers questions, accepts tasks, resends or cancels. Normal task_review applies; older nodes may time out instead of returning unrelated replies.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["machine", "session_id", "text"],
  "properties": {
    "communication_scope": {"type":"object","description":"Scope per assistant.standing_authorizations"},
    "communication_authorization_id": {"type":"string"},
    "wait_seconds": {
      "type": "integer",
      "minimum": 0,
      "description": "0/omitted: normal receipt"
    },
    "machine": {
      "type": "string"
    },
    "session_id": {
      "type": "string"
    },
    "text": {
      "type": "string"
    },
    "inbox_item": {
      "type": "string",
      "description": "Inbox ID to link; omit to skip."
    },
    "resume": {
      "type": "boolean",
      "description": "Resume with context; text is first message"
    },
    "resume_why": {
      "type": "string",
      "description": "shown to the user"
    },
    "todo_id": {
      "type": "string",
      "description": "resume: own open unassigned to-do; omit for task adoption"
    },
    "dismiss_notice": {
      "type": "boolean",
      "description": "Enter-only notice, no options: press Enter before send; other dialogs refuse."
    },
    "attachments": {
      "type": "array",
      "maxItems": 8,
      "items": { "type": "string" },
      "description": "Only owner-given absolute image/file paths from this conversation; copy to Agent, append to text and update mentions."
    },
    "handoff": {
      "type": "object",
      "required": ["todo_id", "receiving_todo_id", "head", "check", "until"],
      "additionalProperties": false,
      "properties": {
        "todo_id": { "type": "string" },
        "receiving_todo_id": { "type": "string" },
        "head": { "type": "string", "description": "Full candidate commit ID" },
        "check": { "type": "string" },
        "until": { "type": "string", "description": "Duration or RFC 3339 deadline" }
      }
    },
    "task": {
      "type": ["object", "null"],
      "description": "New work: main/lead adopts first; null for reply",
      "additionalProperties": false,
      "properties": {
        "title": {
          "type": "string",
          "description": "{{if eq .Lang "en"}}the task in a short line (English, under 20 characters){{else if eq .Lang "ja"}}短いタスク名（日本語、20文字未満）{{else}}the task in a short line (Chinese, under 20 characters){{end}}"
        },
        "done_when": {
          "type": "array",
          "maxItems": 6,
          "items": { "type": "string" },
          "description": "Checkable results: merged PR, sheet link, live answer"
        },
        "expect_minutes": {
          "type": "integer",
          "description": "Minutes from now; overrun without progress is stuck"
        }
      }
    }
  }
}
```
