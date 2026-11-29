验收标准（逐条核对）：
{{range .Criteria}}- {{.}}
{{end}}逐项报告满足、未满足或已移除，并附证据。调查附来源，议题附链接，改动附测试，部署附环境和验证。说明缺失或不适用的证据。

这些是任务的端到端完成条件，不是你本轮必须独自完成的动作。自己的可执行工作完成后，如果只剩外部 review、合并、审批或你本轮无法推进的远程 CI，请用 `report_to_supervisor` 报告 `delivery_pr`（完整 PR URL）、`phase: "waiting"` 和 `wait_state`（例如 `waiting_on: "external"`，目标是该 PR，并填写 `reason`），然后立即结束本轮；不要用 sleep 或反复执行 `gh pr view`、`gh issue view`、`gh run view`、tail 日志等方式原地轮询。supervision 可以停靠任务并在外部事件发生时唤醒它。
