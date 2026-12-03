# Architecture overview

Persona connects everyday Assistant conversations with Agents running on your
computers. Start with the pictures; source tables and linked guides provide the
details. Diagrams use ASCII, at most 80 columns. `[P]` marks a proposal, not a
shipped guarantee. Double arrows show control; single arrows show events/data.

## 1. System map

<!-- diagram:overview -->
```text
 CLIENTS                 HUB DEPLOYMENT (typical)       EXECUTION MACHINES
                                                       dev VM / AIO VM /
                                                       laptop / container
phone / watch           +---------------------------+
   \  |                 | hub                       |
    \ |    HTTPS/WSS    | transport / auth /        |
web --+---------------> | fan-out / push            |   +----------------------+
desktop / extension     |          |                |<=>| node                 |
                        |          v                |   | +------------------+ |
                        | managers: business        |   | | terminal host:   | |
                        | assistant / devices /     |   | | herdr pane       | |
IM / mail connectors -->| extensions / ...          |   | +------------------+ |
                        |          |                |   | | headless:        | |
                        |          v                |   | | Claude / Codex   | |
                        | manager stores            |   | | app-server /     | |
                        | conversations / tasks /   |   | | runtime driver   | |
                        | knowledge (files)         |   | +--------+---------+ |
                        +---------------------------+   |          |           |
                                                        | Agent engines        |
                                                        | + native transcripts |
                                                        +----------------------+
                                                                   |
                                                           models / tools (MCP)

Managers may run separately; node RPC can travel through Persona Link.
```

<!-- /diagram:overview -->

The middle column is a typical deployment, not a required co-location: managers
can run separately. The hub handles transport/authentication/routing; managers
own business state. Node RPC can use Persona Link or other supported paths.
"Container" is an execution role, not automatic provisioning or universal host
compatibility. Model/tool dependencies do not imply that all external tools are
mediated by Persona.

| Layer | Where to look in the repository |
| --- | --- |
| Entrypoints | [`apple/`](../../apple/), [`android/`](../../android/), [`harmony/`](../../harmony/), [`web/`](../../web/), [`desktop/`](../../desktop/) |
| Hub control plane | [`hub/`](../../server/internal/hub/) for transport; [`assistant/`](../../server/internal/assistant/), [`devices/`](../../server/internal/devices/), [`extmgr/`](../../server/internal/extmgr/) for business domains |
| Machine / node | [`node/`](../../server/internal/node/), [`link/`](../../server/internal/link/), [`nodeclient/`](../../server/internal/nodeclient/) |
| Session hosting | [`host/`](../../server/internal/host/), [`node/hostherdr.go`](../../server/internal/node/hostherdr.go); headless paths in [`node/assistant.go`](../../server/internal/node/assistant.go), [`node/assistant_codex.go`](../../server/internal/node/assistant_codex.go), [`node/runtimehost.go`](../../server/internal/node/runtimehost.go) |
| Agent engine | Node adapters above and [`integrations/`](../../integrations/); engine selection follows the [launcher contract](../integrations/launchers.md) |
| Models / tools | [`node/launcherenv.go`](../../server/internal/node/launcherenv.go), [`node/gateproxy.go`](../../server/internal/node/gateproxy.go), [`node/assistant_mcp.go`](../../server/internal/node/assistant_mcp.go), [`mcpserver/`](../../server/internal/mcpserver/) |

### Layers and state ownership

