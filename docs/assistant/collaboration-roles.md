# Collaboration roles and turn checkpoints

Two Labs trials extend a task and a session without changing the defaults: **Collaboration roles** gives a task an
ordered, durable multi-role stage pipeline and an in-task role hot-swap; **Workspace checkpoint rewind** restores a
turn's working tree from its hidden Git ref after the conversation was rewound. Both are off until the owner turns them
on in Settings › Labs, and while off they make no request and change no screen or menu.

## Collaboration roles (Labs `collaboration_roles`)

### The document

One `todo_role_pipelines` row per to-do (`server/internal/db/migrations/manager`), a JSON document served by the
manager:

```json
{
  "todo_id": "todo_…",
  "stages": [
    {"id": "investigate", "kind": "investigate", "role": "@codeinsight", "readonly": true, "contract": {"artifact": true}},
    {"id": "implement", "kind": "implement", "role": "@dev", "worktree": true, "contract": {"commit": true}},
    {"id": "review", "kind": "review", "role": "@review", "contract": {"commit": true, "verdict": true}}
  ],
  "max_rework_rounds": 2,
  "state": "running",
  "current": 1,
  "rework_rounds": 0,
  "attempts": [],
  "reworks": [],
  "hot_swaps": []
}
```

The catalog (`GET /api/v1/assistant/collaboration-roles`) is a read-only projection of the live worker roles of
`GET /api/v1/model-roles` (Settings › Models › Collaboration roles). Those roles are the one source: each entry's
`@handle`, display name, description, delegation mode, read-only constraint, real launcher/runtime/channel/model/
effort and ordered candidate chain all come from it, and the system `@supervise` role is left out because it cannot
be dispatched. Nothing is hardcoded per handle. A stage's defaults follow its kind: investigate is read-only and
hands on an artifact; implement isolates the worktree and hands on a commit; verify hands on a verdict; review names
the exact commit and a `pass` or `changes` verdict.

