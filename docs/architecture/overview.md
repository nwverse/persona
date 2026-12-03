# Architecture overview

This is a map for contributors reading Persona for the first time. It describes
existing responsibilities, not a proposed deployment or a new protocol. Persona
is an Agent product for everyone: Assistant hides the machinery from everyday
use; Agents exposes specialist workflows when people need them.

Start here, then use the linked guides for the authoritative details. In
particular, the [server architecture](../server/architecture.md) explains domain
boundaries, the [protocol](../protocol/protocol.md) defines wire contracts, and
the [evolution guide](evolution-guide.md) explains constraints on future changes.
Diagrams show responsibilities first; the tables below them map each role to
repository sources. Every diagram uses ASCII and fits within 80 columns. Double
lines (`==>` or `||` / `VV`) mark the main flow; single lines mark supporting or
return paths. A box is a logical responsibility, not necessarily another process.

## 1. System map

<!-- diagram:overview -->
```text
+----------------------------------------------------------------------+
| ENTRYPOINTS                                                          |
| People send messages and answer requests in apps or the web.         |
+----------------------------------------------------------------------+
                                  ||
                                  VV
+----------------------------------------------------------------------+
| HUB CONTROL PLANE                                                    |
| The hub routes; owning managers authorize and coordinate work.       |
+----------------------------------------------------------------------+
                                  ||
                                  VV
+----------------------------------------------------------------------+
| MACHINE / NODE                                                       |
| One computer runs sessions and reports its capabilities and state.   |
+----------------------------------------------------------------------+
                                  ||
                                  VV
+----------------------------------------------------------------------+
| SESSION HOSTING                                                      |
| Terminal panes or headless runtimes provide an execution home.       |
+----------------------------------------------------------------------+
                                  ||
                                  VV
+----------------------------------------------------------------------+
| AGENT ENGINE                                                         |
| Claude Code, Codex or another runtime runs the Agent loop.           |
+----------------------------------------------------------------------+
                                  ||
                                  VV
+----------------------------------------------------------------------+
| MODELS / TOOLS                                                       |
| Models generate replies; owning services gate Persona tool actions.  |
+----------------------------------------------------------------------+
```
<!-- /diagram:overview -->

The main flow runs downward; replies, items and decisions return through the
same node/manager/hub boundary. "Hub control plane" groups the hub and owning
managers for orientation: the hub handles transport, while managers own business
authority. Session hosting has two alternatives, terminal and headless; it does
not require an extra daemon between every node and engine. Models and tools are
logical dependencies, not a claim that every external tool is already mediated.

| Layer | Where to look in the repository |
| --- | --- |
| Entrypoints | [`apple/`](../../apple/), [`android/`](../../android/), [`harmony/`](../../harmony/), [`web/`](../../web/), [`desktop/`](../../desktop/) |
| Hub control plane | [`hub/`](../../server/internal/hub/) for transport; [`assistant/`](../../server/internal/assistant/), [`devices/`](../../server/internal/devices/), [`extmgr/`](../../server/internal/extmgr/) for business domains |
| Machine / node | [`node/`](../../server/internal/node/), [`link/`](../../server/internal/link/), [`nodeclient/`](../../server/internal/nodeclient/) |
| Session hosting | [`host/`](../../server/internal/host/), [`node/hostherdr.go`](../../server/internal/node/hostherdr.go); headless paths in [`node/assistant.go`](../../server/internal/node/assistant.go), [`node/assistant_codex.go`](../../server/internal/node/assistant_codex.go), [`node/runtimehost.go`](../../server/internal/node/runtimehost.go) |
| Agent engine | Node adapters above and [`integrations/`](../../integrations/); engine selection follows the [launcher contract](../integrations/launchers.md) |
| Models / tools | [`node/launcherenv.go`](../../server/internal/node/launcherenv.go), [`node/gateproxy.go`](../../server/internal/node/gateproxy.go), [`node/assistant_mcp.go`](../../server/internal/node/assistant_mcp.go), [`mcpserver/`](../../server/internal/mcpserver/) |


The four `personad` modes are selected in
[`server/cmd/personad/main.go`](../../server/cmd/personad/main.go):

| Mode | Responsibility | Source |
| --- | --- | --- |
| hub | Client API, pairing and authentication, connections, routing, fan-out and push delivery. It forwards manager-owned business requests. | [`server/internal/hub/`](../../server/internal/hub/) |
| node | Access to one computer's processes, engines, Agent sessions and local resources. The manager reaches it through the node client. | [`server/internal/node/`](../../server/internal/node/), [`server/internal/nodeclient/`](../../server/internal/nodeclient/) |
| hook | Short-lived Claude Code hook adapter: report turn signals or wait for a structured decision. | [`server/internal/node/hooks.go`](../../server/internal/node/hooks.go) and the command entry point |
| mcp | Expose scoped Persona tools over MCP; route a call to its owning service or device. | [`server/internal/mcpserver/`](../../server/internal/mcpserver/) |