```text
+----------------------------------------------------------------+
| ENTRY: apps / web / connector and channel entry points         |
+----------------------------------------------------------------+
                                | shared product boundary
                                v
+----------------------------------------------------------------+
| CONTROL: hub transport + owning managers                       |
| Conversations / tasks / approvals / supervision / knowledge    |
| Durable business state; history has coverage limits            |
+----------------------------------------------------------------+
                                | Link / node RPC
                                v
+----------------------------------------------------------------+
| MACHINE: node inventory / sessions / placement target          |
+----------------------------------------------------------------+
                |                                |
                v                                v
+------------------------------+  +------------------------------+
| HOST: terminal / herdr pane  |  | HOST: headless / runtime     |
| Person can take over         |  | No terminal needed           |
+------------------------------+  +------------------------------+
                +---------------+----------------+
                                v
+----------------------------------------------------------------+
| ENGINE: Claude Code / Codex / registered runtime               |
| Native session + workspace: local, not always reconstructible  |
+----------------------------------------------------------------+
                                |
                                v
+----------------------------------------------------------------+
| MODELS / TOOLS: providers / Persona MCP / owning services      |
+----------------------------------------------------------------+
```

Native execution state is local and may be irreplaceable; a restarted host is
not proof that a session can be reconstructed. Apps use the shared product API;
connectors/channels have their own owning-service contracts. A headless runtime
and a terminal host are alternatives, not the same interface or a new mandatory
process. The four command modes are:

| Mode | Responsibility | Source |
| --- | --- | --- |
| hub | Client API, pairing and authentication, connections, routing, fan-out and push delivery. It forwards manager-owned business requests. | [`server/internal/hub/`](../../server/internal/hub/) |
| node | Access to one computer's processes, engines, Agent sessions and local resources. The manager reaches it through the node client. | [`server/internal/node/`](../../server/internal/node/), [`server/internal/nodeclient/`](../../server/internal/nodeclient/) |
| hook | Short-lived Claude Code hook adapter: report turn signals or wait for a structured decision. | [`server/internal/node/hooks.go`](../../server/internal/node/hooks.go) and the command entry point |
| mcp | Expose scoped Persona tools over MCP; route a call to its owning service or device. | [`server/internal/mcpserver/`](../../server/internal/mcpserver/) |

### One machine, multiple sessions

```text
+----------------------------------------------------------------------+
| EXECUTION MACHINE / NODE                                             |
| Session inventory / metrics --> manager admission + placement        |
|                                                                      |
| +------------------+  +------------------+  +------------------+     |
| | session A        |  | session B        |  | session C        |     |
| | herdr / Claude   |  | headless / Codex |  | herdr / Claude   |     |
| | workdir A        |  | workdir B        |  | workdir C        |     |
| | native history A |  | native history B |  | native history C |     |
| +------------------+  +------------------+  +------------------+     |
|         |                     |                     |                |
|         +---------------------+---------------------+                |
|                               |                                      |
|                               v                                      |
| Shared checkouts / build cache / ports / simulators                  |
| Current: workspace locks + configured shared-resource leases         |
| [P] General lock-aware placement across all resource types           |
+----------------------------------------------------------------------+

Engine subagents: engine-owned, may appear as child records.
Persona supervisors/workers: separate sessions, via managers.
```

| Role in the diagram | Source |
| --- | --- |
| Node and session identities | [`node/node.go`](../../server/internal/node/node.go), [`node/runtimes.go`](../../server/internal/node/runtimes.go) |
| Terminal sessions | [`host/`](../../server/internal/host/), [`node/hostherdr.go`](../../server/internal/node/hostherdr.go) |
| Headless runtime sessions | [`node/runtimehost.go`](../../server/internal/node/runtimehost.go), [`integrations/`](../../integrations/) |
| Local history and workspaces | [`transcript/`](../../server/internal/transcript/), [`node/task_workspace.go`](../../server/internal/node/task_workspace.go), [`node/task_workspace_session.go`](../../server/internal/node/task_workspace_session.go) |
| Manager scheduling | [`assistant/admission.go`](../../server/internal/assistant/admission.go), [`assistant/placement_queue.go`](../../server/internal/assistant/placement_queue.go), [`assistant/resource_queue.go`](../../server/internal/assistant/resource_queue.go) |

A resident node normally serves one machine. Sessions can share a host/runtime,
working directory and credentials; private worktrees or sandboxes are not
universal. Manager admission counts applicable working sessions/tasks and
in-flight claims, not simply open panes. Optional pools use explicit/automatic
membership, candidate capabilities and concurrency caps. Unknown custom tags
are not universally kernel-verified.

