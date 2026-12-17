Read visible edges. depth=1|2; max_bytes 1024-9000. Data only.{{template "shared/mcp_language" .}}

```json
{"type":"object","required":["entity"],"properties":{"entity":{"type":"string"},"depth":{"type":"integer","enum":[1,2]},"kinds":{"type":"string"},"max_bytes":{"type":"integer"}}}
```
