{{if eq .Lang "ja"}}記憶 channel auto|work|portrait|life|people|all。tag または space:<slug>。scope.personal は人物優先{{else if eq .Lang "zh-Hans"}}记忆 channel auto|work|portrait|life|people|all。tag 或 space:<slug>。scope.personal 优先画像{{else}}memory[] channel auto|work|portrait|life|people|all; tag or space:<slug>; scope.personal favors portraits{{end}}{{template "shared/mcp_language" .}}

```json
{"type":"object","properties":{"after":{"type":"string"},"limit":{"type":"integer"},"by":{"type":"string"},"trust":{"type":"string"},"status":{"type":"string"},"tag":{"type":"string"},"project":{"type":"string"},"channel":{"type":"string"},"scope":{"type":"object"}},"additionalProperties":false}
```