Workspace locks and configured shared-resource leases exist; general placement
that atomically locks every port, simulator or browser is `[P]`. Engine subagents
can have child records but do not automatically become separately admitted
Persona tasks. Persona supervisors/workers use distinct sessions and scoped
manager-mediated reports; this is not an OS firewall between processes.

<details>
<summary>Session state, authority, cost, takeover and cleanup boundaries</summary>

| Concern | Existing implementation and suggested additions |
| --- | --- |
| Common state | Manager-owned `Session.view` has five phases: `needs_you`, `error`, `working`, `done`, `idle`. Older `state`/`status` fields retain their documented meanings. Starting is separate startup metadata; stopped/offline and interrupted are not one new `stopped` phase. Background work/waiting is a reason under `working`. Task parking/waiting on an external actor is separate business state, not a universal `waiting_external` session phase. If a lifecycle view using starting/working/needs_you/idle/stopped is needed, map it explicitly without replacing this contract or losing errors, unread results and background reasons. |
| Owner, task and permissions | Managed task sessions are bound to their task/caller relationship; scoped MCP calls carry session identity and pass owning-service gates. Not every discovered local session belongs to a task. Neither a session ID nor a permission mode proves dedicated OS isolation or uniquely issued model credentials. Extension MCP commands can read their own credential configuration. For mutually untrusted users sharing a machine, separate OS users or containers/VMs and narrowly scoped credentials are a deployment requirement/recommendation, not an isolation guarantee supplied by the current node. |
| Tokens, time, model and cost | Transcript items can carry model/token usage; runtime-only usage reports are session-scoped inputs. Machine usage is persisted in minute buckets by model, launcher, agent and directory; direct model calls also have purpose-based accounting. These are useful attribution inputs, not a complete per-task monetary billing ledger. A unified session/task cost record should join session/task/turn identity, model, tokens, elapsed execution and price basis, with explicit unknowns and no double counting of engine subagent usage. This complete accounting view is a suggested extension. |
| Human takeover | Existing terminal sending checks dialogs and local input drafts and can refuse input. Native Claude/Codex takeover paths check live writers before continuing a session. These protections do not prove that merely focusing any herdr pane globally pauses queued automation. An explicit, acknowledged human-control lease that pauses automatic input until release is a suggested extension; reuse current send guards and recheck before resuming. |
| Finish and cleanup | A turn ending, a task being accepted, an admission claim being released, a process stopping, history retention and workspace deletion are different events. Managed workspaces keep receipts and check live uses/stop evidence; a disconnected runtime or empty inventory alone cannot release a checkout. Preserve uncommitted work and recoverable native history. A uniform finalizer that releases all session resources, applies safe workspace retention and verifies event archival before deletion is suggested, not an existing unconditional done hook. |

Implementation: [Agent states](../protocol/agent-states.md),
[agent view](../../server/internal/assistant/agentview/),
[admission](../../server/internal/assistant/admission.go),
[shared resources](../../server/internal/assistant/resource_queue.go),
[workspace locks](../../server/internal/node/task_workspace_session.go),
[scoped workers](../../server/internal/assistant/task_spawn.go),
[usage](../../server/internal/proto/usage.go),
[terminal send guards](../../server/internal/node/sendsafe.go) and
[workspace stop evidence](../../server/internal/node/task_workspace_launch.go).

</details>

### Sandboxes and capability profiles