Business logic belongs in managers, not in the hub's transport layer. The
Assistant manager owns conversations, tasks, supervision and related business
state; the devices manager and extension manager own their respective domains.
The hub's typed forwarding is visible in
[`bus_forward.go`](../../server/internal/hub/bus_forward.go) and
[`managers.go`](../../server/internal/hub/managers.go). See
[server-first logic](server-first-logic.md) and
[Core and modules](core-and-modules.md) for the dependency rules.

A **host** is where a terminal lives. A **runtime** manages its own sessions
without requiring a terminal. They are not interchangeable names for a computer.
The node supports both:

- Terminal Agents through [`host`](../../server/internal/host/) and structured
  [`transcripts`](../../server/internal/transcript/).
- Headless Assistant sessions through
  [`assistant.go`](../../server/internal/node/assistant.go) for Claude Code and
  [`assistant_codex.go`](../../server/internal/node/assistant_codex.go) for Codex
  app-server. Headless Assistant and terminal-Agent flows coexist.
- Other runtimes through
  [`runtimehost.go`](../../server/internal/node/runtimehost.go),
  [`runtimes.go`](../../server/internal/node/runtimes.go) and
  [`integrations/`](../../integrations/). DSH is an example of this terminal-free
  integration, rather than another terminal host.

### Machines, placement and session hosts

**Herdr is a machine-side session host, not an Agent brain or business control
plane.** The node opens panes through the host interface and starts an
interactive Claude Code or Codex process inside them. A person at that computer
can take over the same terminal. See
[`host/host.go`](../../server/internal/host/host.go),
[`node/hostherdr.go`](../../server/internal/node/hostherdr.go) and
[the host layer](../integrations/engines.md). The actual
headless implementations are node-managed Claude subprocesses, Codex app-server
and registered runtime drivers; a generic SDK host is not implied.

A development VM, an all-in-one VM, a physical computer and a cloud container can
serve the same logical **execution-machine** role if they run the required node
and runtime dependencies. This is a deployment mapping, not a claim that Persona
provisions each environment or that every host works inside a container. The
normal Persona Link client initiates a connection to the hub and announces its
machine ID. The devices manager then reaches the node over available paths;
this is not exclusively a node-initiated hub WebSocket in every installation.
Node inventory reports capabilities separately from the Link hello. Sources:
[`link/client_link.go`](../../server/internal/link/client_link.go),
[`devices/link.go`](../../server/internal/devices/link.go),
[`devices/machine.go`](../../server/internal/devices/machine.go) and
[`node/node.go`](../../server/internal/node/node.go).

Placement already exists. The manager enforces candidate-machine, OS and known
capability constraints, admission and launcher readiness; task `machine_policy`
distinguishes fixed from flexible placement. Unknown capability tags are passed
through for extension inventory, so an arbitrary label is not proof that the
kernel checked a capability. The optional, opt-in execution-pools module provides
saved `node` pools with explicit members or automatic matching, ordered execution
candidates and concurrency caps. It also supports stateless `api` pools, which
have no machine-session affinity. Pools are not mandatory for every start.
Sources: [`placement_queue.go`](../../server/internal/assistant/placement_queue.go),
[`execpool_layer.go`](../../server/internal/assistant/execpool_layer.go),
[`modules/execution-pools/`](../../server/internal/modules/execution-pools/),
[`proto/execpool.go`](../../server/internal/proto/execpool.go),
[execution pools](../assistant/execution-pools.md) and
[placement and launcher health](../server/launcher-health.md).

### One machine, multiple sessions

A normal resident-node deployment has one node per execution machine and many
sessions beneath it. A session is a logical execution identity, **not an
exclusive copy of every machine resource**. Several sessions can share one herdr
server or runtime connection; terminal sessions have separate panes, while
headless sessions need no pane. A session keeps its selected engine/native ID
and working-directory association, but a dedicated worktree, sandbox, OS user
and credential set are not mandatory for every observed or started session.
Sources: [`host/host.go`](../../server/internal/host/host.go),
[`node/node.go`](../../server/internal/node/node.go),
[`node/runtimes.go`](../../server/internal/node/runtimes.go) and
[`node/task_workspace.go`](../../server/internal/node/task_workspace.go).

```text
+----------------------------------------------------------------------+
| ONE MACHINE / ONE RESIDENT NODE                                      |
|                                                                      |
| +--------------------+ +--------------------+ +--------------------+ |
| | Session A          | | Session B          | | Session C          | |
| | herdr pane         | | herdr pane         | | headless runtime   | |
| | Claude Code        | | Codex              | | runtime engine     | |
| | native session ID  | | native thread ID   | | runtime session ID | |
| +--------------------+ +--------------------+ +--------------------+ |
|                                                                      |
| Shared hosts and resources; separate logical execution identities    |
| Local native history; optional managed worktrees and workspace locks |
+----------------------------------------------------------------------+
                                  || inventory / metrics / usage
                                  VV
+----------------------------------------------------------------------+
| MANAGER SCHEDULING                                                   |
| Admission + placement + optional pools + configured resource leases  |
+----------------------------------------------------------------------+
```

