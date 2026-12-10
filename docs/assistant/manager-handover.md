# Manager hot handover

Status: design (P0). No code in this document is implemented yet unless it says "today". It is the basis for the
implementation PRs listed in [the PR plan](#pr-plan). Read [managers.md](managers.md) for what a manager is and
[../operations/upgrade.md](../operations/upgrade.md) for how a manager's service finds a new binary.

## 1. Goal: an upgrade nobody notices

A manager (`server/internal/assistant`, with `server/internal/devices` and `server/internal/extmgr` in the same process)
moves to a new binary **without anyone noticing**, and **without waiting for it to be idle**. Concretely, during and
after a switch:

1. **No visible error.** No app, Agent tool call, channel or extension sees `assistant_offline`, a dropped request or a
   reconnect banner. Calls made during the switch wait a little and then succeed.
2. **Nothing lost.** Every timer, pending wake and queued event that existed before exists after.
3. **Nothing done twice.** No push, channel message, mail, session start or paid model call is repeated because two
   processes both thought they owned it.
4. **No idle gate.** The switch starts as soon as the new binary checks out. It does not wait for conversations,
   scheduled sends or live views to end. The only thing it defers is an open voice call (see [§6.4](#64-class-d-long-lived-streams-and-child-processes)).
5. **Reversible.** If the new binary fails before it is confirmed, the old one takes back the same state (TakeBack) and
   nobody notices that either.

The target is a switch window (Freeze to Confirm) under 5 s at p99. The hub holds the manager's traffic for at most
15 s. If a switch takes longer than that, it degrades to what happens today: a short `assistant_offline`.

The bounded wait of [§9](#9-stopgap-bounded-wait-before-hot-handover-ships) is a stopgap until hot handover ships. It is
not a milestone on the way there.

### Why the upgrade waits today

This section was checked against `main` at `e2d04c1791`.

- **The service paths wait for idle with no limit.** `runBoundManager` (`personad manager run` under a service) and
  `runBuiltinBound` (the built-in manager's own service) both set `watch.waitUntilIdle = true`
  (`server/internal/manager/run.go`, lines 144 and 301). `binaryWatch.waitIdle` (`server/internal/manager/builtin_service.go`)
  stops at `idleMost` (30 min) only when `waitUntilIdle` is false (the check at line 946). No production path sets it
  false. While it waits, the manager reports `pending_restart: true` through `manager.status`.
- **The development path waits with no limit too.** `prepareDevelopmentManager`
  (`server/internal/assistant/development_update.go`) polls every 10 s until `canStop()` holds. It throws away the
  busy reason (`ok, _ := idle(check)`), so nobody can see what holds it.
- **What counts as busy.** `managerIdle` (`server/internal/assistant/idle.go`) returns the *first* reason it finds:
  - requests being answered for the hub or for computers (`BusHub.answering`, `nodeAnswering`), and hub events not
    handled yet;
  - `extmgr.Manager.Serving()`, which counts every request the hub relays to the extensions' API plus every open
    WebSocket. Voice calls and live views are counted together, and meeting audio sockets are left out;
  - `taskStarting`, a scheduled message being sent, a channel answer, a work triage in progress;
  - any of the manager's own (`Assistant`) conversations on its configured machine that is working or compacting;
  - "its conversations' machine does not answer".

  The 10 s sampling period is `idleCheck` in the binary watcher, not part of `idle.go`.
- **Child mode does not use this wait.** The hub's child manager restarts when the hub switches slots, so it is held
  only by the hub's own update wait.
- **The incident that started this work was the hub's wait, not the manager's.** `GET /api/v1/hub/update` returned
  `state: "waiting_idle"` with a `busy[]` list. That state and list come from the hub's `updateBusy()`
  (`server/internal/hub/selfupdate_install.go`), not from `managerIdle`.
  - `updateBusy()` lists every working or needs-you conversation on every machine. It skips runner-hosted sessions only
    when all four of these hold: the hub runs under an edge slot (`h.slot != nil`), the node advertises `node_update`,
    it advertises `node_runner_v1` or `session_host_v1`, and the machine is not `local`.
  - An automatic update waits with no limit. A manual one gives up after `updateManualIdle` (2 h).
  - A node that does not advertise `node_update` therefore blocks the hub's update for as long as its conversations
    keep working. That includes a Windows node with long-running supervision or merge-watch conversations.

  So a seamless upgrade needs **both** layers fixed: the hub's `updateBusy` ([§7](#7-hub-and-node-layers)) and the
  manager's idle gate (the rest of this document).

## 2. Invariants

### 2.1 Single writer: how it holds today

These were checked against the current code.

- **One lease row.** The lease is the `settings` row `ManagerWriterLeaseKey` in the manager's database
  (`server/internal/db/writer_lease.go`). It holds `{epoch, holder, token, acquired_at, expires_at, released}`.
  - Each acquire increments `epoch`.
  - Acquire succeeds only when the row is released, expired, or already held by the same holder.
  - The TTL is 15 s, renewed every TTL/3 (`server/internal/assistant/writer_lease.go`).
  - `TakeoverManagerWriterLease` (an unconditional acquire) exists but is used only in tests.
- **Start order.** `assistant/main.go` acquires the lease *before* it starts any loop or writer.
  - A new instance waits until the old one has **released** the lease (the normal case: a clean stop releases it, so
    there is no TTL wait) or until the lease expires (the crash case, up to 15 s).
  - Nothing preempts the old instance.
- **Stop order.** `bh.Run` returns after `Service.Run` ran `drainInflight`. That marks the service stopping, disarms
  the relay and supervise timers, and waits up to 5 s for the schedule, relays, sentinels, agent waits, notification
  deliveries and Inbox task events. Then `stopDeps()` stops devices (which hand their machines to the next process
  through `hub.warm_machines`) and extensions (the manager's child processes). Only after that do the deferred calls
  stop the renewal and release the lease.
- **Lost lease.** A renewal that finds the lease lost or superseded stops the manager (`onLost`). So does a fenced
  write that fails with `ErrWriterLeaseLost` and cannot reclaim it.
- **What the DB fence covers.** `checkWriterLeaseTx` locks the lease row `FOR SHARE` inside the write transaction. It is
  called from:
  - `server/internal/db/settings.go`: `PutSetting`, `UpdateSetting`, `PutSettings`, `CompareSetting`,
    `CompareSettingRevision`, `CompareSettingsRevisions`;
  - `server/internal/db/assistant_relay_later.go`;
  - `server/internal/db/todo_answer.go`.

  Because most manager reservations are settings rows (`assistant.delayed_waits`, `assistant.supervision_dedup`,
  `assistant.relay`, `assistant.stuck_watch`, …), the fence covers more than three files suggests. **It does not cover:**
  - writes to the manager's own tables, such as `manager_outbox`, `held_operations` and the urgent-call rows, which
    use their own CAS;
  - any **external** side effect: hub bus calls, node calls, extension RPC, model HTTP, SMTP.

The single writer therefore holds today **by process order**, not by fencing. A second process does not start its loops
until the first has drained and released the lease.

### 2.2 Invariants hot handover must keep

- **I1 (one epoch acts).** At any instant at most one process may emit an external side effect. It must be the holder of
  the current epoch and not frozen.
- **I2 (frozen means silent).** Between Freeze and Confirm, no external side effect leaves either process. The old
  process is frozen. The new process is on probation (I4) and its gate is closed.
- **I3 (nothing in flight crosses the exec).** Before the exec, every side effect that already started has finished, or
  the switch is aborted and the old process thaws. Work that never started is either derived again from the database by
  the new process, or carried in the snapshot. There is no third option.
- **I4 (probation is read-only for shared state).** Until Confirm, the new process makes no fenced settings write.
  Every write it makes elsewhere is one the old binary can read (see [§8](#8-n-1-compatibility-and-takeback)). This is
  what makes TakeBack exact.
- **I5 (epochs only move forward).** A handover moves the epoch from `e` to `e+1` with a compare-and-set. A TakeBack
  moves it to `e+2`. Nothing reuses an epoch.
- **I6 (the hub talks to one epoch).** The hub accepts a manager bus connection only when its epoch is at least the
  highest it has seen for that manager. A replaced connection never reconnects on its own.

## 3. Work classes

| Class | What | Examples | Handover treatment |
|---|---|---|---|
| A | Intent already durable in Postgres, derived again at start | schedule delayed waits, `relay_later`, `manager_outbox`, `todo_answer`, supervision dedup, stuck watch, task turns, interactive turns, machine handoffs, held operations, warm machines | None. The new process picks it up from the database. |
| B | Short request/response in flight | hub and app calls (`answering`), Agent tool calls (`nodeAnswering`), `conversation_inflight` writes, `taskStarting`, scheduled sends, channel answers, relay deliveries | **Bounded drain** after Freeze. New ones are held at the hub, the node or the gate. If the drain budget runs out, the switch aborts and the old process thaws. |
| C | In-memory timers, waits and ledgers | see [§6.3](#63-class-c-in-memory-state) | Derived again from the database where the audit says so; otherwise **written to the snapshot**. |
| D | Long-lived streams and child processes | voice calls, live views, extension child processes | Extension processes and their pipes are **inherited across the exec**. Live views reconnect. An open voice call defers the switch point. |
| E | Conversation turns | the manager's own conversations, Agents' turns | Not the manager's to keep: the node hosts the process (`session_host_v1`). Its events come back through `state.load` and `session.watch` `since_seq` after the node reconnects. They never block. |

## 4. The protocol

The manager's protocol follows the node's (`server/internal/sessionhost/handover/coordinator.go`). The node runs
`Idle → Freeze → Snapshot → Spawn → Reattach & Verify → Commit`, and any failure goes to `Rollback`
(`server/internal/sessionhost/snapshot.go`). The manager uses **exec in place** in service mode and in standalone
`manager run`. The process keeps its PID, so systemd and launchd see nothing. Blue-green with two manager processes
was considered and rejected: the 1 to 3 s it would save is absorbed by the hub's hold, and it would need a resident
launcher.

```
Preflight → Freeze → Drain → Snapshot → Commit lease → Exec → Reattach & Verify → Confirm
                 └──────── any failure before Exec: Thaw (old process carries on) ────────┘
                                         any failure after Exec, before Confirm: TakeBack
```

### 4.1 Preflight (old process, nothing frozen)

- The binary checks out: the existing `checkBinary` test, the restart-loop guard, and `confirmedReplacement`.
- The new binary says it understands this snapshot format. It answers `version -v` and also
  `handover-caps {snapshot_formats:[…], handover_proto:N}`. Without that answer the switch falls back to today's
  restart, or to the stopgap.
- **Schema gate.**
  - The database generation must lie inside the new binary's `CurrentCompatibility` Read and Write windows
    (`server/internal/db/migration_ledger.go`).
  - The update must not declare a controlled Manager cutover (`ManagerCutoverGeneration` = 0 in
    `server/internal/managerupdate/controlled.go`). A controlled cutover takes a stopped database backup
    (`server/internal/upgrade/cutover.go`). It is announced maintenance and stays on that path; it is never hot.
- **Voice gate.** If a voice call stream is open, wait for it to end, up to 2 h. After that, switch anyway: the call
  drops and the client reconnects it. This is the only deferral. Live views and every other class proceed.
- **Old binary kept for TakeBack.** On Linux, `/proc/self/exe` is hard-linked or copied to `<manager dir>/handover/prev`.
  On macOS the running file is copied before it is replaced, which `binaryWatch` can do when it first sees the new
  file.

### 4.2 Freeze

- **Close `sideEffectGate`** ([§5](#5-sideeffectgate-and-the-producer-registry)). From now on, every registered producer
  blocks at the gate instead of acting.
- **Tell the hub** with `manager.handover {phase:"freeze", epoch, deadline}`. The hub starts **holding**
  manager-bound traffic ([§7.1](#71-hub-hold)) instead of answering `assistant_offline`. It acknowledges once it holds
  everything new.
- **Tell each connected node** with `manager.handover {phase:"freeze"}`. A node holds its outbound events and its
  manager-bound tool calls ([§7.3](#73-nodes)).
- **Pause every loop.** The loops started in `Service.Run` and by the kernel take a `freeze` token at the top of each
  tick, so a paused loop holds no lock and has nothing in flight.

### 4.3 Bounded drain

Wait for class-B work already started: `BusHub.answering`, `nodeAnswering`, `conversation_inflight`, `taskStarting`,
schedule `Sending`/`Inflight`, `relays.inflight`, `sentinelWg`, `notifs.deliveryWG`, the Inbox task-event queue, and
the devices' per-machine event queues. These are the same groups `drainInflight` waits for today, plus the request
counters from `managerIdle`.

- **Budget: 5 s** (`defaultShutdownDrainTimeout`).
- **Requests waiting on a person are not drained.** That covers `interaction.create` and `computer.elicit`
  (`waitsOnPerson`). The node keeps those and asks again after reconnecting, as it does today.
- **This converges.** Nothing new can join, because the hub, the nodes and the gate all hold new work. So the drain is
  bounded by the slowest request already in flight.
- **When the budget runs out**, the switch **aborts**: the gate reopens, the hub and the nodes are released, and it
  tries again after a backoff (30 s, 2 min, 5 min).

  Aborting is what keeps I3. The process never execs with an unfinished send that has no idempotency key. The status
  shows the blocking items (`handover_drain` with refs).

### 4.4 Snapshot

The old process writes one record, `assistant.handover`, to the manager database. The write is fenced by the current
epoch. The record is:

```
{format: 1, generation: G+1, from_epoch: e, from_build: "<build>", to_build: "<build>",
 successor_token: "<random>", created_at, digest: "<sha256 of participants>",
 participants: {"<name>": {version: n, data: <json>}, …},
 inherited_fds: [{name: "ext:<id>:stdin", fd: 7}, …]}
```

- Each participant ([§6.3](#63-class-c-in-memory-state)) writes its own versioned part through a `HandoverParticipant`
  interface: `Snapshot(ctx) (version, json, error)` and `Restore(ctx, version, json) error`.
- **A participant must keep reading its previous version.** That is what lets a newer binary restore an older
  snapshot, and lets the old binary restore its own snapshot on TakeBack.
- Until Confirm the previous generation is kept too. Confirm drops the older ones, as the node's Commit stage does.

### 4.5 Commit lease

`HandoverManagerWriterLease(lease, successor_token)` is a new CAS in `server/internal/db/writer_lease.go`. In one
transaction it:

- checks that `(holder, token, epoch e)` is still current;
- sets `handover_to = successor_token` and `handover_until = now + 30 s`;
- leaves `released = false`.

From then on, `checkWriterLeaseTx` refuses the old token. That is I2 at the database. A plain acquire also refuses the
row while `handover_until` is in the future, so no third process can step in.

### 4.6 Exec

- **Clear `FD_CLOEXEC`** on the inherited descriptors:
  - each extension child's RPC stdin and stdout and its log pipe (`server/internal/extension/host/host.go` creates
    them with `os.Pipe`, which is close-on-exec today);
  - the run lock;
  - the manager's local listening sockets, if any.
- **Exec the new binary in place** with `PERSONA_MANAGER_HANDOVER=<generation>`.
- Extension children keep running. Their parent PID does not change, because exec keeps the PID.

### 4.7 Reattach and verify (new process, on probation)

- **Lease.** It takes the lease with `AdoptManagerWriterLease(successor_token)`. That CAS moves the epoch to `e+1`,
  clears `handover_to`, and sets `probation = true`.
  - While `probation` holds, `checkWriterLeaseTx` refuses every **settings** write with `ErrWriterLeaseProbation`.
    That is I4.
  - Code that writes settings during startup queues the write until Confirm. Whether every such write can be queued
    is open question [Q3](#q3-can-every-startup-settings-write-wait-for-confirm).
- **Restore.** It reads `assistant.handover` generation G+1, checks the digest, and restores every participant.
- **Extensions.** It adopts the inherited extension pipes. Each extension gets an `extension.reattach` call on its RPC
  channel, and an extension that does not answer within 5 s is restarted, as today.
- **Hub.** It connects to the hub with `manager.hello {…, epoch: e+1, handover: G+1}`. The hub accepts it because the
  epoch is higher, then replays the traffic it held.
- **Nodes.** The nodes reconnect within their 5 s `reconnectGrace`. The warm-machine record already hides the gap from
  clients.
- **Verify.**
  - Every participant restored.
  - The hub connection is up, and so is every node that was up before. A node that was up but does not return within
    10 s fails Verify only if it is reachable from the old binary's point of view, that is, it was connected at Freeze.
  - Every extension that was running is running.
  - The new binary's startup health checks pass.

### 4.8 Confirm

- **Lease.** `ConfirmManagerWriterLease` clears `probation`.
- **Gate.** The new process opens its gate, flushes the startup writes it queued, and starts its loops.
- **Hub.** It tells the hub `manager.handover {phase:"confirmed", epoch: e+1}`.
- **Record.** The `assistant.handover` record is marked `confirmed`. Older generations are dropped.
- **Restart-loop guard.** `.binary-restart.json` records the switch, as today.

### 4.9 TakeBack

Before Confirm, any failure makes the new process take the path below. So does a crash, which systemd or launchd
restarts into the new binary: that binary finds an unconfirmed record and does the same.

1. It closes its own gate. It never opened it.
2. It writes the outcome (`rolled_back`, with a reason) into the record.
3. It re-execs `<manager dir>/handover/prev` with `PERSONA_MANAGER_HANDOVER=<G+1>:takeback`.

The old binary adopts the lease (epoch `e+2`), restores **the same snapshot** (its own format, written by itself) and
confirms. Nothing has been emitted since Freeze (I2), and nothing shared has been written in a shape the old binary
cannot read (I4). So TakeBack loses nothing and repeats nothing. The binary that failed is marked as tried, through the
existing restart-loop guard, and is not tried again until another file appears.

After Confirm there is no TakeBack. Going back is an ordinary handover to the older binary, and it needs the settings
contract in [§8](#8-n-1-compatibility-and-takeback).

### 4.10 Platforms and modes

| Mode | Spawn | Notes |
|---|---|---|
| Service, Linux and macOS (`PERSONA_ASSISTANT_DEPLOY=service`) | exec in place | the main target |
| Standalone `manager run`, Linux and macOS | exec in place | same |
| Hub child (`deploy: child`) | the new hub slot starts the new child; the old child does Freeze, Drain, Snapshot and Commit lease, then exits | open question [Q4](#q4-hub-child-mode) |
| Docker | container restart; no hot handover | the image changes. Uses the stopgap. |
| Windows | no manager service today (`runBoundManager` watches only on Linux and macOS) | out of scope |

## 5. `sideEffectGate` and the producer registry

### 5.1 The gate

`sideEffectGate` is a process-wide value with three states: `open`, `frozen` and `probation`. A producer calls
`gate.Pass(ctx, producerID)` before it emits. The call:

- returns at once when the gate is open;
- **blocks** while the gate is frozen or on probation. It never fails, so callers see no errors;
- returns `ctx.Err()` only when the caller's own context ends.

A goroutine blocked at the gate when the exec happens disappears with the process. That is safe only for producers
whose intent is class A (derived again from the database) or is carried in the snapshot. This is the audit in
[§6](#6-audit). A producer that is neither must be reworked before it registers. Until then it counts as unregistered.

### 5.2 Where the gate sits (choke points)

There is no single choke point today. The gate is placed at each transport the manager uses:

| Choke point | Covers |
|---|---|
| `BusHub.DeviceCall`, `AppCall`, `NotifyRequest`, `Tell`, `Broadcast`, `Snapshot`, and the outbox's `sendPush`, `sendBroadcast` and `handOver` (`server/internal/assistant/bus.go`, `server/internal/assistant/outbox.go`) | everything to the hub, including the in-process `localDeviceCall` and `localAppCall` |
| `devices.Devices.CallNode` and the devices' send paths (`server/internal/devices/devices.go`) | session start and send, `node.configure`, the resource queue, idle-compact settings, codexq, bundle review, model runs through a node |
| The `ai` client (`server/internal/ai/ai.go`) | paid model calls made directly over HTTP |
| Mail sending (`server/internal/modules/mail/send.go`) | SMTP |
| extmgr's outbound calls and the extension host's RPC write (`server/internal/extension/host/host.go`) | connectors, bots, Feishu/Lark transport, transcription, extension RPC |
| Background leases (`ManagerBackgroundLease`) | inbox routing, triage and progress jobs: they also stop renewing while frozen |

**Hub fence today and the fix it needs.** The hub keeps only the newest bus connection per manager: `busAccept` closes
the old one with `CloseReplaced` (`server/internal/hub/bus.go`). But the client treats `CloseReplaced` as an ordinary
error and reconnects (`server/internal/bus/client.go`), so two processes would push each other out. I6 needs two
changes, both gated on a capability so older hubs keep today's behaviour:

- the epoch goes in `manager.hello`;
- `CloseReplaced` becomes terminal for a client whose epoch is lower.

### 5.3 Proving the registry is complete

Completeness is enforced by checks, not by reading code once:

1. **Static rule (archguard style).** Inside `server/internal/assistant`, `server/internal/devices`, `server/internal/extmgr`
   and `server/internal/modules`, these are allowed only inside the gated wrappers:
   - `rpc.Peer.Call` / `Notify`;
   - `buswire.Call`;
   - `http.Client.Do` / `Get` / `Post`;
   - `net/smtp`;
   - writes to an extension's RPC pipe.

   Every other call site fails `go test` with a message naming the wrapper to use. The existing exceptions are a
   baseline that may only shrink, as the domain rules' baselines do.
2. **Runtime assertion.** In tests and in DEBUG builds, a transport call made while the gate is not open panics with
   the caller's stack. In release builds it is counted (`handover_gate_bypass`) and shown in the switch status.
3. **Freeze drill.** A test starts a manager with every module on fakes, closes the gate, and advances the fake clock
   by 24 h through every loop. It then asserts that no transport saw a call. It then snapshots, restores into a second
   `Service`, opens the gate, and asserts that the set of side effects emitted equals the set a non-frozen run emits
   over the same 24 h. No more and no fewer: duplicates and losses both fail.

These three checks replace "audit again later". A new producer that bypasses the gate fails check 1 when it is
written. One that hides behind reflection or a new transport fails check 2 in tests and check 3 in CI.

## 6. Audit

The audit read `main` at `e2d04c1791`. Line numbers move, so function and field names are the reference.

### 6.1 Producers by subsystem

**Rebuilt** means the intent is derived again from the database (class A). **Drain** means it is class-B work, drained
at Freeze. **Snapshot** means its in-memory part goes into the record.

| Subsystem | Producer | Side effect | Dedup today | Rebuilt from DB? | Handover |
|---|---|---|---|---|---|
| schedule | scheduled run dispatch (`ClaimDelayedWait`, `server/internal/assistant/schedule/delayed_waits.go`) | message to a session | `assistant.delayed_waits` claimed before dispatch (fenced); a claim without a run id recovers as `delivery_unknown` and is never resent | **Yes** | Drain `Sending`/`Inflight`. Snapshot `held`, `deletedBy`, `Clean`, `rounds`, `WaitTold`, `EndedRounds`. |
| relays | queued relay to a session (`relay_later`, `server/internal/db/assistant_relay_later.go`) | message to a session | fenced; deterministic `once_id` (`server/internal/assistant/relay_once.go`) that the node keeps for 10 min | **Yes** (queue in `assistant.relay`) | Drain `relays.inflight`. Snapshot the backoff maps and `ownerTurns` (`server/internal/assistant/conversations.go`). |
| supervise | digests and signals to Agents | message to a session | `assistant.supervision_dedup` reserved before dispatch (fenced); `SupervisePending` kept in `assistant.relay` | **Yes**, pending signals | Drain `sentinelWg`. Snapshot batch deadlines, `digestUrgency`, `taken`, `endedUncertainHolds` (`server/internal/assistant/supervise_signals.go`). |
| supervise | Agent-send reply waits (`tasks.agentSendWaits`, `server/internal/assistant/tasks.go`) | supervisor wake when targets reply | none | **No** (lost today) | **Snapshot.** |
| notifications | `notify.request` pushes (`pushResult`, `sendPush`) | push to the owner | the hub's `handed_over` per (manager, id); ids are random | Partly: the outbox is durable, live pushes are not | Gate. Drain `notifs.deliveryWG`. Snapshot follow-ups still pending. |
| notifications | owner card reminders (`remindTimer`, `reminded`, `server/internal/assistant/fleet_ix.go`) | one reminder push after 30 min | none | **No** (not re-armed on restore) | **Snapshot** the deadline and `reminded`. |
| notifications | finished-turn pushes (`turns`, `stopSig`, `pushedSig`) | push | none | **No** | **Snapshot.** |
| outbox | replay of queued pushes and `ws.broadcast` | push or app update | `manager_outbox` plus the hub's `handed_over` | **Yes** | Gate. |
| inbox | external routing, triage and progress jobs | model calls, item writes | one `ManagerBackgroundLease` per job | **Yes** | Leases stop renewing while frozen. |
| inbox | task terminal and progress events (`taskTerm`, `server/internal/assistant/inbox_book.go`) | Inbox note on a finished task | none | **No** (in-memory queue) | Drain, and **snapshot** whatever is left. |
| work | triage and auto-continue (`server/internal/assistant/agents_work.go`) | model call; message to an Agent | `client_msg_id` from `WakeID` through `DeviceSessionSendOnce` | **Yes**: the `session_work` table, plus the startup tick that re-triages turns that ended unseen | Drain `work.triaging`. At worst one extra model call, which is accepted. |
| channels | channel answers (`server/internal/assistant/channels.go`) | message in a chat channel | hub send-once guard; Feishu/Lark `uuid` only when a key is given | Partly: runs are in `channelsKey` | Drain `answering`. **Snapshot** `answered` and `notified`. Channel sends without a key **must take a key** before they register. |
| extensions | connectors, bots, extension RPC | writes in external services | per tool | No | Drain in-flight RPC. Extension processes are inherited. |
| voice | urgent calls (`urgentcall`) | phone call | CAS on the row version | **Yes** | Gate. |
| conversations | session start and send, `node.configure` through `CallNode` | Agent action on a computer | `client_msg_id` only where the caller sets one | Partly: `recoverTaskStarts` reuses the node receipt for keyed starts | Drain `taskStarting` and `conversation_inflight`. Starts without a key **must take one** before they register. |
| model calls | `ai` client, model runs through a node | cost only | none | n/a | Drain. Gated. |
| mail | SMTP send | an email | Message-ID only | n/a | Drain. Gated. |
| todo answers | owner decisions (`server/internal/db/todo_answer.go`) | to-do write | fenced plus `ON CONFLICT` | **Yes** | None. |

Duplicate risk the audit found and how the protocol closes it:

- **Within one process** there is no duplicate risk. A send that has no key either finishes during the drain or the
  switch aborts (I3).
- **Across two processes** the risk was the hub reconnect flapping in [§5.2](#52-where-the-gate-sits-choke-points),
  which I6 closes.

The two "must take a key" items above, keyless channel sends and keyless session starts, are therefore needed only for
the abort-after-timeout case and for crash recovery. They are still required so that a crash in the middle of a switch
cannot duplicate them.

### 6.2 Can each subsystem be rebuilt from the database?

| Subsystem | Rebuilt from DB | Must snapshot |
|---|---|---|
| schedule | runs, delayed waits, claims | owner holds, clean-round and deletion attribution, wait-told |
| relays | queue, `once_id` | backoff maps, owner turns |
| supervise | pending signals, dedup, holds, stalls, failed batches, stuck watch | batching windows and urgency, `taken`, agent-send reply waits |
| notifications | outbox | delivery follow-ups, card reminders, finished-turn push tracking |
| inbox | items, sweep leases | task terminal and progress event queue |
| work | `session_work`, re-triage at start | nothing (a repeated triage is accepted) |
| channels | runs (`channelsKey`) | `answered`, `notified` |
| extensions | registry, configuration | nothing: the processes are inherited, not snapshotted |
| conversations | task turns, interactive turns, machine handoffs, held operations | nothing once drained |
| devices | warm machines | nothing: the per-machine event queues are drained, and node events come back through `state.load` and `since_seq` |
| hub link (`BusHub`) | outbox | nothing: the event queue is drained, and the hub's held traffic is replayed |

### 6.3 Class C: in-memory state

The 10 groups the audit found genuinely lost on a restart today:

1. agent-send reply waits;
2. Inbox task events;
3. notification follow-ups;
4. owner card reminders;
5. schedule holds and attribution;
6. supervise batching;
7. relay backoff and owner turns;
8. channel and finished-push bookkeeping;
9. the BusHub event queue;
10. the devices' event queues.

Groups 9 and 10 are drained, not snapshotted. Groups 1 to 8 are the first `HandoverParticipant`s. Fixing their loss
also improves ordinary restarts and crash recovery, so these PRs pay off even before exec handover ships.

### 6.4 Class D: long-lived streams and child processes

- **Extension child processes** are inherited across the exec ([§4.6](#46-exec)). Extensions get an
  `extension.reattach` call. An extension from before that call keeps working if it only reads its pipe: it never sees
  the exec.
- **Live views** are WebSockets the hub relays through the manager. They break at the exec. Clients already reconnect
  silently within their grace period (see [../operations/hub-restart.md](../operations/hub-restart.md)), so a live view
  does not defer the switch. Whether every client's live view reconnects without a visible flash is open question
  [Q2](#q2-voice-calls-and-live-views).
- **Voice calls** stream audio through the manager. The audio is relayed between the hub and the manager over a
  connection the manager dialled, possibly over TLS. That stream cannot cross an exec without handing over the TLS
  state as well. Voice calls therefore **defer** the switch point ([§4.1](#41-preflight-old-process-nothing-frozen)).
  To the user this is still unnoticed: the call is never cut and the upgrade happens after it. This is open question
  [Q2](#q2-voice-calls-and-live-views).

## 7. Hub and node layers

### 7.1 Hub hold

**Today** the hub answers `503 assistant_offline` at once to every manager-bound call while the manager is not
connected (`assistantOffline` in `server/internal/hub/assistant_link.go`). That code is issued by the hub itself, so
clients fail immediately rather than retrying.

With a handover the hub instead **holds**, between `manager.handover {phase:"freeze"}` and the new epoch's hello:

- app calls;
- relayed extension HTTP;
- node-originated manager calls;
- assistant MCP tool calls.

The hold lasts at most 15 s. The hub replays held calls in order to the new connection. On timeout it answers
`assistant_offline` as today. Requests carrying `X-Persona-Op-Id` keep their once-only meaning.

This follows the hub edge, which already holds connections until the next slot activates (`server/internal/hubedge`).

### 7.2 Hub `updateBusy`

Busy items should match what a hub restart really interrupts:

- **Exempt a node's hosted sessions whenever it advertises `session_host_v1`.** Today the exemption also needs
  `node_update` and an edge slot.
- **Report each item with its code and machine** ([§10](#10-status-layers-schema)).
- **Give the automatic update a ceiling:** the same 2 h as a manual one, then a notice instead of an endless wait.

A hub restart is already seamless for clients (see [../operations/hub-restart.md](../operations/hub-restart.md)), so
anything in `busy[]` that the restart does not actually interrupt is a bug in `updateBusy`, not a reason to wait.

### 7.3 Nodes

During a manager handover a node:

- holds its outbound events;
- holds manager-bound tool calls, so `mcpserver.callNode` retries for up to 15 s;
- treats the manager's disconnect as the planned one it was told about.

The node already has the mirror image of this for its own restarts (`node.restarting` and the `restart_barrier`).

## 8. N-1 compatibility and TakeBack

### Schema (DDL)

**Today.**

- Manager migrations are forward-only, embedded, and run at start under an advisory lock. Editing one that is already
  on `main` is blocked (`scripts/ci/migration_freeze.py`).
- Expand-only is enforced three ways: by `CheckEmbeddedMigrations` (`server/internal/db/migration_contract.go`), by its
  test, and by `scripts/ci/migration_contract_check.py` in CI and in the hub's preflight.
- An older build classifies unknown newer migrations as `compatible_ahead` and keeps running. It refuses only a
  generation outside its window.

**The gaps that are not checked:** added constraints (`UNIQUE`, `FOREIGN KEY`, `CHECK`, `EXCLUDE`), unique indexes,
triggers, function bodies, data backfills (`UPDATE` / `DELETE`) and widened `CHECK` value sets. Five historical files
are also allowlisted. Each of these can break an older build's writes.

**Conclusion.** DDL TakeBack is safe once those gaps are closed. A PR in the plan extends the checker to reject them in
new migrations (the allowlist is frozen) and adds an N-1 job:

1. build the previous release;
2. migrate a fresh database with HEAD's migrations;
3. run the previous build's `server/internal/db` tests and a manager start smoke test against it.

A controlled cutover (generation bump) is never hot. Preflight sends it to the stopped-backup path.

### Settings (JSON values)

**Today nothing guarantees N-1 here.**

- `db.Setting` unmarshals into whatever struct the caller gives it, so an older build **drops** fields it does not know
  when it writes the value back.
- A changed field type fails to decode, or decodes wrongly.
- "Versioned" settings carry a revision counter for compare-and-set, not a shape version.

**Conclusion, in two parts.**

1. **Before Confirm**, I4 makes TakeBack exact without any settings contract. The new binary writes no settings until
   it is confirmed, so the old binary finds them exactly as it left them.
2. **After Confirm**, going back is a forward handover to the older binary, and it needs a contract:
   - a registry of manager setting keys, each with its Go type and a golden fixture per release;
   - a test that decodes HEAD's fixture with the previous release's type, encodes it again, decodes it with HEAD's
     type, and asserts that nothing was lost;
   - setting types that keep unknown fields (a `json.RawMessage` remainder) so an older writer cannot erase them.

   Until that contract exists, the status marks a confirmed switch as "no hot rollback". The older binary still runs
   (DDL is compatible), but newer settings fields may be lost. This matches what
   `docs/protocol/rolling-upgrade-compatibility.md` already records feature by feature.

## 9. Stopgap: bounded wait before hot handover ships

Hot handover is the design. Until its core PRs ship, the existing restart gets a bound so an upgrade can never hang for
hours:

- **Grace period.** After a new binary checks out, keep the idle wait for up to 10 min. Refuse no new work.
- **Closing in.** After the grace period, stop admitting new class-B work, as Freeze does, and drain with a 60 s budget.
- **Hard limit.** After 30 min in total, restart anyway, the way `idleMost` was meant to. The status says what was
  interrupted.
- **What stops counting as busy:**
  - a live view;
  - a conversations' machine that does not answer, for at most 2 min;
  - the manager's own conversations on a machine that advertises `session_host_v1`. Its turns survive a manager
    restart, as in [§3](#3-work-classes) class E.

The structured idle report, the `layers` status and the probe and exemption fixes below are shared with hot handover.
They are its foundation, not a separate goal.

## 10. Status layers schema

`GET /api/v1/hub/update` gains `layers`, and `manager.status` gains a `switch` object that the hub copies in. This is a
draft in prose. The JSON schema file is written in the PR that adds the field.

```
layers: {
  epoch:        int      // the hub process's update epoch
  revision:     int      // increases on every change, for clients to drop stale events
  generated_at: RFC 3339
  target:       {version, build}
  overall:      State
  items: [{
    layer:   "hub" | "manager" | "node"
    id:      string        // "hub", a manager id, a machine id
    name:    string
    state:   State
    from, to: {version, build}
    mode:    "hot_handover" | "restart" | "bounded_wait" | "slot_switch" | "node_handover"
    since:   RFC 3339
    deadline?: RFC 3339    // grace or hard limit, when one applies
    blockers: [{code: BlockerCode, count: int, refs: [{kind, id, title?}] (at most 5), since}]
    error?:  {code, message}
  }]
}
State = not_needed | pending | preparing | waiting | draining | switching | confirming
      | switched | rolled_back | failed | blocked
```

**Sources.**

- **hub layer:** the hub's own update state plus `hubedge.Status` (a `Msg` with `Phase`, `Held`, `Slot`,
  `CutoverProto`; `server/internal/hubedge/control.go`).
- **manager layer:** `manager.status`'s new `switch` object. Today `ManagerStatus` carries only `pending_restart`.
- **node layer:** the existing `Machine.deploy_phase` and `legacy_runners` and `NodeInfo.handover` (the session host's
  report), in `server/internal/proto/machine.go`.

**Privacy.**

- The WebSocket `hub_update` event carries a redacted projection: codes and counts only, no `refs`. The current
  `busy[]` redaction in `server/internal/hub/selfupdate_status.go` already works this way.
- `refs` with titles come only from an authorized `GET /api/v1/hub/update/layers/{id}`.
- History keeps the last 20 switches per item.

### Blocker codes (closed set)

A client shows an unknown code as "other" and never derives meaning from its text. New codes are added here first.

| Code | Layer | Meaning | Blocks a hot handover? |
|---|---|---|---|
| `conversation_turn` | hub, manager | a conversation is working | no: class E. It blocks only a hub restart for a node without `session_host_v1`. |
| `conversation_needs_you` | hub | a conversation waits for the owner | hub only, same rule |
| `conversation_compaction` | manager | a conversation is compacting | no |
| `machine_redeploying` | hub, node | a machine is being redeployed | yes, until it ends |
| `machine_unreachable` | manager | the conversations' machine does not answer | no (stopgap: at most 2 min) |
| `hub_request` | manager | answering hub or app requests | drained |
| `node_request` | manager | answering Agent tool calls | drained |
| `hub_event_backlog` | manager | hub events not handled yet | drained |
| `extension_request` | manager | a relayed extension HTTP request | drained |
| `extension_live_view` | manager | a live view WebSocket is open | no |
| `voice_call` | manager | a voice call stream is open | **defers** the switch point, up to 2 h |
| `task_starting` | manager | an Agent is being started | drained |
| `schedule_sending` | manager | a scheduled message is going out | drained |
| `channel_answer` | manager | a channel answer is going out | drained |
| `work_triage` | manager | a finished turn is being looked at | drained |
| `handover_drain` | manager | the drain budget ran out; the switch was aborted and will retry | retried |
| `schema_incompatible` | manager | the database generation is outside the new binary's window, or the update is a controlled cutover | yes: goes to the stopped-backup path |
| `snapshot_unsupported` | manager | the new binary cannot read this snapshot format | yes: falls back to restart or the stopgap |
| `legacy_runners` | node | old runners still host sessions | node layer only |
| `node_handover` | node | the session host is in a handover | node layer only |
| `other` | any | none of the above (kept for older peers) | as reported |

The first PR replaces `Idle`'s `(bool, string)` with a report that lists **every** blocker as `{code, count, refs}`
rather than only the first reason. `prepareDevelopmentManager` stops discarding it.

## 11. Open questions for independent review

These are questions where the design commits to an answer, but whether it is feasible needs a review not anchored on
this document. Each gives the answer this design leans to and why.

### Q1. Inheriting extension pipes across exec

- **Leaning:** feasible on Linux and macOS.
- **Why:**
  - Exec keeps the PID, so the children keep their parent.
  - Clearing `FD_CLOEXEC` on the pipe ends is enough to keep them open.
  - Freeze quiesces RPC at message boundaries, because the drain waits for in-flight calls, so no frame is cut in half.
- **Risks to review:**
  - Go's `os/exec` bookkeeping for the children (`Wait` goroutines) is lost. The new process has to reap them with
    `wait4` on the known PIDs.
  - A child that exits during the exec becomes a zombie until it is reaped.

### Q2. Voice calls and live views

- **Leaning:** defer the switch while a voice call is open (up to 2 h). Let live views reconnect.
- **Why:** carrying a TLS session across exec is possible in principle, by inheriting the socket and serialising the
  TLS state. Go's `crypto/tls` does not support it, and the gain is small. Voice calls are bounded and rare.
- **To review:**
  - whether every client (web, Apple, Android) reconnects a live view within its grace period without a visible flash;
  - whether the relay could instead be re-dialled with stream resumption.

### Q3. Can every startup settings write wait for Confirm?

- **Leaning:** yes, through a deferred-write queue.
- **Why:** I4 makes TakeBack exact without a settings contract.
- **To review:**
  - **The inventory of settings writes made during startup.** For example: restoring delayed waits, the
    `moved_from_hub_json` move, key rotation, warm machines. A write whose result the startup itself reads back cannot
    simply be queued.
  - **The fallback.** Such a write may need to happen in an overlay that the probation process reads before the
    database.

### Q4. Hub child mode

- **Leaning:** the same protocol without exec.
  - The old child runs Freeze, Drain, Snapshot and Commit lease when the hub's new slot is ready, then exits.
  - The new slot's child adopts the lease with the successor token, which it gets through the hub slot hand-off.
- **Why:** the child's lifetime is tied to the hub slot. Exec in place would fight the hub's blue-green switch.
- **To review:**
  - how the successor token reaches the new slot's child;
  - whether TakeBack is then the hub's slot rollback.

### Q5. Hub bus fence (I6)

- **Leaning:** put the epoch in `manager.hello` and make `CloseReplaced` terminal for a lower epoch, gated on a
  capability.
- **To review:** a manager that crashed while frozen. Its epoch is lower than the successor's but it was never
  replaced. It must not lock itself out after a TakeBack, because the TakeBack epoch `e+2` is higher.

## PR plan

The backbone is hot handover. The "foundation" PRs are needed by hot handover itself, and they also ship the stopgap.
The "original" column maps to the numbering in the first design notes.

| # | PR | Depends on | Original |
|---|---|---|---|
| P0 | This document; correction of the manager's idle-wait description in [../operations/upgrade.md](../operations/upgrade.md) | none | P0 |
| **Foundation** | | | |
| F1 | Structured idle report (`{code, count, refs}` for every blocker, closed code set); `prepareDevelopmentManager` keeps the reason | P0 | P1 |
| F2 | `manager.status` `switch` object; hub merges hub, manager and node into `layers`; redacted WebSocket projection; authorized detail; history | F1 | P2, P5 |
| F3 | Hub `updateBusy`: exempt `session_host_v1` sessions; automatic-update ceiling; codes per item | F2 | P3 (hub part) |
| F4 | N-1 gates: migration checker closes its gaps; N-1 CI job; settings shape registry with fixtures and unknown-field preservation | none | new |
| **Hot handover** | | | |
| H1 | `HandoverParticipant` interface and the 8 snapshot participants of [§6.3](#63-class-c-in-memory-state), first used to persist them across ordinary restarts | F1 | P9 (part) |
| H2 | `sideEffectGate`, gated wrappers at every choke point, static rule with baseline, runtime assertion, freeze drill; keys for keyless channel sends and session starts | H1 | P9 |
| H3 | Lease CAS: `HandoverManagerWriterLease`, `AdoptManagerWriterLease`, probation, `ConfirmManagerWriterLease`; `assistant.handover` generation record | F4 | P8 |
| H4 | Hub: epoch in `manager.hello`, terminal `CloseReplaced` (I6), `manager.handover` events, the hold of [§7.1](#71-hub-hold) | H3 | P11 (hub part) |
| H5 | Node: hold events and manager-bound calls during a manager handover; `callNode` retry | H4 | P11 (node part) |
| H6 | Exec-in-place protocol in service and standalone mode: Preflight, Freeze, Drain, Snapshot, Commit, Exec, Reattach, Verify, Confirm, TakeBack; keeping the previous binary | H2, H3, H4, H5 | P10 |
| H7 | Extension pipe inheritance and `extension.reattach` | H6, Q1 | P13 (instead of moving extensions out of the process) |
| H8 | Hub child mode handover | H6, Q4 | new |
| H9 | Remove the idle gate from the service paths (hot handover is the default); update [../operations/upgrade.md](../operations/upgrade.md) and [managers.md](managers.md) | H6 | P12 |
| **Clients** | | | |
| C1 | Web settings: expandable layers panel | F2 | P6 |
| C2 | Apple and Android: the same | F2 | P7 |
| **Stopgap** | | | |
| S1 | Bounded wait of [§9](#9-stopgap-bounded-wait-before-hot-handover-ships) (grace, closing in, hard limit; idle probe fixes) | F1 | P3 (manager part), P4 |
| **Not planned** | | | |
| X1 | A manager launcher with two slots (blue-green) | none | P14: rejected in [§4](#4-the-protocol) |

S1 can merge as soon as F1 does. It is a safety net for installs that have not received H6 yet, or that run where H6
does not apply (Docker). It is not a step that H6 waits for.
