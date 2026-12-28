# ClientOpReceiptU1 - bounded TLA+ model of the clientop receipt state machine

This directory is the Wave 7 Domain 2 bounded TLA+ module for issue #40625
(Cross-Client Convergence & Rolling Upgrades). It models the client-operation
receipt, idempotent replay, stale convergence, send/channel-send binding,
deadline classification and model-input projection rules of
`server/internal/hub/clientop`:

- `Prepare` keeps the forwarded body and receipt digest in sync: a message
  operation carries its op id as `client_msg_id`, a clarify operation fills
  `approval-question-<id>` when absent and keeps an existing id, a resolve
  digest maps answer values to keys (and malformed bodies to one fixed
  sentinel), and a replay keeps the same digest.
- `OwnedReceipt` resolves the effective manager before the receipt wrapper and
  the forward; a denied owner runs neither; a receipt is claimed once by one
  owner, replayed only by that owner, and a selector resolving to another
  manager is refused without executing or taking over the receipt.
- `State` and `MessageTypedNothing` classify a manager answer into `done`,
  `failed` (confirmed typed nothing) or `unknown` (delivered unknown or a
  legacy unknown body); only a confirmed typed-nothing receipt can be safely
  reopened, and a reopened retry executes again.
- `Converge`, `IsTerminal`, `IsStalePending`, `IsStaleRecovered`,
  `MayStillFinish` and `ActivityAt` converge stale pending operations and
  abandoned restart-recovered unknown receipts to a terminal unknown timeout
  result (`delivered:"unknown"`, never retryable) without overwriting a
  concurrently recorded `done` or `failed` outcome; active, reopened,
  grace-window and already-settled receipts stay untouched; the terminal
  projection matches the receipt state, activity age and recovery grace.
- `RecordModelInput` and `WithModelInput` project the reported model-input
  proof as `read` or `cancelled`, otherwise `unconfirmed`.
- `SendReceipt`, `SendLog`, `ConvergeSendResult` and `BeginChannelSend` bind
  one `client_msg_id` to one target, replay the bound state for duplicates,
  refuse another target, release the binding only on definitive negative
  evidence, keep delivered/unknown/later/timeout outcomes bound, yield a
  single settlement callback and dispatch only to the channel-send winner,
  and settle as delivered, unknown or released.
- `DeadlineDeliveredNone` and `ClassifyHeldStartNodeErr` authorize
  `NotSent`/reclaim only on an offline node or a `CodeDeadline` refusal with
  explicit `delivered:"none"`; a bare deadline, unknown delivery, dropped RPC,
  manager offline, node closed or nil error stays `Unclear`.

The model is a bounded specification and trace-refinement harness, not a
replacement for the Go tests. The JSONL traces are produced by real calls to
the exported production functions and are checked against the TLC transition
graph.

- Base revision: `origin/main` @ `2aacd30025c38ec026cac344ab3f34c9a3455f29`.
- Checker: TLC `tla2tools.jar` **v1.7.4** (official release), SHA-256
  `936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88` on
  OpenJDK 21.0.13.1 (tested on an Apple M1 Max).
- Lane: local opt-in only, invoked by
  `/bin/bash scripts/ci/verify_formal_clientop.sh`. It is not wired into any
  hosted GitHub Actions workflow, adds no production file, commits no `.jar`
  or other binary, installs no tool, and keeps `.github/workflows/`,
  `scripts/ci/verify_dual_track.sh` and
  `docs/operations/dual-track-verification.md` untouched.

## Files

- `ClientOpReceiptU1.tla` - the bounded state machine.
- `cfg/normal.cfg` - happy path (`Init`, `NormalNext`: prepare, resolve owner,
  claim, finish done, replay, deliver one send and project model input; no
  failure, recovery, convergence or conflict edge), `AllSafe`, deadlock
  checked.
- `cfg/fault.cfg` - full graph (`Init`, `Next`) including every failure,
  timeout, reopen, convergence, recovery, conflict, channel and deadline edge,
  `AllSafe`, deadlock checked.
- `cfg/deadlock.cfg` - full graph with no invariant, only TLC's deadlock
  detector.
- `cfg/graph.cfg` - full graph dump for independent reachability and
  refinement.
