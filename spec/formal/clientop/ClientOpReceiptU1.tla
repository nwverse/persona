------------------------------ MODULE ClientOpReceiptU1 ------------------------------
(* Bounded TLA+ model of the Hub client-operation receipt state machine in
   server/internal/hub/clientop (issue #40625, Wave 7 Domain 2).

   The model covers the bounded core state machine of the clientop library:

   * Prepare: a message operation's forwarded body carries its op id as
     client_msg_id; a clarify body fills approval-question-<id> when absent and
     keeps an existing client_msg_id; a resolve digest maps values to keys; the
     receipt digest stays stable on replay.
   * OwnedReceipt: the resolved manager owner gates the receipt wrapper and the
     forward; a denied owner runs neither; a receipt is claimed once by one
     owner and only that owner can replay it; a different owner is refused with
     op_id_reused without executing or taking over the receipt.
   * State / MessageTypedNothing: a manager answer settles a pending receipt to
     done, failed (typed nothing) or unknown (delivered unknown or a legacy
     unknown body); only a typed-nothing receipt can be safely reopened, and a
     reopened retry executes again.
   * Converge / IsTerminal / ActivityAt: stale pending operations and abandoned
     restart-recovered unknown receipts converge to a terminal unknown timeout
     result (delivered unknown, never retryable) without overwriting a
     concurrently recorded done/failed outcome; active operations stay
     untouched; the terminal projection matches the receipt state, activity age
     and recovery grace window.
   * RecordModelInput / WithModelInput: a message receipt projects the reported
     model-input proof as read or cancelled, otherwise unconfirmed.
   * SendReceipt / ConvergeSendResult / SendLog / BeginChannelSend: a
     client_msg_id binds one send target; duplicate claims replay the bound
     state; a different target is refused; a definitive negative outcome
     releases the binding and allows a new claim, while delivered, unknown,
     later and timeout outcomes keep it; only the channel-send winner gets a
     settlement callback and dispatches, and its settlement is delivered,
     unknown or released.
   * DeadlineDeliveredNone / ClassifyHeldStartNodeErr: only a CodeDeadline
     refusal with explicit delivered:"none" (or an offline node) authorizes
     NotSent/reclaim; a bare deadline, unknown delivery, dropped RPC, manager
     offline, node closed or nil error stays Unclear.

   Strict = TRUE models the current Go guards. Strict = FALSE is the ablation
   that lets stale convergence overwrite a recorded done/failed outcome and must
   be caught by TLC.

   The bounded state space records only the receipt fields and the outcome of
   the last explicit production call. There is no unbounded counter: the
   operation execution count is bounded at 2 so a mutated duplicate-execution
   guard has a finite counterexample. *)

EXTENDS Naturals, TLC

CONSTANT Strict

VARIABLES
  prepared,        (* Prepare result: "none" | "message" | "clarify" | "clarify_kept" | "resolve" | "claimed" *)
  digest,          (* receipt digest token: "none" | "d1" *)
  clientMsgID,     (* forwarded client_msg_id: "none" | "op1" | "approval-question-op1" | "kept" *)
  reqOwner,        (* OwnedReceipt resolved manager: "none" | "mgrA" | "mgrB" *)
  opState,         (* client_ops receipt state: "none" | "pending" | "done" | "failed" | "unknown" *)
  opOwner,         (* manager that claimed the receipt: "none" | "mgrA" | "mgrB" *)
  execOwner,       (* manager that executed the operation: "none" | "mgrA" | "mgrB" *)
  execCount,       (* operation executions: 0..2 *)
  reopened,        (* a typed-nothing receipt was reopened for a retry *)
  converged,       (* stale convergence wrote the timeout unknown result *)
  retryable,       (* current result is confirmed typed-nothing / safely reopenable *)
  locked,          (* recorded terminal outcome: "none" | "done" | "failed" | "unknown" *)
  age,             (* activity age: "fresh" | "stale" *)
  recovered,       (* restart recovery window: "none" | "grace" | "expired" *)
  terminal,        (* observed IsTerminal projection *)
  modelInput,      (* recorded model-input report: "none" | "read" | "cancelled" *)
  modelProjected,  (* projected WithModelInput state: "unconfirmed" | "read" | "cancelled" *)
  projectedFresh,  (* a projection was computed for the current report *)
  sendTarget,      (* client_msg_id bound target: "none" | "t1" *)
  sendState,       (* sent_messages receipt state: "none" | "sending" | "delivered" | "unknown" | "later" *)
  dispatches,      (* send dispatches for the current binding: 0..2 *)
  channelClaim,    (* channel send winner callback: "none" | "held" *)
  heldEvidence,    (* held-start error evidence: "none" | "offline" | "deadline_none_retryable" | "deadline_none_terminal" | "bare_deadline" | "ordinary_refusal" | "unclear_other" *)
  heldOutcome,     (* ClassifyHeldStartNodeErr outcome: "none" | "not_sent" | "refused" | "unclear" *)
  last             (* last production call outcome *)

vars == <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
          execCount, reopened, converged, retryable, locked, age, recovered,
          terminal, modelInput, modelProjected, projectedFresh, sendTarget,
          sendState, dispatches, channelClaim, heldEvidence, heldOutcome, last>>

Init ==
  /\ prepared = "none"
  /\ digest = "none"
  /\ clientMsgID = "none"
  /\ reqOwner = "none"
  /\ opState = "none"
  /\ opOwner = "none"
  /\ execOwner = "none"
  /\ execCount = 0
  /\ reopened = FALSE
  /\ converged = FALSE
  /\ retryable = FALSE
  /\ locked = "none"
  /\ age = "fresh"
  /\ recovered = "none"
  /\ terminal = FALSE
  /\ modelInput = "none"
  /\ modelProjected = "unconfirmed"
  /\ projectedFresh = FALSE
  /\ sendTarget = "none"
  /\ sendState = "none"
  /\ dispatches = 0
  /\ channelClaim = "none"
  /\ heldEvidence = "none"
  /\ heldOutcome = "none"
  /\ last = "none"

(* Prepare for a message operation: client_msg_id becomes the op id and the
   receipt digest is stable. *)
PrepareMessage ==
  /\ prepared = "none"
  /\ prepared' = "message"
  /\ digest' = "d1"
  /\ clientMsgID' = "op1"
  /\ last' = "prepared"
  /\ UNCHANGED <<reqOwner, opState, opOwner, execOwner, execCount, reopened, converged,
                  retryable, locked, age, recovered, terminal, modelInput, modelProjected,
                  projectedFresh, sendTarget, sendState, dispatches, channelClaim,
                  heldEvidence, heldOutcome>>

(* Prepare for a clarify operation without a client_msg_id: the manager dedupe
   id becomes approval-question-<op id>. *)
PrepareClarify ==
  /\ prepared = "none"
  /\ prepared' = "clarify"
  /\ digest' = "d1"
  /\ clientMsgID' = "approval-question-op1"
  /\ last' = "prepared"
  /\ UNCHANGED <<reqOwner, opState, opOwner, execOwner, execCount, reopened, converged,
                  retryable, locked, age, recovered, terminal, modelInput, modelProjected,
                  projectedFresh, sendTarget, sendState, dispatches, channelClaim,
                  heldEvidence, heldOutcome>>

(* Prepare for a clarify operation that already carries a client_msg_id: it is
   kept on retry. *)
PrepareClarifyKept ==
  /\ prepared = "none"
  /\ prepared' = "clarify_kept"
  /\ digest' = "d1"
  /\ clientMsgID' = "kept"
  /\ last' = "prepared"
  /\ UNCHANGED <<reqOwner, opState, opOwner, execOwner, execCount, reopened, converged,
                  retryable, locked, age, recovered, terminal, modelInput, modelProjected,
                  projectedFresh, sendTarget, sendState, dispatches, channelClaim,
                  heldEvidence, heldOutcome>>

(* Prepare for a resolve operation: the digest covers the answer keys, not the
   person's values, and no client_msg_id is added. *)
PrepareResolve ==
  /\ prepared = "none"
  /\ prepared' = "resolve"
  /\ digest' = "d1"
  /\ clientMsgID' = "none"
  /\ last' = "prepared"
  /\ UNCHANGED <<reqOwner, opState, opOwner, execOwner, execCount, reopened, converged,
                  retryable, locked, age, recovered, terminal, modelInput, modelProjected,
                  projectedFresh, sendTarget, sendState, dispatches, channelClaim,
                  heldEvidence, heldOutcome>>

(* A retry under the same operation id prepares the same digest. *)
PrepareReplay ==
  /\ prepared /= "none"
  /\ last' = "digest_stable"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  sendState, dispatches, channelClaim, heldEvidence, heldOutcome>>

(* OwnedReceipt resolves the effective manager and forwards with it attached. *)
OwnedAcceptA ==
  /\ reqOwner' = "mgrA"
  /\ last' = "owner_a"
  /\ UNCHANGED <<prepared, digest, clientMsgID, opState, opOwner, execOwner, execCount,
                  reopened, converged, retryable, locked, age, recovered, terminal,
                  modelInput, modelProjected, projectedFresh, sendTarget, sendState,
                  dispatches, channelClaim, heldEvidence, heldOutcome>>

OwnedAcceptB ==
  /\ reqOwner' = "mgrB"
  /\ last' = "owner_b"
  /\ UNCHANGED <<prepared, digest, clientMsgID, opState, opOwner, execOwner, execCount,
                  reopened, converged, retryable, locked, age, recovered, terminal,
                  modelInput, modelProjected, projectedFresh, sendTarget, sendState,
                  dispatches, channelClaim, heldEvidence, heldOutcome>>

(* Owner resolution refused: neither the receipt wrapper nor the forward runs. *)
OwnedDeny ==
  /\ reqOwner' = "none"
  /\ last' = "owner_denied"
  /\ UNCHANGED <<prepared, digest, clientMsgID, opState, opOwner, execOwner, execCount,
                  reopened, converged, retryable, locked, age, recovered, terminal,
                  modelInput, modelProjected, projectedFresh, sendTarget, sendState,
                  dispatches, channelClaim, heldEvidence, heldOutcome>>

(* The successful BeginClientOp inserter claims the receipt once and executes. *)
ClaimOp ==
  /\ prepared /= "none" /\ prepared /= "claimed"
  /\ reqOwner /= "none" /\ opState = "none"
  /\ opOwner' = reqOwner
  /\ execOwner' = reqOwner
  /\ opState' = "pending"
  /\ execCount' = 1
  /\ prepared' = "claimed"
  /\ locked' = "none"
  /\ converged' = FALSE
  /\ retryable' = FALSE
  /\ reopened' = FALSE
  /\ recovered' = "none"
  /\ age' = "fresh"
  /\ terminal' = FALSE
  /\ heldEvidence' = "none"
  /\ heldOutcome' = "none"
  /\ last' = "claimed"
  /\ UNCHANGED <<digest, clientMsgID, reqOwner, modelInput, modelProjected, projectedFresh,
                  sendTarget, sendState, dispatches, channelClaim>>

(* A duplicate under the same owner replays the existing receipt without
   executing the operation again. *)
ReplayOp ==
  /\ opState /= "none" /\ reqOwner /= "none" /\ reqOwner = opOwner
  /\ execCount < 2
  /\ execCount' = execCount
  /\ last' = "replayed"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  reopened, converged, retryable, locked, age, recovered, terminal,
                  modelInput, modelProjected, projectedFresh, sendTarget, sendState,
                  dispatches, channelClaim, heldEvidence, heldOutcome>>

(* A selector resolving to another manager cannot reuse the operation id. *)
ConflictOp ==
  /\ opState /= "none" /\ reqOwner /= "none" /\ reqOwner /= opOwner
  /\ last' = "reused"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  sendState, dispatches, channelClaim, heldEvidence, heldOutcome>>

(* State() classifies a 2xx manager answer as done. *)
FinishDone ==
  /\ opState = "pending"
  /\ opState' = "done"
  /\ locked' = "done"
  /\ retryable' = FALSE
  /\ age' = "fresh"
  /\ last' = "done"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opOwner, execOwner, execCount,
                  reopened, converged, recovered, terminal, modelInput, modelProjected,
                  projectedFresh, sendTarget, sendState, dispatches, channelClaim,
                  heldEvidence, heldOutcome>>

(* State() classifies a 400/409 refusal as failed; MessageTypedNothing confirms
   the manager typed nothing, so a retry may reopen it. *)
FinishFailed ==
  /\ opState = "pending"
  /\ opState' = "failed"
  /\ locked' = "failed"
  /\ retryable' = TRUE
  /\ age' = "fresh"
  /\ last' = "failed"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opOwner, execOwner, execCount,
                  reopened, converged, recovered, terminal, modelInput, modelProjected,
                  projectedFresh, sendTarget, sendState, dispatches, channelClaim,
                  heldEvidence, heldOutcome>>

(* State() classifies a delivered:"unknown" answer as unknown and not reopenable. *)
FinishUnknown ==
  /\ opState = "pending"
  /\ opState' = "unknown"
  /\ locked' = "unknown"
  /\ retryable' = FALSE
  /\ recovered' = "none"
  /\ age' = "fresh"
  /\ last' = "unknown"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opOwner, execOwner, execCount,
                  reopened, converged, terminal, modelInput, modelProjected,
                  projectedFresh, sendTarget, sendState, dispatches, channelClaim,
                  heldEvidence, heldOutcome>>

(* State() classifies a legacy 5xx body without delivered as unknown, and
   MessageTypedNothing still permits a safe reopen. *)
FinishUnknownRetryable ==
  /\ opState = "pending"
  /\ opState' = "unknown"
  /\ locked' = "unknown"
  /\ retryable' = TRUE
  /\ recovered' = "none"
  /\ age' = "fresh"
  /\ last' = "unknown_retryable"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opOwner, execOwner, execCount,
                  reopened, converged, terminal, modelInput, modelProjected,
                  projectedFresh, sendTarget, sendState, dispatches, channelClaim,
                  heldEvidence, heldOutcome>>

(* Only a confirmed typed-nothing receipt reopens; the retry starts pending. *)
ReopenOp ==
  /\ (opState = "failed" \/ opState = "unknown") /\ retryable /\ ~reopened
  /\ opState' = "pending"
  /\ reopened' = TRUE
  /\ locked' = "none"
  /\ retryable' = FALSE
  /\ recovered' = "none"
  /\ age' = "fresh"
  /\ last' = "reopened"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opOwner, execOwner, execCount,
                  converged, terminal, modelInput, modelProjected, projectedFresh,
                  sendTarget, sendState, dispatches, channelClaim, heldEvidence, heldOutcome>>

(* The retry that atomically reopened the receipt executes it again. *)
ClaimRetry ==
  /\ opState = "pending" /\ reopened /\ reqOwner = opOwner /\ execCount < 2
  /\ execCount' = 1 + execCount
  /\ last' = "re_executed"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  reopened, converged, retryable, locked, age, recovered, terminal,
                  modelInput, modelProjected, projectedFresh, sendTarget, sendState,
                  dispatches, channelClaim, heldEvidence, heldOutcome>>

(* ActivityAt crosses PendingStaleAfter. *)
AdvanceAge ==
  /\ opState /= "none" /\ age = "fresh"
  /\ age' = "stale"
  /\ last' = "aged"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, recovered, terminal,
                  modelInput, modelProjected, projectedFresh, sendTarget, sendState,
                  dispatches, channelClaim, heldEvidence, heldOutcome>>

(* RecoverClientOps turns an interrupted pending operation into an unknown
   receipt without a result inside its LateFinish grace window. *)
RecoverOp ==
  /\ opState = "pending" /\ recovered = "none"
  /\ opState' = "unknown"
  /\ recovered' = "grace"
  /\ retryable' = FALSE
  /\ age' = "fresh"
  /\ last' = "recovered"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opOwner, execOwner, execCount,
                  reopened, converged, locked, terminal, modelInput, modelProjected,
                  projectedFresh, sendTarget, sendState, dispatches, channelClaim,
                  heldEvidence, heldOutcome>>

(* The LateFinish grace window elapses. *)
GraceElapsed ==
  /\ recovered = "grace"
  /\ recovered' = "expired"
  /\ last' = "grace_over"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, terminal,
                  modelInput, modelProjected, projectedFresh, sendTarget, sendState,
                  dispatches, channelClaim, heldEvidence, heldOutcome>>

ConvergeEligible == (opState = "pending" /\ age = "stale") \/ (opState = "unknown" /\ recovered = "expired" /\ age = "stale") \/ (~Strict /\ (opState = "done" \/ opState = "failed"))

(* Converge durably settles a stale pending or abandoned recovered-unknown
   receipt to unknown with the timeout result; a recorded done/failed outcome
   is never overwritten while Strict is TRUE. *)
ConvergeStale ==
  /\ ConvergeEligible
  /\ opState' = "unknown"
  /\ converged' = TRUE /\ retryable' = FALSE
  /\ recovered' = "none"
  /\ locked' = IF locked = "none" THEN "unknown" ELSE locked
  /\ age' = "fresh"
  /\ last' = "converged"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opOwner, execOwner, execCount,
                  reopened, terminal, modelInput, modelProjected, projectedFresh,
                  sendTarget, sendState, dispatches, channelClaim, heldEvidence, heldOutcome>>

(* Active, reopened, grace-window and already-settled receipts stay untouched. *)
ConvergeUntouched ==
  /\ ~ConvergeEligible
  /\ last' = "untouched"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  sendState, dispatches, channelClaim, heldEvidence, heldOutcome>>

TerminalNow(state, ageVal, rec) ==
  state = "done" \/ state = "failed"
  \/ (state = "pending" /\ ageVal = "stale")
  \/ (state = "unknown" /\ rec /= "grace")

(* IsTerminal / ReadView project the terminal bit from the receipt state. *)
ObserveTerminal ==
  /\ terminal' = TerminalNow(opState, age, recovered)
  /\ last' = "observed"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  modelInput, modelProjected, projectedFresh, sendTarget, sendState,
                  dispatches, channelClaim, heldEvidence, heldOutcome>>

ModelProjectedNow(input) == IF input = "read" THEN "read" ELSE IF input = "cancelled" THEN "cancelled" ELSE "unconfirmed"

(* RecordModelInput stores a valid read proof and invalidates any old view. *)
RecordRead ==
  /\ opState = "done" /\ sendState = "delivered"
  /\ modelInput' = "read"
  /\ modelProjected' = "unconfirmed"
  /\ projectedFresh' = FALSE
  /\ last' = "model_recorded"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, sendTarget, sendState, dispatches, channelClaim,
                  heldEvidence, heldOutcome>>

RecordCancelled ==
  /\ opState = "done" /\ sendState = "delivered"
  /\ modelInput' = "cancelled"
  /\ modelProjected' = "unconfirmed"
  /\ projectedFresh' = FALSE
  /\ last' = "model_recorded"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, sendTarget, sendState, dispatches, channelClaim,
                  heldEvidence, heldOutcome>>

(* An invalid or unavailable report is rejected without changing the stored
   proof. *)
RecordInvalid ==
  /\ opState = "done" /\ sendState = "delivered"
  /\ last' = "model_invalid"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  sendState, dispatches, channelClaim, heldEvidence, heldOutcome>>

(* WithModelInput / ReadView project the stored report, never the transport. *)
ProjectModelInput ==
  /\ opState = "done" /\ sendState = "delivered"
  /\ modelProjected' = IF modelInput = "read" THEN "read" ELSE IF modelInput = "cancelled" THEN "cancelled" ELSE "unconfirmed"
  /\ projectedFresh' = TRUE
  /\ last' = "model_projected"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, sendTarget, sendState, dispatches, channelClaim,
                  heldEvidence, heldOutcome>>

(* SendReceipt read: no receipt for the id permits preparation. *)
SendRead ==
  /\ opState = "done" /\ sendState = "none"
  /\ last' = "send_read_clear"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  sendState, dispatches, channelClaim, heldEvidence, heldOutcome>>

(* SendReceipt claim: the first claim binds the target and records sending. *)
SendClaim ==
  /\ opState = "done" /\ sendState = "none" /\ dispatches < 2
  /\ sendState' = "sending" /\ sendTarget' = "t1" /\ dispatches' = dispatches + 1
  /\ last' = "send_claimed"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, channelClaim,
                  heldEvidence, heldOutcome>>

(* SendReceipt duplicate claim by the original target replays the bound state. *)
SendDuplicate ==
  /\ opState = "done" /\ sendState /= "none" /\ sendTarget = "t1"
  /\ last' = "send_duplicate"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  sendState, dispatches, channelClaim, heldEvidence, heldOutcome>>

(* SendReceipt for another target refuses ErrSendTarget without rebinding. *)
SendConflict ==
  /\ opState = "done" /\ sendState /= "none" /\ sendTarget = "t1"
  /\ last' = "send_target_conflict"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  sendState, dispatches, channelClaim, heldEvidence, heldOutcome>>

(* ConvergeSendResult 200: delivered keeps the target bound. *)
SendResultDelivered ==
  /\ opState = "done" /\ sendState = "sending" /\ channelClaim = "none"
  /\ sendState' = "delivered"
  /\ last' = "send_delivered"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  dispatches, channelClaim, heldEvidence, heldOutcome>>

(* ConvergeSendResult 202 later: kept by the manager, still bound. *)
SendResultKept ==
  /\ opState = "done" /\ sendState = "sending" /\ channelClaim = "none"
  /\ sendState' = "later"
  /\ last' = "send_kept"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  dispatches, channelClaim, heldEvidence, heldOutcome>>

(* ConvergeSendResult confirmed unreached: the row is released for safe retry. *)
SendResultFailed ==
  /\ opState = "done" /\ sendState = "sending" /\ channelClaim = "none"
  /\ sendState' = "none"
  /\ sendTarget' = "none"
  /\ dispatches' = 0
  /\ last' = "send_failed"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, channelClaim,
                  heldEvidence, heldOutcome>>

(* ConvergeSendResult timeout or ambiguous answer: unknown stays bound. *)
SendResultUnknown ==
  /\ opState = "done" /\ sendState = "sending" /\ channelClaim = "none"
  /\ sendState' = "unknown"
  /\ last' = "send_unknown"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  dispatches, channelClaim, heldEvidence, heldOutcome>>

(* BeginChannelSend winner: only this caller gets the settle callback and
   dispatches to the node. *)
ChannelBegin ==
  /\ opState = "done" /\ sendState = "none" /\ channelClaim = "none" /\ dispatches < 2
  /\ sendTarget' = "t1" /\ sendState' = "sending" /\ channelClaim' = "held" /\ dispatches' = dispatches + 1
  /\ last' = "channel_claimed"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, heldEvidence,
                  heldOutcome>>

(* BeginChannelSend for an accepted send answers sent_before without dispatch. *)
ChannelReplay ==
  /\ opState = "done" /\ sendState = "delivered"
  /\ last' = "channel_sent_before"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  sendState, dispatches, channelClaim, heldEvidence, heldOutcome>>

(* BeginChannelSend for a sending or unknown receipt answers in doubt without
   dispatch. *)
ChannelInDoubt ==
  /\ opState = "done" /\ (sendState = "sending" \/ sendState = "unknown")
  /\ last' = "channel_in_doubt"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  sendState, dispatches, channelClaim, heldEvidence, heldOutcome>>

(* BeginChannelSend for another target refuses the reused client_msg_id. *)
ChannelConflict ==
  /\ opState = "done" /\ sendState /= "none"
  /\ last' = "channel_reused"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  sendState, dispatches, channelClaim, heldEvidence, heldOutcome>>

(* Settlement with a delivered ack keeps the send bound delivered. *)
ChannelSettleDelivered ==
  /\ opState = "done" /\ channelClaim = "held" /\ sendState = "sending"
  /\ sendState' = "delivered"
  /\ channelClaim' = "none"
  /\ last' = "channel_settled_delivered"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  dispatches, heldEvidence, heldOutcome>>

(* Settlement with an ambiguous or lost reply keeps the send bound unknown. *)
ChannelSettleUnknown ==
  /\ opState = "done" /\ channelClaim = "held" /\ sendState = "sending"
  /\ sendState' = "unknown"
  /\ channelClaim' = "none"
  /\ last' = "channel_settled_unknown"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  dispatches, heldEvidence, heldOutcome>>

(* Only definitive negative evidence releases the claim and clears the binding
   so a later retry may claim and dispatch again. *)
ChannelSettleReleased ==
  /\ opState = "done" /\ channelClaim = "held" /\ sendState = "sending"
  /\ sendState' = "none"
  /\ sendTarget' = "none"
  /\ channelClaim' = "none"
  /\ dispatches' = 0
  /\ last' = "channel_settled_released"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, heldEvidence,
                  heldOutcome>>

(* ClassifyHeldStartNodeErr: an offline node proves nothing was sent. *)
HeldOffline ==
  /\ opState = "none"
  /\ heldEvidence' = "offline" /\ heldOutcome' = "not_sent"
  /\ last' = "held_not_sent"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  sendState, dispatches, channelClaim>>

(* CodeDeadline with delivered:"none" and retryable is NotSent. *)
HeldDeadlineRetryable ==
  /\ opState = "none"
  /\ heldEvidence' = "deadline_none_retryable" /\ heldOutcome' = "not_sent"
  /\ last' = "held_not_sent"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  sendState, dispatches, channelClaim>>

(* CodeDeadline with delivered:"none" and not retryable is Refused. *)
HeldDeadlineRefused ==
  /\ opState = "none"
  /\ heldEvidence' = "deadline_none_terminal" /\ heldOutcome' = "refused"
  /\ last' = "held_refused"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  sendState, dispatches, channelClaim>>

(* A bare CodeDeadline without delivered:"none" stays Unclear. *)
HeldBareDeadline ==
  /\ opState = "none"
  /\ heldEvidence' = "bare_deadline" /\ heldOutcome' = "unclear"
  /\ last' = "held_unclear"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  sendState, dispatches, channelClaim>>

(* An ordinary non-deadline refusal is Refused. *)
HeldOrdinaryRefusal ==
  /\ opState = "none"
  /\ heldEvidence' = "ordinary_refusal" /\ heldOutcome' = "refused"
  /\ last' = "held_refused"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  sendState, dispatches, channelClaim>>

(* Nil error, manager offline, dropped RPC, node closed or delivered unknown
   stays Unclear. *)
HeldUnclearOther ==
  /\ opState = "none"
  /\ heldEvidence' = "unclear_other" /\ heldOutcome' = "unclear"
  /\ last' = "held_unclear"
  /\ UNCHANGED <<prepared, digest, clientMsgID, reqOwner, opState, opOwner, execOwner,
                  execCount, reopened, converged, retryable, locked, age, recovered,
                  terminal, modelInput, modelProjected, projectedFresh, sendTarget,
                  sendState, dispatches, channelClaim>>

Next ==
  \/ PrepareMessage
  \/ PrepareClarify
  \/ PrepareClarifyKept
  \/ PrepareResolve
  \/ PrepareReplay
  \/ OwnedAcceptA
  \/ OwnedAcceptB
  \/ OwnedDeny
  \/ ClaimOp
  \/ ReplayOp
  \/ ConflictOp
  \/ FinishDone
  \/ FinishFailed
  \/ FinishUnknown
  \/ FinishUnknownRetryable
  \/ ReopenOp
  \/ ClaimRetry
  \/ AdvanceAge
  \/ RecoverOp
  \/ GraceElapsed
  \/ ConvergeStale
  \/ ConvergeUntouched
  \/ ObserveTerminal
  \/ RecordRead
  \/ RecordCancelled
  \/ RecordInvalid
  \/ ProjectModelInput
  \/ SendRead
  \/ SendClaim
  \/ SendDuplicate
  \/ SendConflict
  \/ SendResultDelivered
  \/ SendResultKept
  \/ SendResultFailed
  \/ SendResultUnknown
  \/ ChannelBegin
  \/ ChannelReplay
  \/ ChannelInDoubt
  \/ ChannelConflict
  \/ ChannelSettleDelivered
  \/ ChannelSettleUnknown
  \/ ChannelSettleReleased
  \/ HeldOffline
  \/ HeldDeadlineRetryable
  \/ HeldDeadlineRefused
  \/ HeldBareDeadline
  \/ HeldOrdinaryRefusal
  \/ HeldUnclearOther

(* Happy path: prepare a message, resolve the owner, claim and finish done,
   replay duplicates, deliver one send and project model input; no failure,
   recovery, convergence or conflict edge. *)
NormalNext ==
  \/ PrepareMessage
  \/ OwnedAcceptA
  \/ ClaimOp
  \/ ReplayOp
  \/ FinishDone
  \/ ConvergeUntouched
  \/ ObserveTerminal
  \/ SendRead
  \/ SendClaim
  \/ SendResultDelivered
  \/ SendDuplicate
  \/ SendConflict
  \/ ChannelBegin
  \/ ChannelSettleDelivered
  \/ ChannelReplay
  \/ ChannelConflict
  \/ RecordRead
  \/ RecordCancelled
  \/ RecordInvalid
  \/ ProjectModelInput

I1_NoDuplicateExecution == (execCount <= 1) \/ reopened
I2_OwnerExclusive ==
  /\ (opState = "none") = (opOwner = "none")
  /\ (opState = "none") = (execOwner = "none")
  /\ (opState /= "none") => (execOwner = opOwner)
I3_TerminalImmutable == (locked /= "none") => (opState = locked)
I4_ConvergedParity == converged => (opState = "unknown" /\ ~retryable /\ recovered = "none")
I5_TerminalProjection == (last = "observed") => (terminal = TerminalNow(opState, age, recovered))
I6_ModelInputProjection ==
  /\ projectedFresh => (modelProjected = ModelProjectedNow(modelInput))
  /\ (modelProjected /= "unconfirmed") => (modelProjected = modelInput)
I7_SendTargetExclusive ==
  /\ (sendState = "none") = (sendTarget = "none")
  /\ (channelClaim = "held") => (sendState = "sending" /\ sendTarget /= "none")
I8_NoDuplicateDispatch ==
  /\ dispatches <= 1
  /\ (sendState = "none") => (dispatches = 0)
  /\ (sendState /= "none") => (dispatches = 1)
  /\ (channelClaim = "held") => (sendState = "sending")
I9_DeadlineSafety ==
  /\ (heldOutcome = "not_sent") => (heldEvidence = "offline" \/ heldEvidence = "deadline_none_retryable")
  /\ (heldOutcome = "refused") => (heldEvidence = "deadline_none_terminal" \/ heldEvidence = "ordinary_refusal")
  /\ (heldOutcome = "unclear") => (heldEvidence = "bare_deadline" \/ heldEvidence = "unclear_other")
I10_OpIdentity ==
  /\ (prepared = "none") => (digest = "none" /\ clientMsgID = "none")
  /\ (prepared = "message") => (digest = "d1" /\ clientMsgID = "op1")
  /\ (prepared = "clarify") => (digest = "d1" /\ clientMsgID = "approval-question-op1")
  /\ (prepared = "clarify_kept") => (digest = "d1" /\ clientMsgID = "kept")
  /\ (prepared = "resolve") => (digest = "d1" /\ clientMsgID = "none")
  /\ (prepared = "claimed") => (digest = "d1" /\ clientMsgID \in {"op1", "approval-question-op1", "kept", "none"})

AllSafe ==
  /\ I1_NoDuplicateExecution
  /\ I2_OwnerExclusive
  /\ I3_TerminalImmutable
  /\ I4_ConvergedParity
  /\ I5_TerminalProjection
  /\ I6_ModelInputProjection
  /\ I7_SendTargetExclusive
  /\ I8_NoDuplicateDispatch
  /\ I9_DeadlineSafety
  /\ I10_OpIdentity

ProbeClaimed == ~(opState = "pending" /\ opOwner = "mgrA" /\ execCount = 1 /\ last = "claimed")
ProbeReplayed == ~(opState = "done" /\ opOwner = "mgrA" /\ execCount = 1 /\ last = "replayed")
ProbeOwnerConflict == ~(opState = "pending" /\ opOwner = "mgrA" /\ reqOwner = "mgrB" /\ last = "reused")
ProbeConvergedTimeout == ~(opState = "unknown" /\ converged = TRUE /\ retryable = FALSE /\ locked = "unknown" /\ recovered = "none" /\ last = "converged")
ProbeRecoveredExpired == ~(opState = "unknown" /\ recovered = "expired" /\ locked = "none" /\ last = "grace_over")
ProbeChannelDelivered == ~(opState = "done" /\ sendState = "delivered" /\ channelClaim = "none" /\ dispatches = 1 /\ sendTarget = "t1" /\ last = "channel_settled_delivered")
ProbeModelInputProjected == ~(modelInput = "read" /\ modelProjected = "read" /\ projectedFresh = TRUE /\ last = "model_projected")
ProbeDeadlineBareUnclear == ~(heldEvidence = "bare_deadline" /\ heldOutcome = "unclear" /\ last = "held_unclear")

=============================================================================
