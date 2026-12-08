Register a durable wait for this Agent's own current task and end the turn instead of polling. Use it for a deployment, batch job, pull request, another Agent or any other externally observable result. The hub performs read-only checks without a model and resumes this exact session when the condition is met or `until` passes; on timeout the supervisor is notified too. While the wait is active, ordinary stalled/no-progress nudges for this task are suppressed. Exactly one condition is required: `watch` (an existing command check), `url` with `pr_event`, or `deploy_contains`. Command watches use the same computer/command approval rules as blocked reports and run at least 60 seconds apart. Do not use this for a short local sleep, an owner decision, or work this Agent can still do now. Repeating the call for the same active wait returns the existing registration.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["reason"],
  "properties": {
    "reason": {"type": "string", "minLength": 1, "maxLength": 200, "description": "What external result is awaited, in one sentence."},
    "until": {"type": "string", "description": "Timeout as a duration such as 30m, 2h or 1d, or an RFC 3339 time; 1h by default, 1m–30d."},
    "target": {"type": "string", "maxLength": 200, "description": "Optional name of the person, system or object being awaited."},
    "watch": {
      "type": "object",
      "description": "A read-only command observation. Its first changed result establishes the baseline; match and exit_code=0 require a successful command.",
      "required": ["machine", "command", "trigger"],
      "properties": {
        "machine": {"type": "string", "minLength": 1},
        "command": {"type": "string", "minLength": 1, "maxLength": 4096},
        "interval_s": {"type": "integer", "minimum": 60, "maximum": 2592000, "description": "Defaults to 300."},
        "timeout_s": {"type": "integer", "minimum": 1, "maximum": 120, "description": "Defaults to 30."},
        "trigger": {"type": "string", "enum": ["exit_code", "changed", "match"]},
        "exit_code": {"type": "integer", "enum": [0, 1], "description": "For exit_code; defaults to 0. Other exit statuses are execution failures."},
        "match": {"type": "string", "minLength": 1, "maxLength": 2048, "description": "Literal output text for trigger=match."}
      },
      "additionalProperties": false
    },
    "url": {"type": "string", "description": "PR/MR URL for pr_event."},
    "pr_event": {"type": "string", "enum": ["merged", "terminal", "terminal_or_review"], "description": "Required with url. Support depends on the existing provider; terminal_or_review requires GitHub."},
    "deploy_contains": {
      "type": "object",
      "description": "Wait until the running local hub build contains a full commit. Only local_hub / nwverse/persona is accepted.",
      "required": ["environment", "repository", "commit"],
      "properties": {
        "environment": {"type": "string", "const": "local_hub"},
        "repository": {"type": "string", "const": "nwverse/persona"},
        "commit": {"type": "string", "minLength": 40, "maxLength": 40, "pattern": "^[0-9a-fA-F]{40}$"}
      },
      "additionalProperties": false
    }
  },
  "additionalProperties": false
}
```