```text
[P] TARGET DESIGN: these are not current sandbox guarantees.
control plane                      execution machine
+----------------------------+     +--------------------------------------+
| [P] CAPABILITY PROFILE     |     | [P] NODE + CREDENTIAL BROKER         |
| engine / model             | ==> | Render task config / verify grants   |
| MCP / skills / hooks       |     | Proxy only approved destinations     |
| network / credentials      |     |                 |                    |
| isolation level            |     |                 v                    |
+----------------------------+     | +----------- SANDBOX ------------+   |
                                   | | Engine: own workdir / HOME     |   |
[P] Credentials stay in the        | | Read-only trusted config      |    |
owning service or broker;          | | Placeholder / scoped grant    |    |
audit each use, no raw keys        | | Network only via scoped proxy |    |
inside the Agent sandbox.          | +-------------------------------+    |
                                   +--------------------------------------+

Current: selected command gates proxy credentials; secret tickets can
also deliver real values into an Agent environment.

[P] Light queries --> private workdir + HOME for code changes -->
    untrusted/delegated work: per-task container/VM + separate OS user.
```

| Proposed responsibility | Existing source boundary to extend |
| --- | --- |
| Owning control-plane services | [`assistant/`](../../server/internal/assistant/), [`devices/`](../../server/internal/devices/), [`extmgr/`](../../server/internal/extmgr/) |
| Node and sandbox | [`node/managed.go`](../../server/internal/node/managed.go), [`node/runtimehost.go`](../../server/internal/node/runtimehost.go), [`extension/sandbox/`](../../server/internal/extension/sandbox/) |
| Scoped proxies and tool processes | [`node/gateproxy.go`](../../server/internal/node/gateproxy.go), [`node/assistant_mcp.go`](../../server/internal/node/assistant_mcp.go), [`mcpserver/`](../../server/internal/mcpserver/) |

**Current:** the opt-in Agent sandbox masks selected secrets. Linux retains
network, PID visibility, host HOME and development tools; macOS uses its documented
sandbox profile. Some starts/runtimes are not wrapped. Specific command gates
can add credentials outside the Agent, but secret-ticket starts can also hand
real values to the Agent environment. Encrypted channel keys and launcher
profiles do not constitute a universal signed task profile.

Sources: [Agent sandbox and limitations](../server/agent-sandbox.md),
[Linux implementation](../../server/internal/extension/sandbox/agent_bwrap.go),
[command-gate proxy](../../server/internal/node/gateproxy.go),
[secret handoff](../../server/internal/node/secretenv.go),
[channel credentials](../../server/internal/assistant/execution_channel_credentials.go)
and [MCP configuration](../../server/internal/node/assistant_mcp.go).

**[P]:** sign task-bound profiles for engine/model, MCP/tools, skills, pinned
hooks, network targets, credential scopes and isolation level. Keep owner secrets
encrypted in the owning service; issue expiring/revocable grants, inject upstream
tokens only at destination-bound proxies and audit each use without logging
secrets. Writes still require owning-service approval and outcome reconciliation.
Render private `CLAUDE_CONFIG_DIR` / `CODEX_HOME`: trusted configuration read-only,
native history/cache separately writable, with resume compatibility verified.
Expose scoped tool sockets; run third-party MCP separately confined outside the
Agent sandbox. Only signed hooks run; repository Git/Agent hooks stay disabled.

| Tier | Intended work and required boundary |
| --- | --- |
| Light | Read-only queries: minimal mounts and tools, no business writes, no unapproved local configuration and only approved network/proxy destinations. Read-only access still requires owner/data authorization. |
| Code | Changes to code: bubblewrap plus a private worktree and HOME, read-only trusted config, narrow sockets, no repository hooks or host credentials, default-deny egress with explicitly allowed proxy routes. Git operations needing hidden metadata go through a controlled host action. |
| Strong | Untrusted code or work on behalf of another team member: one task per container or VM, separate OS user/UID, storage, grants and network policy. No privileged container or host container socket; choose a VM when a shared kernel is outside the trust boundary. |

The tiers are proposals. Refuse unsupported isolation rather than downgrade.
Stop/confirm, revoke grants, reconcile writes and retain evidence before cleanup;
a disconnect or finished turn does not authorize deletion.

## 2. One message and its events

