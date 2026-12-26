{{if eq .Lang "ja"}}方向の現在の OKR 周期、指標ごとの最新の対帳結果、独立した四つの権限、最近の归因変化を読みます。tenure_id を省略すると、その方向の正規スコープを自動的に解決します（過去の任期を明示すれば履歴も読めます）。読み取りだけで、採集や提案、通知を開始しません。{{else if eq .Lang "en"}}Read a direction's current OKR cycle, the latest reconciliation for every metric, the four independent controls and recent attribution changes. If tenure_id is omitted, the direction's authoritative scope is resolved automatically; pass an explicit historical tenure_id to read an earlier tenure. This is read-only: it never starts collection, proposals or notifications.{{else}}读取方向当前的 OKR 周期、各指标的最新对账结果、四项独立权限和近期归因变化。省略 tenure_id 时自动解析该方向的权威归属范围；传入历史 tenure_id 仍可读取旧任期记录。该工具只读，不会启动采集、提案或通知。{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"}
  }
}
```
