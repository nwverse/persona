Send; busy Agents may queue. Resume and give resume_why after a stop, even an unknown one. User or exit stops require owner Resume. Give task for new supervision. Compact near the limit. Start unrelated work via agent_start; ask_user when unsure. First send starts unused branch. Only /exit or /quit stops an Agent with its tab kept. Owners close other chats' Agents.

For dialog_open, retry with dismiss_notice only when Enter alone closes the notice. For permissions and pickers, tell the user or use interaction_answer.

For new supervised work, put done_when in task. More on your own task keeps its title and updates criteria. A different title, owner to-do or another chat's task is refused. Failed sends create nothing. Omit task for replies, nudges and decisions; null or blank fields count as omitted.

Use handoff for your stopped task; node ack starts wait. Resume onto the Agent's own open task with todo_id, never task.

wait_seconds observes up to 50s after dispatch. Inline observation: completed this input's reply, pending question interaction_id, timeout, cancelled, unavailable, interrupted or failed. Results include known input and session IDs. Never answers questions, accepts tasks, resends or cancels. Normal supervision via task_review still applies. Older nodes time out rather than return an unrelated reply.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["machine", "session_id", "text"],
  "properties": {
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
      "description": "Inbox ID; for this conversation's eligible handoffs, omit for one, specify for several."
    },
    "resume": {
      "type": "boolean",
      "description": "resume this stopped agent with its context, text as its first message"
    },
    "resume_why": {
      "type": "string",
      "description": "shown to the user"
    },
    "todo_id": {
      "type": "string",
      "description": "with resume: the stopped Agent's open unassigned to-do to re-link; omit for task adoption"
    },
    "dismiss_notice": {
      "type": "boolean",
      "description": "Press Enter first to close a notice that only says \"Enter to continue\" (no options). Any other dialog still refuses the send."
    },
    "attachments": {
      "type": "array",
      "maxItems": 8,
      "items": { "type": "string" },
      "description": "absolute paths of pictures/files the user gave in this conversation (Claude Code path or app attachment); copied to the agent, appended to its message with mentions updated; others refused"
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
      "description": "new work: make it your supervised task first (main or a lead); null for a reply",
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
          "description": "results you can check when it says it is done (a PR merged, a sheet's link, what the live system answers)"
        },
        "expect_minutes": {
          "type": "integer",
          "description": "how long it should take from now; longer without progress counts as stuck"
        }
      }
    }
  }
}
```
