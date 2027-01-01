Stage this recurring run's replacement state note near its end. `run_key` is optional: omit it and the hub binds the call to the scheduled prompt that opened the current turn (a newer prompt queued behind the running turn does not bind it). When you supply it, copy the 32-hex value after `call schedule_state_set with run_key` in the scheduled prompt, not the schedule run ID (`schedule_run_id`, `run_...`); a key from a superseded earlier run is rejected. `text` is the full state (up to 4096 UTF-8 bytes); keep cursors and reported results. The hub saves the draft after confirming success; otherwise later runs use the last saved note. An empty string clears it when saved.{{template "shared/mcp_language" .}}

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
