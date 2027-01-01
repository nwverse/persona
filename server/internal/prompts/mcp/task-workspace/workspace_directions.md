{{if eq .Lang "ja"}}このタスクワークスペースの方向を一覧表示します。id を指定すると、その方向の設定を読み取ります。メインチャットから notes を指定すると、説明の置き換えを本人に確認します。空文字で説明を消去できます。project を id とともに指定すると、その方向のナレッジベースプロジェクト（スラグまたは名前。空文字で解除）の変更を本人に提案します。{{else if eq .Lang "en"}}List directions in this Task Workspace or pass id to read one. From the main conversation, pass notes to ask the owner to approve replacing that direction's notes. An empty string clears them. Read the current notes first so the prior text can be restored. Pass project with id to propose changing the direction's knowledge-base project (a project slug or name, or "" to clear it); the owner approves the change.{{else}}列出此任务工作台的方向，或用 id 读取一个方向。在主对话中提供 notes 可请用户确认替换方向说明。空字符串会清除说明。先读取当前说明，以便恢复。提供 project（项目 slug 或名称，空字符串解除）与 id 可请用户确认修改该方向的知识库项目。{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "id": {"type": "string"},
    "notes": {"type": "string"},
    "project": {"type": "string"}
  }
}
```
