Revise title, criteria, modes or estimate. The owner digest keeps the original brief, edits (incl. agent_supervise/agent_send) and reasons. Removed criteria appear at completion. Scope edits are not blocked by wording or review age; privilege expansion needs the recorded `decision_id`, and outward, money and irreversible actions keep their own confirmation. Tell the Agent via agent_send. Scope resets overdue; estimates reset estimate_due.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["todo_id", "change", "why"],
  "properties": {
    "todo_id": {
      "type": "string",
      "description": "Task todo ID."
    },
    "inbox_item": {
      "type": "string",
      "description": "Inbox ID to link to task and Agents."
    },
    "title": {
      "type": "string",
      "description": "New title; omit to keep."
    },
    "change": {
      "type": "string",
      "description": "{{if eq .Lang "en"}}what changes, in one sentence the owner can read (English), e.g. require verification in the test environment only, instead of a staged production rollout{{else if eq .Lang "ja"}}変更内容をユーザーが読める日本語の一文で記述します。例：段階的な本番検証を求めず、テスト環境でのみ検証する{{else}}what changes, in one sentence the owner can read (Chinese), e.g. 「不再要求灰度验证，改为只在测试环境验证」{{end}}"
    },
    "why": {
      "type": "string",
      "description": "{{if eq .Lang "en"}}why, in one sentence (English){{else if eq .Lang "ja"}}理由を日本語の一文で記述します{{else}}why, in one sentence (Chinese){{end}}"
    },
    "work_mode": {
      "type": "string",
      "enum": ["execute", "research", "coordinate"],
      "description": "Omit to keep; research to review/test another PR (no delivery_pr)."
    },
    "decision_id": {
      "type": "string",
      "description": "Bind the owner's grants_execute choice for default-mode execute."
    },
    "completion_mode": {
      "type": "string",
      "enum": ["inherit", "draft", "ready", "landed", "verified"],
      "description": "Omit to keep; never lower, even via inherit."
    },
    "done_when": {
      "type": "array",
      "minItems": 1,
      "maxItems": 6,
      "items": { "type": "string" },
      "description": "Full revised criteria; omit to keep."
    },
    "expect_minutes": {
      "type": "integer",
      "minimum": 0,
      "description": "Minutes from now; omit or 0 to keep."
    }
  }
}
```
