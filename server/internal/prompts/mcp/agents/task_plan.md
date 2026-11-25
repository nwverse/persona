Plan multi-step work. Check machines, KB, Agents, preferences and queue. Main/lead, readonly, user_requested and preapproved work can start now. Other plans or owner_step need 开始. Keep reminders/events separate. Reuse hints find same-directory tasks or idle Agents. Use agent_send if authorized.

Fixed machine_policy rejects unavailable launchers; flexible moves portable work after health failure with reason. Leads own signals, cards, remedies, reviews and cancellation and need supervision_policy. Main owns tasks and needs_user; transfer via agent_transfer. Check duplicates and supervisor. todo_id takes an unassigned task. Issue/PR URLs in title, goal or prompt prevent duplicates. Use continues, todo_id or distinct_from; other hints are advisory.

Briefs preserve the owner's request or started_why. Set goal, done_when and out_of_bounds. Writes need criteria (PR/issue defaults to merged+closed unless PR/draft-only); reads need goal. expect_minutes overrides auto estimate. Manual Agents lack estimate_due. Use continues+continues_why to continue, task_retry for failures and task_scope+scope_revision for approved changes.

Edits require readonly=false and authorized writes. Replace read-only Codex for edits, or agent_send when permissions fit. Claude uses bypassPermissions for both; readonly adds a constraint. Codex/agy read-only use plan unless assistant.readonly_mode=prompt. pi/cursor refuse readonly. role=leader may direct workers via restricted task_plan/task_review; workers cannot delegate.

An explicit repository URL or path takes precedence. Resolve ambiguity via repositories_list/repository_get. Verify machine and checkout despite a binding. Non-repository tasks need no lookup; it is not a mandatory dispatch preflight. Owner chooses terminal cleanup at Start.

Use {"backend":{"operation_id":"<id>"}} with todo_id for a saved workspace. For containers use {"container":{"selected_repo_ids":["<repo_id>",...]}} or {"container":{"operation_id":"<id>"}} with todo_id. Use ready repos. host selects engine.

Workspace: "new" isolates; {"new":{"branch":"task/my-change"}} names the branch. {"existing":"<cwd or workspace_id>","queue":true} selects it. queue:true or owner in after waits FIFO; otherwise returns owner. readonly defaults to "none" (no workspace). Writable Git uses assistant.task_workspace_preference; explicit existing never switches. Reuse clean checkouts with no active Agent or owner. Use the engine. Start previews default task/<todo id>. Failure starts nothing. Keep accepted workspaces. Respect org read-only.

When machine is omitted, use auto-placement constraints. Writes with overlapping scopes may require a choice. Use the selected scope for execution.