- `cfg/ablate.cfg` - ablation `Strict = FALSE`; TLC must violate `AllSafe`.
- `cfg/probe_*.cfg` - eight BFS-minimal reachability probes (negated targets).
- `module.json` - shared harness descriptor (configs, invariants, required
  actions, probes, ablation, invariant config template, ten single-line
  mutants and the trace list).
- `traces/` - thirteen real Go scenario traces (166 checkpoints), regenerated
  by `TestClientOpReceiptTraceExport` in
  `server/internal/hub/clientop/clientop_trace_test.go`; the runner verifies
  they match a fresh run byte-for-byte.

The shared gates, TLC classifier, graph parser, probe replay and trace
validator live in `spec/formal/harness/` and are reused directly; no harness
code is copied here. The companion pure-Go independent-oracle property tests
live in `server/internal/hub/clientop/clientop_rapid_test.go`.

## State abstraction and exact bounds

The model keeps the receipt fields and the outcome of the last explicit
production call:

| TLA variable | Source in real Go |
| --- | --- |
| `prepared`, `digest`, `clientMsgID` | `Prepare` result: kind, digest token `d1`, forwarded `client_msg_id` |
| `reqOwner`, `opOwner`, `execOwner` | `OwnedReceipt` resolved manager, claiming manager, executing manager |
| `opState` | `db.ClientOp.State`: `none` / `pending` / `done` / `failed` / `unknown` |
| `execCount`, `reopened` | operation executions (0..2) and safe typed-nothing reopen |
| `converged`, `retryable`, `locked` | timeout convergence, typed-nothing reopenability, recorded terminal outcome |
| `age`, `recovered` | `ActivityAt` vs `PendingStaleAfter` and restart recovery grace vs `LateFinish` |
| `terminal` | `IsTerminal` / `ReadView` projection |
| `modelInput`, `modelProjected`, `projectedFresh` | `RecordModelInput` report and `WithModelInput` projection |
| `sendTarget`, `sendState`, `dispatches`, `channelClaim` | `sent_messages` binding, claim, dispatch and settlement state |
| `heldEvidence`, `heldOutcome` | `DeadlineDeliveredNone` / `ClassifyHeldStartNodeErr` input evidence and outcome |
| `last` | last production call outcome |

Bounds:

- One initial state with no receipt, no owner, zero executions, fresh age, no
  recovery, no send binding, no held-start evidence and `last = "none"`.
- `execCount` is bounded at 2: the strict model reaches 1 normally and 2 only
  after a confirmed typed-nothing reopen; the bound gives a mutated duplicate
  execution guard a finite counterexample.
- `dispatches` is bounded at 2: the strict model reaches 1 for a bound send
  and resets to 0 only when definitive negative evidence releases the row;
  the bound gives a mutated duplicate-dispatch guard a finite counterexample.
- Time is abstracted to finite age and recovery-window choices; exact
  wall-clock values and `time.Sleep` are not modeled.
- The model covers valid JSON and empty-body message preparation. A non-empty
  malformed JSON message body is passed through unchanged by `Prepare`
  (`receipt.go:65-72`) and is covered by Go tests rather than modeled as a TLA
  state.
- Send actions are enabled only after a done receipt, model-input actions only
  after a done receipt and delivered send, and held-start classification only
  before the receipt is claimed, which keeps the bounded graph small while
  still covering every modeled production branch.

The full graph has 42,310 distinct states, 526,806 edges and one initial
state. The normal graph has 174 distinct states (1,777 generated).

## Safety invariants (`AllSafe`)

| Invariant | Meaning |
| --- | --- |
| `I1_NoDuplicateExecution` | the operation executes at most once unless a confirmed typed-nothing reopen authorized a retry |
| `I2_OwnerExclusive` | a receipt exists exactly with one bound owner, and the executing owner equals the bound owner |
| `I3_TerminalImmutable` | a recorded terminal outcome (`done`, `failed`, `unknown`) is never overwritten |
| `I4_ConvergedParity` | a converged receipt is unknown, not retryable and no longer inside a recovery window |
| `I5_TerminalProjection` | an observed terminal bit matches the receipt state, activity age and recovery grace |
| `I6_ModelInputProjection` | a fresh projection matches the stored report, and a non-unconfirmed projection matches the stored report |
| `I7_SendTargetExclusive` | a send target exists exactly with a send state, and a held channel claim is a bound sending send |
| `I8_NoDuplicateDispatch` | a bound send has exactly one dispatch, an unbound send has zero, and a held channel claim is sending |
| `I9_DeadlineSafety` | `NotSent`/`Refused`/`Unclear` outcomes are paired only with the evidence that authorizes them |
| `I10_OpIdentity` | each prepared kind carries its expected digest token and forwarded `client_msg_id` |