```text
            control (who may do what)        data (what happened)
            ===========================      --------------------

 client  ==== message ====>  hub  ---- receipt ---->  client
                              ||
                              ||  route
                              VV
                          manager  ---- persisted items ---->  client
                              ||        (seq numbers, catch-up)
                              ||  execute                ^
                              VV                         |
                            node  ---- events -----------+
                              ||   (translated per engine)
                              ||  input
                              VV
                           engine ---- tool call ---> Persona MCP
                              ^                          ||
                              |                          VV
                              +--- result <------ owning service
                                             (checks scope and approval)

 question / permission:
 engine -> node -> manager -> client -> answer
        -> manager -> node -> engine
```

| Participant | Source |
| --- | --- |
| Phone / other client | [`apple/`](../../apple/), [`web/`](../../web/); other clients use the same hub boundary |
| Hub | [`hub/session_routes.go`](../../server/internal/hub/session_routes.go) |
| Manager | [`assistant/service.go`](../../server/internal/assistant/service.go) |
| Node / engine adapter | [`node/assistant.go`](../../server/internal/node/assistant.go), [`node/assistant_codex.go`](../../server/internal/node/assistant_codex.go), [`node/hooks.go`](../../server/internal/node/hooks.go) |

Receipt, node delivery and execution are distinct. Tool calls in this drawing
are Persona-managed calls; the engine cannot grant authority. The service/gate
checks scope and approval, but credentials are not universally absent from Agent
processes. Persisted items carry source identity/sequence; live `delta` is the
current paragraph snapshot, not another durable item. See the
[protocol](../protocol/protocol.md) and [Agent states](../protocol/agent-states.md).

### Terminal-free runtime connection

```text
Manager == start / send / interrupt ==> Node session adapter
                                              ||
                                              VV
                                      Runtime connection
                                    (local runtime.sock)
                                              ||
                                              VV
                                        Runtime driver
                                              |
        items / preview / interactions <------+
              back through node, manager and hub
```

| Role | Source |
| --- | --- |
| Manager | [`assistant/`](../../server/internal/assistant/) |
| Node session adapter / runtime connection | [`node/runtimehost.go`](../../server/internal/node/runtimehost.go), [`node/runtimes.go`](../../server/internal/node/runtimes.go) |
| Runtime driver | [`integrations/runtime-sdk/`](../../integrations/runtime-sdk/), [runtime integration](../integrations/runtimes.md) |

The runtime advertises capabilities/sessions; the node routes to their owner.
`client_msg_id` spans retries, queued is not applied, and interrupt must settle.
`runtime.sock` and daemon transports share runtime semantics. Details:
[runtime integration](../integrations/runtimes.md).

### Shared client API, capability-specific execution

Apps use machines, sessions, messages/turns, items and interactions through the
hub. These are product concepts, not invented endpoint names. Existing routes
cover list/start, messages, items, interrupt and continue-in-new-chat. WebSocket
`subscribe` uses `since_seq` with bounded replay/`more_after`; `from_seq` describes
item spans where specified, not a global cursor. Resume, rewind and terminal
controls depend on node/engine capabilities. See
[session routes](../../server/internal/hub/session_routes.go) and the
[launcher guide](../integrations/launchers.md).

## 3. Dispatch, supervision and acceptance

```text
Task plan ==> Admission + workspace/session binding ==> Agent session
                                                            ||
                                             scoped reports ||
                                                            VV
                                                      Supervisor
                                              task contract + evidence
                                                            |
                           +--------------------------------+
                           |
                           +-- accepted --> delivery / decision checks
                           |                    |
                           |                    +-- user_check --> owner
                           |                    +-- otherwise --> closeout
                           +-- rework ----> same Agent gets gaps / retry
                           +-- needs_user -> owner decision
                           +-- parked ----> external condition / date
```