wait_seconds observes up to 50s after dispatch. Only an immediately dispatchable single task waits. Inline observation: completed this input's reply, pending question interaction_id, timeout, cancelled, unavailable, interrupted or failed. Results include known input and session IDs. Never answers questions, accepts tasks, resends or cancels. Normal supervision via task_review still applies. Older nodes time out rather than return an unrelated reply.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": [
    "tasks"
  ],
  "properties": {
    "wait_seconds": {
      "type": "integer",
      "minimum": 0,
      "description": "0/omitted: normal receipt"
    },
    "supervisor": {
      "type": "string",
      "description": "optional leader id (assistant.leaders), selected by main; omitted: planning lead or main"
    },
    "tasks": {
      "type": "array",
      "minItems": 1,
      "maxItems": 8,
      "items": {
        "type": "object",
        "required": [
          "title",
          "prompt",
          "role",
          "readonly",
          "user_requested",
          "why"
        ],
        "anyOf": [
          {"required": ["cwd"]},
          {"type": "object", "required": ["workspace", "todo_id"], "properties": {"workspace": {"type": "object", "required": ["backend"]}}},
          {"type": "object", "required": ["workspace"], "properties": {"workspace": {"type": "object", "required": ["container"]}}}
        ],
        "properties": {
          "title": {
            "type": "string",
            "description": "{{if eq .Lang "en"}}Card title in English, under 20 characters.{{else if eq .Lang "ja"}}カードに表示する日本語のタイトル（20文字未満）。{{else}}Card title in Chinese, under 20 characters.{{end}}"
          },
          "context": {"type": "string", "description": "extra facts; no project background"},
          "prompt": {
            "type": "string",
            "description": "goal, bounds and facts; manager adds context, criteria and rules"
          },
          "skip_project_memory": {
            "type": "boolean",
            "description": "default false; true skips project/direction memory in prompt"
          },
          "machine": {
            "type": "string",
            "description": "Machine id; omit for automatic placement."
          },
          "machine_policy": {
            "type": "string",
            "enum": ["fixed", "flexible"],
            "description": "fixed (default) or flexible (health-based moves for portable work)"
          },
          "placement_constraints": {
            "type": "object",
            "additionalProperties": false,
            "description": "Optional auto-placement constraints when machine is omitted.",
            "properties": {
              "os": {"type": "string", "enum": ["linux", "darwin", "windows"]},
              "capabilities": {"type": "array", "maxItems": 16, "items": {"type": "string"}},
              "require_hub": {"type": "boolean", "description": "default false (excludes hub)"},
              "workload": {"type": "string", "enum": ["light", "standard", "heavy"]},
              "candidate_machines": {"type": "array", "maxItems": 32, "items": {"type": "string"}}
            }
          },
          "cwd": {
            "type": "string",
            "description": "Abs or ~/ dir, unless workspace.backend/container supplies it."
          },
          "workspace": {
            "type": ["string", "object"],
            "description": "workspace policy; omit for default; existing: path or workspace id",
            "oneOf": [
              { "type": "string", "enum": ["new", "none"] },
              { "type": "object", "required": ["backend"], "additionalProperties": false, "properties": { "backend": { "type": "object", "required": ["operation_id"], "additionalProperties": false, "properties": { "operation_id": { "type": "string", "minLength": 1 }, "host": { "type": "string" } } } } },
              { "type": "object", "required": ["container"], "additionalProperties": false, "properties": { "container": { "type": "object", "additionalProperties": false, "properties": { "selected_repo_ids": { "type": "array", "minItems": 1, "items": { "type": "string", "minLength": 1 } }, "operation_id": { "type": "string", "minLength": 1 }, "host": { "type": "string" } } } } },
              { "type": "object", "required": ["existing"], "additionalProperties": false, "properties": { "existing": { "type": "string", "minLength": 1 }, "queue": { "type": "boolean" } } },
              { "type": "object", "required": ["new"], "additionalProperties": false, "properties": { "new": { "type": "object", "additionalProperties": false, "properties": { "branch": { "type": "string" } } } } }
            ]
          },
          "launcher": {
            "type": "string",
            "description": "listed launcher; unknown returns choices; default/fallback picks Claude first and explains"
          },
          "host": {
            "type": "string",
            "description": "agy (companion) or enabled engine"
          },
          "model": {
            "type": "string",
            "description": "model id/alias; empty: launcher default"
          },
          "permission": {
            "type": "string",
            "enum": [
              "default",
              "acceptEdits",
              "plan",
              "auto",
              "bypassPermissions"
            ],
            "description": "mode; empty: writable default; TRAE/omp take none"
          },
          "role": {
            "type": "string",
            "enum": ["worker", "leader"],
            "description": "worker or leader (starts/reviews direct workers)"
          },
          "ultracode": {
            "type": "boolean",
            "description": "Large tasks only: slower/costlier multi-agent work, Claude Code 2.1.284+. Never put in title/prompt."
          },
          "multi_issue_report": {"type":"boolean","description":"Only for a report investigating several issues; requires a findings list before park or close."},
          "readonly": {
            "type": "boolean",
            "description": "true only for read-only tasks; false for authorized edits. Adds「本任务只读：不改项目文件、不提交、不对外写入」when true"
          },
          "user_requested": {
            "type": "boolean",
            "description": "True only if user's latest message asked for it."
          },
          "owner_step": {"type": "string", "enum": ["money", "outward", "irreversible"], "description": "money, outward speech, or unagreed irreversible step"},
          "why": {
            "type": "string",
            "description": "{{if eq .Lang "en"}}One-line reason in English for the machine, directory and model.{{else if eq .Lang "ja"}}コンピュータ、ディレクトリ、モデルを選ぶ理由を日本語で一行に記述します。{{else}}Chinese one-line reason for machine, directory and model.{{end}}"
          },
          "done_when": {
            "type": "array",
            "maxItems": 6,
            "items": {
              "type": "string"
            },
            "description": "{{if eq .Lang "en"}}Checkable acceptance results in English, one per entry, shared with the Agent. Nonempty for writable tasks; ignored with continues.{{else if eq .Lang "ja"}}Agent に伝える確認可能な完了条件を日本語で一項目ずつ記述します。書き込み可能なタスクは一つ以上必須です。continues 指定時は無視されます。{{else}}Chinese checkable acceptance results told to Agent, one per entry. Nonempty for writable tasks; ignored with continues.{{end}}"
          },
          "goal": {
            "type": "string",
            "description": "{{if eq .Lang "en"}}Owner's one-line outcome in English. Required for read-only tasks; writable tasks default to the title.{{else if eq .Lang "ja"}}ユーザーが得る結果を日本語で一行に記述します。読み取り専用タスクでは必須です。書き込み可能なタスクで省略した場合はタイトルを使います。{{else}}Owner's one-line Chinese outcome. Required read-only; writable defaults to title.{{end}}"
          },
          "out_of_bounds": {
            "type": "array",
            "maxItems": 6,
            "items": {
              "type": "string"
            },
            "description": "{{if eq .Lang "en"}}Optional forbidden actions or areas in English, one per entry.{{else if eq .Lang "ja"}}任意の禁止事項や対象外の範囲を日本語で一項目ずつ記述します。{{else}}Optional forbidden actions/areas, in Chinese, one per entry.{{end}}"
          },
          "continues": {
            "type": "string",
            "description": "Continue the same todo/brief/criteria, also after failed Start. Requires continues_why. Start releases prior Agents and reopens if closed. Refuse unauthorized takeover, unreachable Agents that cannot be stopped, or open legacy successors."
          },
          "scope_revision": {
            "type": "string",
            "description": "With continues after scope change: exact task_scope scope_revision."
          },
          "continues_why": {
            "type": "string",
            "description": "With continues: reason for stopping/replacing."
          },
          "distinct_from": {
            "type": "array",
            "items": {
              "type": "object",
              "required": [
                "todo_id",
                "reason"
              ],
              "additionalProperties": false,
              "properties": {
                "todo_id": {
                  "type": "string"
                },
                "reason": {
                  "type": "string",
                  "minLength": 1
                }
              }
            },
            "description": "new tasks only: explain each conflicting open todo. Reasons stay in the brief"
          },
          "started_why": {
            "type": "string",
            "description": "Non-owner-requested start reason saved in brief."
          },
          "attachments": {
            "type": "array",
            "maxItems": 8,
            "items": {
              "type": "string"
            },
            "description": "Absolute chat attachment paths (Claude/app); copy and update mentions."
          },
          "expect_minutes": {
            "type": "integer",
            "minimum": 0,
            "description": "Minutes override; 0 uses history or 60m. Review 1×; stuck 1.5× (min 20m); overdue 3× (min 24h)."
          },
          "project": {
            "type": "string",
            "description": "Existing kb_list projects slug/name; no near-duplicates."
          },
          "audience": {
            "type": "string",
            "enum": [
              "human",
              "autonomous"
            ],
            "description": "Optional to-do audience."
          },
          "direction_id": {
            "type": "string",
            "description": "Direction id."
          },
          "part_of": {
            "type": "string",
            "description": "Request todo this is a piece of."
          },
          "after": {
            "type": "array",
            "items": {
              "type": "string"
            },
            "description": "With part_of: prerequisite pieces."
          },
          "todo_id": {
            "type": "string",
            "description": "Open/failed-start todo owned or supervised here with no live Agent. Start releases stopped Agents. Must match continues."
          },
          "inbox_item": {
            "type": "string",
            "description": "Inbox ID or 'none'. Omit for sole eligible handoff, explicit ID if several. No files/replies."
          },
          "tier": {
            "type": "string",
            "description": "Agent preset from 模型档位, resolved at Start. Launcher/model/effort/speed override."
          },
          "speed": {
            "type": "string",
            "enum": ["standard", "fast", "ultrafast"],
            "description": "new-start speed; standard/omitted: default; Codex: fast/ultrafast; Claude Code: fast"
          },
          "effort": {
            "type": "string",
            "description": "Explicit effort; omit for tier/purpose default."
          }
        }
      }
    }
  }
}
```
