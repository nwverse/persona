{{if .Sota}}Read task state, acceptance criteria and current progress by ID. Omit view (or use "summary") for routine supervision; use view "full" only when complete notes or brief history are needed.{{else}}{{if eq .Lang "ja"}}ID でタスクの状態、受け入れ基準、現在の進捗を確認します。通常は view を省略（summary）し、完全なメモや経緯が必要なときだけ view "full" を使います。ID が不明なら task_list を使います。{{else if eq .Lang "en"}}Read a task's state, acceptance criteria and current progress by ID. Omit view (or use "summary") for routine supervision; use view "full" only for complete notes or brief history. Use task_list to find the ID.{{else}}按 ID 查看任务状态、验收标准和当前进展。日常督办省略 view（默认 summary）；仅在需要完整备注或简报历史时使用 view "full"。可用 task_list 查找 ID。{{end}}{{end}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["id"],
  "properties": {
    "id": {"type": "string"},
    "view": {"type": "string", "enum": ["summary", "full"], "description": "summary (default) keeps current state, criterion status, recent progress and links while trimming history; full returns complete notes and brief records."}
  }
}
```