| Stage | Source |
| --- | --- |
| Plan and bind | [`assistant/tasks.go`](../../server/internal/assistant/tasks.go), [`assistant/task_spawn.go`](../../server/internal/assistant/task_spawn.go) |
| Start / send | [`node/`](../../server/internal/node/), [`host/`](../../server/internal/host/) and the selected runtime |
| Scoped reports | [`mcpserver/`](../../server/internal/mcpserver/), [`assistant/agent_control.go`](../../server/internal/assistant/agent_control.go) |
| Supervision / review | [`assistant/supervise.go`](../../server/internal/assistant/supervise.go), [`assistant/supervise_accept_guard.go`](../../server/internal/assistant/supervise_accept_guard.go) |
| Personal acceptance / closeout | [`assistant/acceptance_supervisor.go`](../../server/internal/assistant/acceptance_supervisor.go), [`assistant/task_result_reporting.go`](../../server/internal/assistant/task_result_reporting.go) |

A report, finished turn and accepted task are different. Scoped reports feed
supervision against the current `done_when`, evidence, decisions and delivery
checks. Preserve personal `user_check` acceptance. Rework limits and admission
policy stay in the [task guide](../assistant/unified-entry.md).

### Permission source and decision

```text
Engine hook / app-server request / runtime interaction
                           || exact session + pending operation
                           VV
                 Owning service checks the request
                           ||
                           VV
                  Hub ==> Client decision
                           ||
                           VV
              Owning service revalidates and resolves
                           ||
                           VV
                  Node ==> Original Agent operation
```

| Role | Source |
| --- | --- |
| Engine interaction adapter | [`node/hooks.go`](../../server/internal/node/hooks.go), [`node/assistant_codex.go`](../../server/internal/node/assistant_codex.go), [`node/runtimehost.go`](../../server/internal/node/runtimehost.go) |
| Owning service / gate | [`assistant/`](../../server/internal/assistant/), [`node/gateproxy.go`](../../server/internal/node/gateproxy.go) |
| Client decision routing | [`hub/`](../../server/internal/hub/), [interaction protocol](../protocol/protocol.md) |

Approval resolves a specific pending operation; it does not prove external
success. Connector writes keep their own describe/confirm/execute/outcome
contract: [connector protocol](../protocol/connector-protocol.md).

## 4. State and storage

```text
   on the machine                          in the control plane
   (engine-specific)                       (normalized; partial)

  +----------------------+                +--------------------------+
  | native session       | -- items+seq -> | conversation history     |
  | Claude transcript /  |                | items with sequence      |
  | Codex thread         |                | numbers, catch-up reads  |
  +----------+-----------+                +------------+-------------+
             |                                        |
   1 same-machine native resume            2 [P] general reconstruction
     if compatible state remains             after machine/engine change:
                                             new session from items +
                                             summary, not native resume
             |
   3 [P] native-session backup to object storage
         -> same-engine resume on another machine
```

| State | Authority and persistence | Source of truth for details |
| --- | --- | --- |
| Hub transport state | Pairing, devices, connections and transport receipts belong to the hub side. PostgreSQL migrations have a hub set. | [`db/db.go`](../../server/internal/db/db.go), [`hub migrations`](../../server/internal/db/migrations/hub/) |
| Manager business state | Conversations/feed, task plans and supervision, plus each manager's domain data, belong to managers. The default manager can move out of an older shared database into its own database. | [`managerdb.go`](../../server/internal/db/managerdb.go), [`manager migrations`](../../server/internal/db/migrations/manager/), [server guide](../server/server.md) |
| Knowledge base | Files are the durable content; database/search structures index them. The search cache is rebuildable and is not the only copy of the notes. | [`server/internal/kb/`](../../server/internal/kb/), [knowledge guide](../assistant/knowledge.md) |
| Agent history | Native Claude/Codex transcripts or a runtime's own content feed supply execution history. Manager-side persisted conversation history supports recovery and offline reads with its documented completeness limits. | [`transcript/`](../../server/internal/transcript/), [runtime guide](../integrations/runtimes.md), [protocol](../protocol/protocol.md) |
| Local execution | Node-side working directories, Agent processes and runtime session resources live on the execution machine. They are not automatically all in the hub database or its backups. | [`node/`](../../server/internal/node/), [runtime layout](../operations/runtime-layout.md) |
| Secrets | Runtime configuration, key files and service-specific credential storage have dedicated boundaries. They are not ordinary transcript content or documentation examples to copy. | [configuration](../operations/config.md), [credential and backup boundaries](../operations/runtime-layout.md) |
| Client state | Local caches, drafts and transient presentation improve latency. They reconcile with server-owned product truth rather than independently deciding task/Agent state. | [`native/app-core/`](../../native/app-core/), [server-first logic](server-first-logic.md) |

