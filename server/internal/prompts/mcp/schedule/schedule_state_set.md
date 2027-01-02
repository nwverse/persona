Stage a replacement state note near this run's end. Omit `run_key` for this turn's opening prompt, or copy the 32-hex value after `call schedule_state_set with run_key`, not `schedule_run_id` (`run_...`). `text` is the full state (up to 4096 UTF-8 bytes); keep only cursors and conclusions in the state note; store long lists in the project knowledge base. Saved on confirmed success; else later runs use the last note. An empty string clears it.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["text"],
  "properties": {
    "run_key": { "type": "string" },
    "text": { "type": "string" }
  }
}
```