| Role in the diagram | Source |
| --- | --- |
| Node and session identities | [`node/node.go`](../../server/internal/node/node.go), [`node/runtimes.go`](../../server/internal/node/runtimes.go) |
| Terminal sessions | [`host/`](../../server/internal/host/), [`node/hostherdr.go`](../../server/internal/node/hostherdr.go) |
| Headless runtime sessions | [`node/runtimehost.go`](../../server/internal/node/runtimehost.go), [`integrations/`](../../integrations/) |
| Local history and workspaces | [`transcript/`](../../server/internal/transcript/), [`node/task_workspace.go`](../../server/internal/node/task_workspace.go), [`node/task_workspace_session.go`](../../server/internal/node/task_workspace_session.go) |
| Manager scheduling | [`assistant/admission.go`](../../server/internal/assistant/admission.go), [`assistant/placement_queue.go`](../../server/internal/assistant/placement_queue.go), [`assistant/resource_queue.go`](../../server/internal/assistant/resource_queue.go) |

**Capacity is already checked, but admission is not a universal node slot
allocator.** The devices manager supplies resource snapshots; manager admission
checks load, memory/swap and configured machine, direction and launcher-group
limits, and atomically claims admission capacity for the applicable starts.
Working-session/task accounting and reservations are not simply the number of
open panes. Pool readiness and available slots are derived views. Some pinned
starts record resource readings without claiming an admission slot. See
[`assistant/admission.go`](../../server/internal/assistant/admission.go),
[`assistant/placement_queue.go`](../../server/internal/assistant/placement_queue.go)
and [launcher health](../server/launcher-health.md).

**Resource coordination has real but specific mechanisms.** Managed task
workspaces use local operation/physical-workspace locks and usage receipts.
Configured shared resources have manager-persisted leases, capacity, heartbeat
and outcome state, with a node adapter that reads an external runner's queue and
results. Lease expiry does not mean an external job was killed. These mechanisms
do not establish an automatic placement transaction covering every repository
cache, build slot, port, simulator and browser. A general resource inventory,
lock-aware placement and a confirmed-stop zombie reaper are **suggested
extensions**, not capabilities promised for every session today. Reuse existing
leases/locks where applicable rather than adding a second queue. Sources:
[`node/task_workspace_session.go`](../../server/internal/node/task_workspace_session.go),
[`assistant/resource_queue.go`](../../server/internal/assistant/resource_queue.go),
[`resourcequeue/types.go`](../../server/internal/resourcequeue/types.go),
[`resourcequeue/book.go`](../../server/internal/resourcequeue/book.go) and
[`node/resource_queue.go`](../../server/internal/node/resource_queue.go).

Engine-created subagents remain engine-owned work associated with their parent;
they may appear as child records, but are not automatically separate Persona
tasks with independent admission slots. In contrast, Persona task supervisors
and spawned workers use distinct managed sessions and scoped manager-mediated
reports/relays. Their coordination follows the manager/hub boundary (including
same-machine deployments), not an assumed peer-to-peer session channel. This is
the Persona coordination path, not an OS firewall preventing arbitrary local
process communication. Sources:
[`assistant/task_spawn.go`](../../server/internal/assistant/task_spawn.go),
[`assistant/supervise.go`](../../server/internal/assistant/supervise.go),
[`assistant/relay_once.go`](../../server/internal/assistant/relay_once.go) and
[background subagent state](../protocol/agent-states.md).

### Session lifecycle, authority and resource accounting

The existing unified client projection must stay authoritative. It is not the
proposed seven-value lifecycle enum:

| Concern | Existing implementation and suggested additions |
| --- | --- |
| Common state | Manager-owned `Session.view` has five phases: `needs_you`, `error`, `working`, `done`, `idle`. Older `state`/`status` fields retain their documented meanings. Starting is separate startup metadata; stopped/offline and interrupted are not one new `stopped` phase. Background work/waiting is a reason under `working`. Task parking/waiting on an external actor is separate business state, not a universal `waiting_external` session phase. If a lifecycle view using starting/working/needs_you/idle/stopped is needed, map it explicitly without replacing this contract or losing errors, unread results and background reasons. |
| Owner, task and permissions | Managed task sessions are bound to their task/caller relationship; scoped MCP calls carry session identity and pass owning-service gates. Not every discovered local session belongs to a task. Neither a session ID nor a permission mode proves dedicated OS isolation or uniquely issued model credentials. Extension MCP commands can read their own credential configuration. For mutually untrusted users sharing a machine, separate OS users or containers/VMs and narrowly scoped credentials are a deployment requirement/recommendation, not an isolation guarantee supplied by the current node. |
| Tokens, time, model and cost | Transcript items can carry model/token usage; runtime-only usage reports are session-scoped inputs. Machine usage is persisted in minute buckets by model, launcher, agent and directory; direct model calls also have purpose-based accounting. These are useful attribution inputs, not a complete per-task monetary billing ledger. A unified session/task cost record should join session/task/turn identity, model, tokens, elapsed execution and price basis, with explicit unknowns and no double counting of engine subagent usage. This complete accounting view is a suggested extension. |
| Human takeover | Existing terminal sending checks dialogs and local input drafts and can refuse input. Native Claude/Codex takeover paths check live writers before continuing a session. These protections do not prove that merely focusing any herdr pane globally pauses queued automation. An explicit, acknowledged human-control lease that pauses automatic input until release is a suggested extension; reuse current send guards and recheck before resuming. |
| Finish and cleanup | A turn ending, a task being accepted, an admission claim being released, a process stopping, history retention and workspace deletion are different events. Managed workspaces keep receipts and check live uses/stop evidence; a disconnected runtime or empty inventory alone cannot release a checkout. Preserve uncommitted work and recoverable native history. A uniform finalizer that releases all session resources, applies safe workspace retention and verifies event archival before deletion is suggested, not an existing unconditional done hook. |