A worker role may carry optional stage defaults of its own (all omitted by older clients, and omitted means "follow
the handle and kind"):

| Field | Meaning |
| --- | --- |
| `pipeline_kind` | The stage kind this role takes in a pipeline: investigate, design, implement, verify, review or custom. |
| `pipeline_worktree` | Run the stage in its own worktree. The server writes false when the role is read-only or the kind is review/verify. |
| `pipeline_contract` | The default contract: `artifact`, `commit`, `verdict` and/or `summary`. Empty follows the kind. |

Without them, a handle names its defaults: `codeinsight` investigates, `review` reviews, `qa`/`verify` verify,
`architect`/`design` design, another read-only role investigates, and another writable role implements in a worktree.
These defaults apply to the pipeline projection only; the role's stored `readonly` remains its hard dispatch
constraint everywhere.

The retired `PUT /api/v1/assistant/collaboration-roles` and the `collaboration_role_catalog` settings field stay for
N-1 clients. The PUT accepts the old body and answers the projection without storing a second catalog; the settings
field decodes and is written back untouched but is never read as a role source.

### Where it appears

A task with a pipeline shows one quiet stage line at the top of its chat (TaskPanel, the standalone Agent page and the
task detail). A task without a pipeline draws nothing at all: no banner, no empty state and, when the task list
already says it has none, no loading strip and no pipeline request. The plan card keeps the "single Agent / role
pipeline" choice, and `task_plan.role_pipeline` can start one directly.

Upgrading an open single-Agent task by hand is a low-frequency secondary action: with the Labs switch on, its `⋯`
menu offers **Run as a role pipeline…**, which opens a dialog with the stage composer. If the task already has a
running Agent, the dialog explains that Stage 1 goes to that same Agent by default unless an Ensemble Agent is
selected. There is no permanent button in the chat header.

### Personal Agents in a pipeline

In the Web stage composer, choose a role, then reopen its menu and pick a new or existing writable
conversation under **Ensemble**. A paired owner can search longer lists by name. Choosing the same role
again restores its configured runtime without resetting the contract. The optional
`personal_agent` field identifies the account by `account_id` and optionally a `session_key`. It changes the
executor, not the role or its evidence requirements. Stages requiring an isolated local worktree, including
implementation, stay on terminal Agents. A read-only instruction in a personal conversation is not a local
filesystem sandbox. Only share material the chosen service should see.

The composer reads `GET /api/v1/assistant/collaboration-roles?personal_agents=1` separately so discovery cannot
hold up ordinary role selection. The manager checks availability against the live connector again before sending.
A paired owner's direct start can initiate the first turn. Later stages and plan starts wait for **Send to Agent**
unless the existing session has a background follow lease. This action posts the displayed `expected_revision`
to `POST /api/v1/todos/{id}/pipeline/dispatch`. The connector still makes the final authorization and confirmation
decision. Neither a saved device ID nor a fallback terminal can authorize a later turn.

Each turn hands over the task title, bounded notes, stage instructions and relevant previous evidence. The manager
stores the dispatch before sending, polls the chosen session and accepts only a complete assistant JSON receipt
with the matching turn ID. A normal chat reply, a stale turn or an idle status cannot pass a stage. The same
contract, commit check, rework budget and supervisor review apply. A role switch keeps the conversation but retires
the old turn; a cancellation stops tracking without deleting the conversation. If delivery is uncertain, check the
conversation before retrying. No receipt within 24 hours moves the pipeline to Needs you.

### Receipts and progression

An agent reports a stage with `report_to_supervisor`: `head` (a full 40- or 64-character commit SHA) for implement and
review, `artifact_ref` for investigate, and `verdict` (`pass` or `changes`) for review. A review must name the exact
commit the implementing stage reported. A receipt is accepted only when the stage's contract holds; an accepted
non-final stage advances the pipeline and the next stage's prompt is sent to the agent already working the task. The
final review's `pass` moves the pipeline to `pending_review`; nothing is inferred from an agent merely stopping.

A review's `changes` sends the work back to the previous stage, at most `max_rework_rounds` times, carrying the review's
findings, the commit and the summary. At the cap, or on a blocked report, the pipeline moves to `needs_user`.

The same transitions are available over REST for apps and tests:

| Route | Meaning |
| --- | --- |
| `GET /api/v1/todos/{id}/pipeline` | the document, 404 when none |
| `POST /api/v1/todos/{id}/pipeline` | create it (the default Bug Fix template from the task screen uses this) |
| `POST /api/v1/todos/{id}/pipeline/receipt` | one stage receipt; answers the decision |
| `POST /api/v1/todos/{id}/pipeline/hot-swap` | switch the current stage's role in place |
| `POST /api/v1/todos/{id}/pipeline/cancel` | stop it |

Every write is compare-and-set on the row's revision, so a receipt based on a stale view is refused (`pipeline_conflict`)
and retried once. The document survives a Manager restart because the row is the state.

### In-task role hot-swap

`hot-swap` changes the current stage's role (and optionally its runtime, model or launcher) without opening a session:
the workspace, the worktree and the permission ceiling stay. The agent already working the task receives a compact
handoff with the previous stage's last accepted conclusion and any open rework findings; `handoff_sent` records whether
the node confirmed the send. Side sessions keep working as before.

## Workspace checkpoint rewind (Labs `workspace_checkpoint_rewind`)

A finished turn's working tree is already captured in a hidden commit under
`refs/persona/checkpoints/<session>/<turn>` (`server/internal/node/checkpoint.go`). With this switch on, the message
Rewind menu loads the session's checkpoints (`GET /api/v1/sessions/{mid}/{sid}/checkpoints`) and offers **Code and
conversation (checkpoint)** beside **Conversation only**. Choosing it sends `checkpoint_turn` with
`restore: "code_and_conversation"`.

The hub makes the order safe:

1. The target turn is proved to exist on the node before anything moves.
2. The conversation is rewound first (the existing node `session.rewind`).
3. Only after that succeeds is the working tree restored from the checkpoint.

A conversation rewind that fails or is blocked leaves every file untouched. A restore writes a safety snapshot first,
`refs/persona/checkpoints/<session>/pre-restore-<unixnano>`, so the restore itself is reversible, then puts back the
files that differ and removes the untracked files created after the turn. It uses a private index throughout: HEAD,
branches, the real index, commit history and unrelated repositories are never modified. The answer carries the restored
files, their counts and the backup ref; the rewound prompt goes back into the composer.

When the switch is off, no checkpoint read is made, the menu shows its existing two choices, and the first screen
bundle is unchanged: both the checkpoint loader and the role pipeline UI are loaded on demand.

## Rollout

Both switches are per-assistant, saved with the usual compare-and-set (`expected_collaboration_roles`,
`expected_workspace_checkpoint_rewind`). Turning one off hides its UI and stops its new work; stored pipelines and
checkpoint refs stay. The collaboration routes refuse with `collaboration_roles_off` while their switch is off.