## Source anchors

Symbol names are the durable anchors; line numbers move as `main` advances.

| Area | Production anchor in `server/internal/hub/clientop` |
| --- | --- |
| operation identity and digest | `receipt.go` - `Prepare`, `State`, `GroupKind`, `IsGroup`, `TaskWriteWithReceipt` |
| ownership gate | `owned_receipt.go` - `OwnedReceipt` |
| stale convergence and terminal projection | `converge.go` - `ActivityAt`, `IsStalePending`, `IsStaleRecovered`, `IsTerminal`, `Converge`, `ReadView` |
| timeout and held-start classification | `deadline.go` - `DeadlineDeliveredNone`, `ClassifyHeldStartNodeErr` |
| send result and outcome classification | `send.go` - `ConvergeSendResult`, `SendOutcome` |
| send receipt binding and in-flight dedup | `send_receipt.go` - `SendReceipt`, `SendLog`, `SendFlight` |
| channel send claim and settlement | `channel_send.go` - `BeginChannelSend` |
| model-input proof projection | `model_input.go` - `RecordModelInput`, `WithModelInput`, `MessageTypedNothing` |

## Four anti-vacuity gates

### Gate 1 - base TLC runs (normal / fault / deadlock)

- `normal`: `AllSafe`, 0 errors, 0 deadlocks, 174 distinct states (1,777
  generated).
- `fault`: full graph, `AllSafe`, 0 errors, 0 deadlocks, 42,310 distinct
  states (526,807 generated).
- `deadlock`: full graph, no invariant, 0 errors, 0 deadlocks, 42,310
  distinct states.

### Gate 2 - reachability probes and independent graph check

The shared harness parses the exported DOT graph itself, checks that every
required action has edges and every state is reachable, BFS-computes the
shortest witness for each probe, and replays each TLC counterexample over the
parsed graph. Every probe must land on its target and be BFS-minimal:

| Probe | Target | BFS min |
| --- | --- | ---: |
| `Claimed` | operation claimed by manager A and pending | 3 |
| `Replayed` | done receipt replayed by the same owner without re-execution | 5 |
| `OwnerConflict` | pending receipt owned by A, selector B refused with `reused` | 5 |
| `ConvergedTimeout` | stale pending receipt converged to terminal unknown timeout | 5 |
| `RecoveredExpired` | recovered unknown receipt past the LateFinish grace window | 5 |
| `ChannelDelivered` | channel-send winner settled delivered with one dispatch | 6 |
| `ModelInputProjected` | read model-input proof projected as `read` | 8 |
| `DeadlineBareUnclear` | bare CodeDeadline classified `unclear` | 1 |

### Gate 3 - ablation

`cfg/ablate.cfg` sets `Strict = FALSE`, which lets stale convergence overwrite
a recorded `done` or `failed` receipt. TLC must fail and does: `AllSafe` is
violated through `I3_TerminalImmutable` when convergence replaces a recorded
done outcome. The strict graph proves the same trajectory is refused by
`ConvergeEligible`.

### Gate 4 - orthogonal single-line mutant kill matrix

Each mutant changes exactly one line of `ClientOpReceiptU1.tla`
(`single_line_diff=True`), kills exactly its directed invariant, and kills no
other declared invariant:

| Mutant | Perturbation | Killed invariant |
| --- | --- | --- |
| `M1_replay_reexecutes` | `ReplayOp` increments `execCount` | `I1_NoDuplicateExecution` only |
| `M2_claim_wrong_owner` | `ClaimOp` binds `opOwner` to `mgrB` | `I2_OwnerExclusive` only |
| `M3_converge_overwrites_terminal` | `ConvergeEligible` also accepts stale done/failed | `I3_TerminalImmutable` only |
| `M4_converged_retryable` | `ConvergeStale` leaves the timeout receipt retryable | `I4_ConvergedParity` only |
| `M5_terminal_projection_wrong` | `ObserveTerminal` always projects terminal true | `I5_TerminalProjection` only |
| `M6_model_projection_wrong` | `ProjectModelInput` always projects unconfirmed | `I6_ModelInputProjection` only |
| `M7_channel_begin_redispatches` | `ChannelBegin` drops the unbound-send guard | `I8_NoDuplicateDispatch` only |
| `M8_send_claim_no_target` | `SendClaim` records sending without a target | `I7_SendTargetExclusive` only |
| `M9_deadline_bare_reclaims` | `HeldBareDeadline` reports `not_sent` | `I9_DeadlineSafety` only |
| `M10_prepare_clarify_wrong_id` | `PrepareClarify` sets the message op id instead of `approval-question-op1` | `I10_OpIdentity` only |

## Trace refinement

`server/internal/hub/clientop/clientop_trace_test.go` drives deterministic
scenarios through the real `clientop` functions (`Prepare`, `OwnedReceipt`,
`State`, `MessageTypedNothing`, `Converge`, `IsTerminal`, `ReadView`,
`RecordModelInput`, `WithModelInput`, `SendReceipt`, `ConvergeSendResult`,
`BeginChannelSend`, `DeadlineDeliveredNone`, `ClassifyHeldStartNodeErr`) and
records one checkpoint per call over the closed TLA state vocabulary above.
The in-test op ledger mirrors the Hub/DB `BeginClientOp`, `FinishClientOp`,
`RecoverClientOps` and `ReopenClientOp` contracts exactly as existing tests
mirror `FinishClientOp`; `sent_messages` uses `clientoptest.SentMessages`.
When `PERSONA_CLIENTOP_TRACE_DIR` is set to a directory, each scenario writes
`<scenario>.jsonl`; unset or empty disables writing and the test still asserts
the real behavior and action coverage.

Scenarios cover: normal operation done and model-input projection, duplicate
replay while pending, ownership conflict and deny, stale pending convergence,
recovered unknown grace and expiry, held-start deadline classification, failed
and retryable-unknown reopen, recorded unknown delivered, channel-send
delivered, unknown and released outcomes, send result kept/failed/unknown and
duplicate/conflict receipts. All 48 modeled actions are exercised. The
committed `traces/` corpus is thirteen files / 166 checkpoints; the runner
regenerates it from current Go code and requires byte-identical output.

The shared `spec/formal/harness/trace_validator.py` replays each checkpoint
existentially over the TLC graph and runs all eight tamper classes
unconditionally: illegal initial action, skipped transition, forged state,
unknown action, seq gap, interleaved scenarios, empty file and tampered second
append segment.

## Running it

```sh
# Full local opt-in lane (needs JDK 17+/21; does not install Java):
/bin/bash scripts/ci/verify_formal_clientop.sh

# Explicit tamper self-test invocation (also the default):
/bin/bash scripts/ci/verify_formal_clientop.sh --tamper-selftest

# Use a preinstalled pinned jar (TLA2TOOLS_JAR wins over TLA_JAR):
TLA2TOOLS_JAR=/path/to/tla2tools.jar /bin/bash scripts/ci/verify_formal_clientop.sh

# Skip the mutant matrix while iterating:
SKIP_MUTANTS=1 /bin/bash scripts/ci/verify_formal_clientop.sh
```

All runner output and temporary module copies live under a `mktemp -d` work
directory outside the repository and are removed on exit, so concurrent runs
share no TLC state or trace output and ordinary `go test` leaves `git status`
clean.

## Explicit non-goals

- Unbounded proofs, wall-clock timers, Postgres transaction isolation, Hub HTTP
  route wiring and goroutine scheduling are covered by Go tests, not this
  bounded model.
- The Hub-level digest comparison (`op_id_reused`), `FinishClientOp` SQL
  conditional guard and `RecoverClientOps` startup statement are represented
  by the in-test ledger mirroring the DB contract; the model verifies the
  clientop decision logic around them.
- Hosted CI: this lane stays local opt-in and never edits
  `.github/workflows/*`.
