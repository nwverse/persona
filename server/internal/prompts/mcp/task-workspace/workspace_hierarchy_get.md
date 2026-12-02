{{if eq .Lang "ja"}}タスクの親と直属の子を確認します。part_of が空なら親タスクはありません。{{else if eq .Lang "en"}}Read a task's parent and its direct children. An empty part_of means the task has no parent.{{else}}查看任务的父项和直接子项。part_of 为空表示该任务没有父项。{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["task_id"],
  "properties": {
    "task_id": {"type": "string"}
  }
}
```
