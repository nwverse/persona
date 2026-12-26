# Token usage

A navigation page and an overview card for how many tokens each of your computers runs, kept for 400 days — longer than the hub, which holds about a week.

The page has three tabs:

- **总览** — today's, 7-day and 30-day totals, each against the period before it; a daily bar chart for 7, 30 or 90 days; the top models, machines and launchers, with the rest folded into 其他.
- **明细** — the same ranges filtered by machine, model or launcher, one row per day. 「显示 CSV 文本」 shows the rows as CSV text in a code block on the page, to copy into a spreadsheet: the extension protocol has no way to hand the apps a file (an action answers with a view, a toast, a link, a page or lines).
- **预算** — a daily or weekly limit, for one model or for everything, with the share used so far.

The overview card, titled 「Token 用量 · 概况」 so that the hub's settings page does not list it as a second 「Token 用量」, shows today's total against the 7-day daily average and the model that used the most today.

Numbers are written in K and M. The page redraws itself once a minute and is readable at a phone's width.

## Where the numbers come from

Only the hub's existing endpoints, nothing added for this extension:

- `GET /api/v1/machines` for the computers, and `GET /api/v1/machines/{id}/usage?range=1h|24h|7d` for each one's usage per minute, model and launcher (the `machines.read` scope).
- `usage.gateway_accounts` for the account-pool gateways' quota, shown on the overview when the hub provides it and hidden when it does not (the `usage_gateways` permission).

The extension checks each computer every 10 minutes. It asks for the last 7 days on startup and normally reads the last 24 hours after that. If a computer has gone too long without a successful sync for the 24-hour window to cover the gap, the extension asks for the available week again. Other computers keep their usual schedule. Each minute's total for a model and launcher replaces the previous value, so repeated pulls do not count it twice.

## What is stored

Usage is kept for 400 calendar days in one compact JSON file in the extension's data directory. Minute buckets cover the latest recorded date and the preceding eight calendar days. Older dates retain hourly totals per machine, model and launcher. A write takes an exclusive `flock` and replaces the file atomically when usage changes. The first such write also upgrades a legacy minute-only file.

Budgets and the record of sent alerts live in a second file in the same directory. The assistant and the extension take the same directory lock before reading and updating this file, so simultaneous changes preserve each other. Read-only queries still use the last complete snapshot. Invalid or unsupported files are left untouched.

If the budget file contains unknown fields or more than one limit for the same model and period, budget edits and alerts pause. Keep a copy of the file before repairing it. Restore a compatible file with one limit per scope. The next read picks up the correction without a restart.

## Budgets and alerts

A budget alerts through `POST /api/v1/notify` (the `notify` scope) at 80% and at 100%, each once per day. A model whose current hour is more than five times its average for that same hour over the past seven days alerts once that day too. Alerts already sent are remembered, so the same one is not sent again the same day.

## The assistant

Omit `model` to target the global budget. For a single model, pass its name in `model`.
Unknown fields and null arguments return a tool error before any budget changes.
Omit `group_by` for all summary groups. The ranking size `n` defaults to 8 and accepts 1 through 50.

`token-usage mcp` serves five tools on stdio: `usage_summary`, `usage_top` and `budget_status` are read-only and run without asking; `budget_set` and `budget_delete` change a budget. The skill `skills/token-usage` tells the assistant when to use them. The server needs the `token-usage` binary on `PATH` or in `~/bin`, or `PERSONA_TOKEN_USAGE_BIN` pointing at it.
