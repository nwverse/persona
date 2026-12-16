{{if eq .Lang "ja"}}channel auto|work|portrait|life|people|all。project は work 優先。scope.personal は人物優先。tag=space:slug{{else if eq .Lang "en"}}channel auto|work|portrait|life|people|all. project selects work. scope.personal favors portraits. tag=space:slug{{else}}channel auto|work|portrait|life|people|all project优先走work scope.personal优先画像 tag=space:slug{{end}}{{template "shared/mcp_language" .}}

```json
{"type":"object","properties":{"after":{"type":"string"},"limit":{"type":"integer"},"by":{"type":"string"},"trust":{"type":"string"},"status":{"type":"string"},"tag":{"type":"string"},"project":{"type":"string"},"channel":{"type":"string"},"scope":{"type":"object"}},"additionalProperties":false}
```