Implementation references for the table:

- State: [`assistant/agentview/`](../../server/internal/assistant/agentview/),
  [`schema/wire/agent-view.schema.json`](../../schema/wire/agent-view.schema.json)
  and [Agent states](../protocol/agent-states.md).
- Authority and sandbox boundaries:
  [`mcpserver/mcpserver.go`](../../server/internal/mcpserver/mcpserver.go),
  [`node/assistant_mcp.go`](../../server/internal/node/assistant_mcp.go),
  [`assistant/task_spawn.go`](../../server/internal/assistant/task_spawn.go) and
  [Agent sandbox](../server/agent-sandbox.md). The existing sandbox protects
  selected secrets; it is not comprehensive isolation between users or sessions.
- Usage: [`transcript/item_usage.go`](../../server/internal/transcript/item_usage.go),
  [`node/runtime_usage.go`](../../server/internal/node/runtime_usage.go),
  [`proto/usage.go`](../../server/internal/proto/usage.go),
  [`devices/usage.go`](../../server/internal/devices/usage.go) and
  [`assistant/model_usage.go`](../../server/internal/assistant/model_usage.go).
- Takeover: [`node/sendsafe.go`](../../server/internal/node/sendsafe.go),
  [`node/send.go`](../../server/internal/node/send.go),
  [`node/claude_takeover.go`](../../server/internal/node/claude_takeover.go) and
  [`node/codex_takeover.go`](../../server/internal/node/codex_takeover.go).