Same-machine native resume requires the engine, compatible native state,
credentials and workspace to remain available; it is not unconditionally
lossless. Manager history supports catch-up/offline recovery with coverage
limits, while session-history listing also queries node/runtime sources. A
universal items-plus-summary migration workflow is `[P]`, as is object-storage
native-state migration. Ordinary backups have a separate documented scope.

### Recovery levels

| Recovery level | Current support and boundary |
| --- | --- |
| Same machine, native resume | Existing native engine paths can continue an available session. Preserve engine identity and local working state; check runtime capabilities and actual history availability. |
| Lost machine or changed engine: reconstruct from items and summary | Treat this as a new execution context with explicit gaps, rather than native resume. Persisted items/history are building blocks, but this overview does not claim a universal cross-engine migration or lossless reconstruction workflow exists. A general portable reconstruction contract is a design direction. |
| Same engine, different machine: restore native state | Optional object-storage backup of native history is a possible future recovery layer, not a verified automatic placement/resume feature. Existing installation backup scope is separately documented; restoring history alone does not restore files, credentials or external side effects. |

Preserve logical input identity and reconcile uncertain writes before retry.
Relay `once_id`/transcript checks and runtime `client_msg_id` are useful but not
universal exactly-once tool execution. Never replay external writes simply
because history is replayed. Sources:
[native/history listing](../../server/internal/sessionhistory/sessionhistory.go),
[manager history](../../server/internal/assistant/conversation_history.go),
[history persistence](../../server/internal/db/conversation_history.go),
[hub history merge](../../server/internal/hub/sessions_history.go),
[relay retries](../../server/internal/assistant/relay_once.go) and
[backup scope](../operations/runtime-layout.md).

## 5. Extension, connector and runtime entry points

```text
Feature module ========> Owning manager: declared optional features

Extension/plugin ======> Extension host ======> Owning manager
Connector/channel =====> Owning service ======> Input / tools / gated actions

Agent runtime <========> Node session adapter: items / controls / interactions
Claude hooks / MCP ====> Scoped Persona services: signals / decisions / tools
```

| Seam | What plugs in | Contract and code |
| --- | --- | --- |
| Feature module | A declared set of routes, tools, prompt sections, jobs, UI contributions and related slots. Disabled modules stop contributing while retaining user data. | [Core and modules](core-and-modules.md), [`schema/module.schema.json`](../../schema/module.schema.json), [`server/internal/modules/`](../../server/internal/modules/) |
| Extension/plugin host | An extension process or supported host contributes only declared capabilities, with the extension manager and owning service enforcing grants. | [extensions](../extensions/extensions.md), [`extension/host`](../../server/internal/extension/host/host.go), [`extmgr`](../../server/internal/extmgr/), [`sdk/`](../../sdk/) |
| Connector | An external source supplies status, read tools, incoming content or separately gated actions. A hidden tool is not thereby unauthorized; exposure and authorization are separate checks. | [connectors](../extensions/connectors.md), [connector protocol](../protocol/connector-protocol.md), [`connector/registry.go`](../../server/internal/connector/registry.go) |
| Channel | A messaging surface delivers user input and receives output through the owning conversation and service policies. It is not another authoritative task store. | [channels](../extensions/channels.md) and [extension contracts](../extensions/extensions.md) |
| Agent runtime | A driver owns terminal-free sessions and their content, declares supported controls and can opt into Assistant with the required policy isolation. | [runtimes](../integrations/runtimes.md), [`runtime-sdk`](../../integrations/runtime-sdk/), [`node/assistant_runtime.go`](../../server/internal/node/assistant_runtime.go) |
| Claude hooks / MCP | A started Agent reports lifecycle or asks for a decision; its scoped MCP tools route to Persona capabilities. It does not gain every extension or another session's authority. | [Claude integration](../integrations/claude-integration.md), [`node/hooks.go`](../../server/internal/node/hooks.go), [`mcpserver`](../../server/internal/mcpserver/mcpserver.go) |

