{{if eq .Lang "ja"}}このタスクワークスペースに保存したリポジトリを一覧表示します。add を指定すると、登録前に本人の確認を求めます。save_mode を reference にすると、プロバイダーで検証せず参照先として保存します。{{else if eq .Lang "en"}}List the repositories saved in this Task Workspace. Pass add to ask the owner to approve saving one. Use save_mode "reference" for an address saved without provider verification. The owner can remove a saved binding in repository settings.{{else}}列出此任务工作台已保存的仓库。提供 add 可请用户确认新增绑定。使用 save_mode "reference" 可将地址保存为未经提供方验证的引用。用户可以在仓库设置里解除绑定。{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "add": {
      "type": "object",
      "additionalProperties": false,
      "required": ["url"],
      "properties": {
        "url": {"type": "string"},
        "provider": {"type": "string"},
        "name": {"type": "string"},
        "aliases": {"type": "array", "items": {"type": "string"}},
        "purpose": {"type": "string"},
        "clone_url": {"type": "string"},
        "task_workflow": {"type": "string", "enum": ["isolated", "shared_branch"]},
        "agent_check_url": {"type": "string"},
        "save_mode": {"type": "string", "enum": ["reference"]}
      }
    }
  }
}
```
