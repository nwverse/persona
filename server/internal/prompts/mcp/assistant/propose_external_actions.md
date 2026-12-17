1-8 Lark/Feishu texts, one review; no sends. Exact command/account/path/query/text; path sans /agent/v1, query only ol_account. After approval run once; no extra fields, inferred consent or retry. No other sends.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["items"],
  "additionalProperties": false,
  "properties": {
    "items": {
      "type": "array",
      "minItems": 1,
      "maxItems": 8,
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["connector", "command", "account", "path", "text"],
        "properties": {
          "connector": {"type": "string", "enum": ["lark"]},
          "command": {"type": "string"},
          "account": {"type": "string"},
          "path": {"type": "string"},
          "query": {"type": "string"},
          "text": {"type": "string"}
        }
      }
    }
  }
}
```
