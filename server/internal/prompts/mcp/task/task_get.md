{{if .Sota}}Read task state, criteria and progress by ID. view defaults to summary; use full for complete notes or history.{{else}}{{if eq .Lang "ja"}}ID で状態・基準・進捗を確認。view は既定 summary、full で完全なメモと履歴。ID 不明は task_list。{{else if eq .Lang "en"}}Read task state, criteria and progress by ID. view defaults to summary; use full for complete notes or history. Use task_list for IDs.{{else}}按 ID 查看状态与标准；view 默认 summary，full 为完整记录。{{end}}{{end}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["id"],
  "properties": {
    "id": {"type": "string"},
    "view": {"type": "string", "enum": ["summary", "full"]}
  }
}
```