- Cleanup: [`assistant/admission.go`](../../server/internal/assistant/admission.go),
  [`node/task_workspace_launch.go`](../../server/internal/node/task_workspace_launch.go),
  [`node/task_workspace_delete_guard.go`](../../server/internal/node/task_workspace_delete_guard.go)
  and [storage/recovery boundaries below](#4-state-and-storage).

### Sandboxes and capability profiles

**Current boundary.** The optional Agent sandbox is off by default. On Linux it
uses bubblewrap user/mount namespaces with a default-allow host filesystem view,
masking selected Persona secrets. It does not unshare the network or PID
namespace and keeps the user's home, SSH and development tools. macOS uses
`sandbox-exec` with the documented exclusions. Coverage depends on the start
path: externally started runtimes and several native starts are not wrapped.
This is not an existing per-task networkless container, private HOME or
worktree-only writable filesystem. Read the authoritative limitations before
relying on it: [Agent sandbox](../server/agent-sandbox.md),
[`sandbox/agent_bwrap.go`](../../server/internal/extension/sandbox/agent_bwrap.go),
[`node/agentsandbox.go`](../../server/internal/node/agentsandbox.go) and
[`node/managed.go`](../../server/internal/node/managed.go).

There are useful existing credential mechanisms, with different scopes:

- Authenticated command gates can keep credentials in the node and add them at a
  local proxy, checking rules and confirmation; some successful writes are
  reported to the manager ledger. This is not coverage of every credential use.
  See [`node/gateproxy.go`](../../server/internal/node/gateproxy.go).
- Managed execution-channel keys are encrypted in manager storage. A secret
  provider can also stage a one-use, short-lived start ticket; that path passes
  real values into the Agent environment, and the Agent may write them to its
  files. It is not a guarantee that all secrets stay outside the Agent. See
  [`execution_channel_credentials.go`](../../server/internal/assistant/execution_channel_credentials.go),
  [`node/secretenv.go`](../../server/internal/node/secretenv.go) and
  [secret providers](../extensions/secret-providers.md).
- Launcher profiles/settings and scoped MCP integrations already exist, but
  they are not a universal signed, task-specific capability profile. Extension
  MCP commands may read their own credentials. See
  [`node/launcherenv.go`](../../server/internal/node/launcherenv.go),
  [`node/assistant_mcp.go`](../../server/internal/node/assistant_mcp.go) and
  [launchers](../integrations/launchers.md).

**Suggested direction, not an implemented contract.** Build on those boundaries
rather than treating the current sandbox as stronger than it is:

1. **Credential broker.** Keep each owner's credentials encrypted at the owning
   control-plane service; issue task/session-bound, expiring grants with target,
   action and data scopes. An outside-sandbox proxy adds the real upstream token
   only for an allowed destination. The Agent gets a placeholder or scoped
   capability, not that token. Use upstream short-lived credentials where
   supported; otherwise the broker protects the long-lived token. Audit each use
   with task/session/turn, grant, target, approval and result, without logging
   secrets. Revoke on expiry or session replacement; reconcile uncertain writes
   before retry. All business writes still pass the owning service's gates.
2. **Capability profile.** Have the owning service sign a versioned task profile
   covering engine/model, MCP/tool allowlists, skills, approved hook digests,
   network destinations, credential scopes and isolation level. The node verifies
   binding, expiry and required support before launch. It renders private
   `CLAUDE_CONFIG_DIR` / `CODEX_HOME` configuration and mounts trusted config
   read-only. Keep history/cache/native state in separate writable task storage;
   if an engine needs a writable config-home layout, mount exact config files
   read-only or use a constrained overlay and test resume. A read-only whole
   home must not silently break session persistence.
3. **Controlled tool boundary.** Expose owning-service tools through scoped local
   sockets/MCP bridges and recheck grants on every call. Run third-party MCP
   outside the Agent sandbox as separate, independently confined processes with
   narrow grants, not with the control plane's full environment or credentials.
   Permit only control-plane-signed hooks at pinned content digests; disable
   repository-supplied Git and Agent hooks and unapproved config discovery.
   Signed hooks do not replace service-side approval. Network allowlists must
   reject arbitrary URLs and cross-target redirects that could leak tokens.

The following is a proposed mapping of existing components, not a new API or
claim that a general profile issuer/broker has shipped:

```text
+----------------------------------------------------------------------+
| PROPOSED: OWNING CONTROL-PLANE SERVICES                              |
| Store encrypted credentials; sign task profiles and narrow grants.   |
+----------------------------------------------------------------------+
                                  ||
                                  VV
+----------------------------------------------------------------------+
| PROPOSED: NODE AND OUTSIDE-SANDBOX PROXIES                           |
| Verify profiles, select isolation and expose scoped sockets.         |
+----------------------------------------------------------------------+
                                  ||
                                  VV
+----------------------------------------------------------------------+
| PROPOSED: PER-TASK AGENT SANDBOX                                     |
| Use approved config/skills/hooks, private state and no raw keys.     |
+----------------------------------------------------------------------+

Third-party MCP stays outside the Agent sandbox, with its own confinement.
```

| Proposed responsibility | Existing source boundary to extend |
| --- | --- |
| Owning control-plane services | [`assistant/`](../../server/internal/assistant/), [`devices/`](../../server/internal/devices/), [`extmgr/`](../../server/internal/extmgr/) |
| Node and sandbox | [`node/managed.go`](../../server/internal/node/managed.go), [`node/runtimehost.go`](../../server/internal/node/runtimehost.go), [`extension/sandbox/`](../../server/internal/extension/sandbox/) |
| Scoped proxies and tool processes | [`node/gateproxy.go`](../../server/internal/node/gateproxy.go), [`node/assistant_mcp.go`](../../server/internal/node/assistant_mcp.go), [`mcpserver/`](../../server/internal/mcpserver/) |

The isolation tiers below are **suggested profiles**, not existing selectable
sandbox levels:

| Tier | Intended work and required boundary |
| --- | --- |
| Light | Read-only queries: minimal mounts and tools, no business writes, no unapproved local configuration and only approved network/proxy destinations. Read-only access still requires owner/data authorization. |
| Code | Changes to code: bubblewrap plus a private worktree and HOME, read-only trusted config, narrow sockets, no repository hooks or host credentials, default-deny egress with explicitly allowed proxy routes. Git operations needing hidden metadata go through a controlled host action. |
| Strong | Untrusted code or work on behalf of another team member: one task per container or VM, separate OS user/UID, storage, grants and network policy. No privileged container or host container socket; choose a VM when a shared kernel is outside the trust boundary. |

A service selects the minimum acceptable tier; the Agent cannot lower it. If the
machine/runtime cannot enforce the profile, refuse or place elsewhere rather
than silently weaken it. Stop and confirm execution, revoke grants, reconcile
writes and retain required events before releasing resources or deleting task
state. These remain design requirements; this documentation update does not
implement them or report runtime isolation tests.

The detailed [runtime integration guide](../integrations/runtimes.md) covers
capabilities, session ownership, local sockets, daemon connections and admission.
The [launcher guide](../integrations/launchers.md) covers how an Agent program,
provider, model and effort are selected. Neither a model nor a launcher is the
hub, a node or a business authorization.

## 2. One message and its events

This example starts with an Assistant message from a phone. Web, desktop and
other clients use the same hub boundary. The names below refer to the real
components in the system map; their source links follow the diagram.

```text
Phone           Hub             Manager           Node          Engine
  |              |                 |                |              |
  | local draft / immediate feedback                |              |
  |== message ==>|                 |                |              |
  |<-- receipt --|== route =======>|                |              |
  |              |                 | persist / queue / context      |
  |              |                 |== execute ====>|== input ====>|
  |              |                 |                |<-- events ---|
  |              |                 |                |              |
  |<-- interaction via hub/manager -- question / permission --------|
  |== answer ===>|== owning service ===============>|== resolve ==>|
  |              |                 |                |              |
  |<-- preview / persisted items / final via node, manager and hub --|
```

| Participant | Source |
| --- | --- |
| Phone / other client | [`apple/`](../../apple/), [`web/`](../../web/); other clients use the same hub boundary |
| Hub | [`hub/session_routes.go`](../../server/internal/hub/session_routes.go) |
| Manager | [`assistant/service.go`](../../server/internal/assistant/service.go) |
| Node / engine adapter | [`node/assistant.go`](../../server/internal/node/assistant.go), [`node/assistant_codex.go`](../../server/internal/node/assistant_codex.go), [`node/hooks.go`](../../server/internal/node/hooks.go) |

The final line is a logical return path through node, manager and hub, not a
direct Agent-to-phone connection.

1. **Receipt is not execution.** Clients give immediate local feedback. The hub
   confirms receipt separately from the message reaching a node or the Agent
   starting work. Conversation state, queued work and subsequent events let the
   client reconcile a pending message. The hub's session routes are in
   [`session_routes.go`](../../server/internal/hub/session_routes.go); Assistant
   orchestration is in
   [`service.go`](../../server/internal/assistant/service.go). The
   [protocol](../protocol/protocol.md) defines the exact message identities and
   receipts; [super rules](../SUPER_RULES.md) require these stages to stay distinct.
2. **The node runs the selected Agent.** Headless Claude Code receives structured
   input and emits stream events. Codex uses thread/turn requests and server
   notifications through app-server. Terminal Agents instead combine host state,
   transcript records and hooks where available. The node owns the translation;
   clients do not reconstruct engine-specific lifecycle rules.
3. **Interaction is a separate path.** Claude hooks can deliver a question, plan
   or permission request. Codex supplies structured requests. A runtime can use
   its interaction contract. The owning service checks the session and routes
   the decision to the Agent. A pending question is not proof that a tool ran;
   a dismissal is not an approval. See [interactions and protocol](../protocol/protocol.md)
   and [Claude integration](../integrations/claude-integration.md).
4. **A tool call is not a client shortcut.**
   [`mcpserver`](../../server/internal/mcpserver/) and
   [`node/assistant_mcp.go`](../../server/internal/node/assistant_mcp.go) route
   scoped calls through Persona. Phone data/tools can travel back through the
   hub to a capable connected device. Mail and connector tools go to their owning
   services. Credentials and command gates remain at their configured boundary.
5. **Content differs from a live preview.** Persisted items carry content identity
   and sequence cursors. Runtime `session.delta` is the whole paragraph being
   generated; an empty string ends that paragraph. It is not another durable
   message to append. `session.items` and `history` permit catch-up and detect
   rewrites. See [runtime content](../integrations/runtimes.md) and
   [Agent states](../protocol/agent-states.md).

For a terminal-free runtime, the local leg is explicit:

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

The runtime first
advertises capabilities and sessions; the node routes only supported operations
to the session owner. `client_msg_id` identifies an input across retries;
`queued` does not mean applied, and an interrupt is confirmed only when settled.
A runtime with no terminal does not acquire terminal screen/key capabilities.
The daemon variant uses the same runtime semantics with a different transport.
Do not substitute a second invented state or event vocabulary for this contract.

### Shared client API, capability-specific execution

Web and native apps cross the same hub product boundary. Interaction cards are
presentations of requests owned by that boundary, not independent Agent engines.
The useful conceptual API is machines, sessions, turns, items and interactions:
list, start, send, interrupt, resume, answer and catch-up/subscribe. These are
**concepts, not a new set of literal endpoint names**. Existing HTTP session
routes include list/start, messages, items, interrupt and continue-in-new-chat;
WebSocket `subscribe` uses `since_seq` for item replay (with bounded pages and
`more_after`), not a literal `subscribe from_seq` operation. Structured decisions
follow the interaction protocol. Resume is
mapped by the node to the selected host/runtime and native session identity, not
a universal engine-independent snapshot restore endpoint. `from_seq` is an item
span/catch-up cursor where specified, not a global event-log cursor shared by all
streams. Sources: [`hub/session_routes.go`](../../server/internal/hub/session_routes.go),
[`node/node.go`](../../server/internal/node/node.go),
[`node/runtimes.go`](../../server/internal/node/runtimes.go) and
[the protocol](../protocol/protocol.md).

Engine-specific translation belongs in node adapters: clients should not issue
Claude CLI flags or Codex app-server methods. Common operations still depend on
advertised capabilities; terminal keys/screens, rewind and runtime controls are
not supported uniformly. This preserves one product boundary without pretending
that every engine offers identical controls or turn semantics.

## 3. Dispatch, supervision and acceptance

Task planning creates business state around ordinary Agent sessions. Starting a
process, receiving a report, completing a turn and accepting a task are separate
steps. The plan's admission may depend on a read-only task, an explicit owner
request, a trusted scope or owner confirmation; it is not a universal extra
confirmation for every task.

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
Reports are scoped to the calling Agent and task relationship. A supervised task
is not closed by the ordinary finished-turn judge. Its supervisor uses the task's
`done_when` contract and criterion evidence, while the code enforces current-task
and open-decision boundaries. Relevant implementations are
[`tasks.go`](../../server/internal/assistant/tasks.go),
[`task_spawn.go`](../../server/internal/assistant/task_spawn.go),
[`supervise.go`](../../server/internal/assistant/supervise.go),
[`supervise_accept_guard.go`](../../server/internal/assistant/supervise_accept_guard.go),
[`task_result_reporting.go`](../../server/internal/assistant/task_result_reporting.go)
and [`acceptance_supervisor.go`](../../server/internal/assistant/acceptance_supervisor.go).

Rework has distinct stalled/low-return and overall limits, with configured policy
and rework kinds taken into account. An owner decision or new substantive input
is not identical to repeating the same failed attempt. Keep the exact policy in
[the unified task guide](../assistant/unified-entry.md), not as a second set of
constants in this overview. Likewise, acceptance that still requires personal
verification must preserve the owner's verification step; a supervisor report
must not silently pass it.

Permissions follow a related but separate chain:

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

A permission
response does not itself establish that the external action succeeded. Connector
writes have their own describe/confirm/execute and outcome contracts; task
acceptance has its own evidence and delivery checks. See
[connector protocol](../protocol/connector-protocol.md),
[task workflow](../assistant/unified-entry.md) and
[Agent states](../protocol/agent-states.md).

## 4. State and storage

```text
Hub transport state ---------> PostgreSQL: hub migration set
Manager business state ------> PostgreSQL: manager migration sets

Knowledge content -----------> Durable files + rebuildable search indexes
Execution history -----------> Machine/runtime native transcripts
Execution resources ---------> Machine workspaces, processes and config
Client presentation ---------> Local drafts and caches, reconciled to server
```

The arrows describe ownership, not one database shared by every installation or
one table accessed directly by every component.

| State | Authority and persistence | Source of truth for details |
| --- | --- | --- |
| Hub transport state | Pairing, devices, connections and transport receipts belong to the hub side. PostgreSQL migrations have a hub set. | [`db/db.go`](../../server/internal/db/db.go), [`hub migrations`](../../server/internal/db/migrations/hub/) |
| Manager business state | Conversations/feed, task plans and supervision, plus each manager's domain data, belong to managers. The default manager can move out of an older shared database into its own database. | [`managerdb.go`](../../server/internal/db/managerdb.go), [`manager migrations`](../../server/internal/db/migrations/manager/), [server guide](../server/server.md) |
| Knowledge base | Files are the durable content; database/search structures index them. The search cache is rebuildable and is not the only copy of the notes. | [`server/internal/kb/`](../../server/internal/kb/), [knowledge guide](../assistant/knowledge.md) |
| Agent history | Native Claude/Codex transcripts or a runtime's own content feed supply execution history. Manager-side persisted conversation history supports recovery and offline reads with its documented completeness limits. | [`transcript/`](../../server/internal/transcript/), [runtime guide](../integrations/runtimes.md), [protocol](../protocol/protocol.md) |
| Local execution | Node-side working directories, Agent processes and runtime session resources live on the execution machine. They are not automatically all in the hub database or its backups. | [`node/`](../../server/internal/node/), [runtime layout](../operations/runtime-layout.md) |
| Secrets | Runtime configuration, key files and service-specific credential storage have dedicated boundaries. They are not ordinary transcript content or documentation examples to copy. | [configuration](../operations/config.md), [credential and backup boundaries](../operations/runtime-layout.md) |
| Client state | Local caches, drafts and transient presentation improve latency. They reconcile with server-owned product truth rather than independently deciding task/Agent state. | [`native/app-core/`](../../native/app-core/), [server-first logic](server-first-logic.md) |

In [`tasks.go`](../../server/internal/assistant/tasks.go), the conversation feed
is kept apart from the Agent transcript: a task-plan card, an owner answer and a
runtime tool result are different records. In
[`agent-states.md`](../protocol/agent-states.md), runtime status, unread/seen
state, and the five-phase server projection are also distinct. `done` in a
runtime inventory does not mean an accepted to-do. Backup and restore scope is
specified in [runtime layout](../operations/runtime-layout.md); a stored source
reference is not a guarantee that an offline source still has its full payload.

### Two history layers and three recovery levels

**Native execution state stays with the execution machine or runtime.** Claude
records and Codex thread/rollout state can support native resume when the same
engine, files, credentials and working environment remain available. The node
uses Claude resume flags and Codex thread resume; a machine ID alone does not
guarantee lossless recovery. Sources:
[`node/assistant.go`](../../server/internal/node/assistant.go),
[`node/assistant_codex.go`](../../server/internal/node/assistant_codex.go) and
[`sessionhistory/sessionhistory.go`](../../server/internal/sessionhistory/sessionhistory.go).

**Normalized items travel through managers and the hub.** They carry source
identity and sequence spans for display and catch-up; manager conversation-history
persistence supports offline reads and recovery. This is not an assertion that
the hub stores a complete, immutable audit log of every engine event or that
items reproduce the engine's private state. Session-history listing also queries
and merges node/runtime sources and reports unavailable sources. Sources:
[`assistant/conversation_history.go`](../../server/internal/assistant/conversation_history.go),
[`db/conversation_history.go`](../../server/internal/db/conversation_history.go),
[`hub/sessions_history.go`](../../server/internal/hub/sessions_history.go) and
[the runtime content contract](../integrations/runtimes.md).

| Recovery level | Current support and boundary |
| --- | --- |
| Same machine, native resume | Existing native engine paths can continue an available session. Preserve engine identity and local working state; check runtime capabilities and actual history availability. |
| Lost machine or changed engine: reconstruct from items and summary | Treat this as a new execution context with explicit gaps, rather than native resume. Persisted items/history are building blocks, but this overview does not claim a universal cross-engine migration or lossless reconstruction workflow exists. A general portable reconstruction contract is a design direction. |
| Same engine, different machine: restore native state | Optional object-storage backup of native history is a possible future recovery layer, not a verified automatic placement/resume feature. Existing installation backup scope is separately documented; restoring history alone does not restore files, credentials or external side effects. |

For retries, preserve logical input/turn identity and reconcile ambiguous outcomes
before sending again. Existing relay code reuses `once_id`, checks transcripts
and bounds retries; its node deduplication window is finite and lost on restart.
Runtime `client_msg_id` also distinguishes queued from applied input. These are
not a global exactly-once guarantee for tools. **Recovery must reconcile already
executed writes against their authoritative result before considering a repeat**;
item replay or reconstructed context must not blindly re-execute side effects.
This is a recovery requirement, not a claim that every external tool already has
a durable reconciliation ledger. Sources:
[`assistant/relay_once.go`](../../server/internal/assistant/relay_once.go),
[write outcomes](../protocol/connector-protocol.md),
[runtime input admission](../integrations/runtimes.md) and
[backup scope](../operations/runtime-layout.md).

## 5. Extension, connector and runtime entry points

```text
Feature module ========> Owning manager: declared optional features

Extension/plugin ======> Extension host ======> Owning manager
Connector/channel =====> Owning service ======> Input / tools / gated actions

Agent runtime <========> Node session adapter: items / controls / interactions
Claude hooks / MCP ====> Scoped Persona services: signals / decisions / tools
```

The following table maps the diagram to sources. These are different extension
seams, not three ways to grant unrestricted
execution:

| Seam | What plugs in | Contract and code |
| --- | --- | --- |
| Feature module | A declared set of routes, tools, prompt sections, jobs, UI contributions and related slots. Disabled modules stop contributing while retaining user data. | [Core and modules](core-and-modules.md), [`schema/module.schema.json`](../../schema/module.schema.json), [`server/internal/modules/`](../../server/internal/modules/) |
| Extension/plugin host | An extension process or supported host contributes only declared capabilities, with the extension manager and owning service enforcing grants. | [extensions](../extensions/extensions.md), [`extension/host`](../../server/internal/extension/host/host.go), [`extmgr`](../../server/internal/extmgr/), [`sdk/`](../../sdk/) |
| Connector | An external source supplies status, read tools, incoming content or separately gated actions. A hidden tool is not thereby unauthorized; exposure and authorization are separate checks. | [connectors](../extensions/connectors.md), [connector protocol](../protocol/connector-protocol.md), [`connector/registry.go`](../../server/internal/connector/registry.go) |
| Channel | A messaging surface delivers user input and receives output through the owning conversation and service policies. It is not another authoritative task store. | [channels](../extensions/channels.md) and [extension contracts](../extensions/extensions.md) |
| Agent runtime | A driver owns terminal-free sessions and their content, declares supported controls and can opt into Assistant with the required policy isolation. | [runtimes](../integrations/runtimes.md), [`runtime-sdk`](../../integrations/runtime-sdk/), [`node/assistant_runtime.go`](../../server/internal/node/assistant_runtime.go) |
| Claude hooks / MCP | A started Agent reports lifecycle or asks for a decision; its scoped MCP tools route to Persona capabilities. It does not gain every extension or another session's authority. | [Claude integration](../integrations/claude-integration.md), [`node/hooks.go`](../../server/internal/node/hooks.go), [`mcpserver`](../../server/internal/mcpserver/mcpserver.go) |

Use the detailed contracts for handshake fields, version negotiation, sandboxing,
credentials, error outcomes and write confirmation. This overview does not add a
second plugin manifest, transport or registry. The
[Core and modules guide](core-and-modules.md) also distinguishes the product term
Persona Core from packages whose names happen to contain `core`.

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
