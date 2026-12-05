Refresh the adaptive UI v14 canvas for the open Persona todo you are currently assigned to. Use only at meaningful progress, blocker, or verification points, not every turn. The server derives the current todo, conversation provenance, generator identity, and source revision; an optional todo_id is only an assertion and a different todo is refused. The View is at most 32 KiB and declarative UI v14 only: no html, named pages, secret fields, image refs, or row/tile controls. Local View.model, $expr, control_bar, and Action.set are supported. summary is the mandatory plain-text conclusion used by text_only and legacy clients. If visual_answers_density is text_only, do not spend turns generating visuals; existing visuals are hidden and their summary with the factual timeline remains available. Returns {todo_id, stale, updated_at} or the real validation/storage error.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["view", "summary"],
  "properties": {
    "todo_id": {"type": "string", "description": "Optional assertion of your currently assigned todo; any other todo is refused."},
    "view": {"type": "object", "description": "A single-canvas declarative UI v14 View, <=32 KiB. No html, pages, secret fields, image refs, or row/tile controls."},
    "summary": {"type": "string", "minLength": 1, "description": "Current plain-text conclusion and next step, always available in text_only mode."}
  }
}
```
