{{if .Sota}}List scheduled follow-ups and routines with IDs and end times.{{else}}List follow-ups and routines by ID.{{template "shared/mcp_language" .}}{{end}}

```json
{
  "type": "object",
  "properties": {
    "scope": {
      "type": "string",
      "enum": [
        "own",
        "space",
        "main",
        "all"
      ]
    },
    "space": {
      "type": "string"
    }
  }
}
```