These are separate seams with owning-service grants, not unrestricted execution.
Use the linked contracts for handshake, sandbox and write outcomes. There is no
new manifest or transport here. See also
[Core and modules](core-and-modules.md),
[server architecture](../server/architecture.md) and
[architecture evolution](evolution-guide.md).

## 6. Limits and failure boundaries to keep visible

These are boundaries a reader must account for, not a claim of a new incident or
that every integration has the same limitations.

1. **More than one process must be reachable.** A connected client can reach the
   hub while a manager or execution node is unavailable. Receipt, queued input
   and execution therefore need different states and recovery paths.
   Sources: [`hub/managers.go`](../../server/internal/hub/managers.go),
   [`nodeclient/`](../../server/internal/nodeclient/) and
   [`node/assistant_recovery.go`](../../server/internal/node/assistant_recovery.go).
2. **Execution history has multiple owners.** Terminal transcripts, runtime
   inventory and manager history are not interchangeable full copies. Catch-up
   must preserve source identity, completeness and rewrite detection; an absent
   runtime row is not enough to infer that a business task finished.
   Sources: [`node/runtimes.go`](../../server/internal/node/runtimes.go),
   [`transcript/`](../../server/internal/transcript/) and
   [the protocol](../protocol/protocol.md).
3. **Live previews and runtime telemetry are not durable receipts.** A generated
   paragraph can disappear on disconnect and be reconstructed from items.
   Runtime usage reports have their own best-effort delivery/deduplication
   limits; they must not be treated as proof of successful tool execution.
   Sources: [`node/runtimes_events.go`](../../server/internal/node/runtimes_events.go),
   [`node/runtime_usage.go`](../../server/internal/node/runtime_usage.go) and
   [runtime integration](../integrations/runtimes.md).
4. **Decision delivery depends on the Agent's interaction capabilities.** Hooks,
   app-server requests, runtime interactions and terminal fallback do not offer
   identical coverage. A question may remain in a local interface; an interrupt
   request is not a settled stop. Missing capabilities must stay explicit.
   Sources: [`node/hooks.go`](../../server/internal/node/hooks.go),
   [`node/assistant_codex.go`](../../server/internal/node/assistant_codex.go) and
   [Agent states](../protocol/agent-states.md).
5. **A node is not a universal sandbox.** It starts Agents under the selected
   host/runtime and its configured permissions. Actual filesystem/network
   confinement depends on that execution environment; transport authentication
   or a successful MCP handshake does not supply OS isolation.
   Sources: [`node/assistant_runner.go`](../../server/internal/node/assistant_runner.go),
   [`host/`](../../server/internal/host/) and
   [runtime deployment](../integrations/runtimes.md).
6. **Reports alone are not acceptance evidence.** A finished turn or an Agent's
   done report still needs the current task contract, decision and review
   checks. Personal verification must survive restarts and supervisor follow-up.
   Sources: [`assistant/supervise_accept_guard.go`](../../server/internal/assistant/supervise_accept_guard.go),
   [`assistant/task_result_reporting.go`](../../server/internal/assistant/task_result_reporting.go)
   and [`assistant/acceptance_supervisor.go`](../../server/internal/assistant/acceptance_supervisor.go).
7. **Optionality needs enforcement at every seam.** A disabled module must stop
   exposing routes/tools and background work without deleting its user's data.
   Merely removing a navigation item or not listing a tool is insufficient.
   Sources: [`schema/module.schema.json`](../../schema/module.schema.json),
   [`server/internal/modules/`](../../server/internal/modules/) and
   [Core and modules](core-and-modules.md).
