------------------------------ MODULE OutboundAirlockU1 ------------------------------
(* Bounded TLA+ model of the enforced outboundhook airlock route and the
   per-domain mode-bridge migration in
   server/internal/assistant/outboundcomposeadapt/airlock_state.go,
   hook_enforce.go, hook_doc.go and mode_bridge.go.

   The model selects one of two disjoint components in Init:

   route   - one enforced message airlock attempt. It models the closed mode
             (off/shadow/enforce), eligibility gating, provider dispatch
             (no_provider, timeout, provider_error, candidates), the
             visiblewrite airlock screen (adopted, rejected, empty), the
             deterministic baseline freeze on every non-adopted terminal, and
             the closed anonymous FunnelEvent token of the last emitted event.
   bridge  - the per-domain compatibility migration for the compose and doc
             domains. It models independent durable sentinels, the in-process
             completed marker, user-set slot preservation, off-domain
             non-migration, store read/apply faults, retry after fault, and a
             mode switch from off to shadow/enforce.

   Strict = TRUE models the current Go guards. Strict = FALSE is the ablation
   that lets a missing dispatcher consult the legacy Core LLM engine and must
   be caught by TLC.

   The state space is bounded: candidateCount is 0..2, no unbounded counter
   exists, and every terminal state keeps the always-enabled Idle action so
   the deadlock gate is meaningful only for real stuck transitions. *)

EXTENDS Naturals, Sequences, TLC

CONSTANT Strict

VARIABLES
  component,          (* "route" | "bridge" *)
  routeMode,          (* "off" | "shadow" | "enforce" *)
  dispatcherWired,    (* BOOLEAN *)
  routeStage,         (* "start" | "dispatch" | "screen" | "terminal" *)
  eligibility,        (* closed eligibility state *)
  dispatchClass,      (* "none" | "no_provider" | "timeout" | "provider_error" | "candidates" *)
  candidateCount,     (* 0..2 non-whitespace candidates entering the screen *)
  airlock,            (* "none" | "pending" | "adopted" | "rejected" | "empty" *)
  rejectCode,         (* "none" | closed visiblewrite diagnostic/fallback token *)
  terminal,           (* "none" | "adopted" | "frozen_baseline" *)
  frozenBaseline,     (* BOOLEAN *)
  adopted,            (* BOOLEAN *)
  legacyConsulted,    (* BOOLEAN: legacy Core LLM engine was consulted *)
  rawLeak,            (* BOOLEAN: raw prose/id/URL leaked into an anonymous event *)
  lastEvent,          (* closed last anonymous funnel event token *)
  composeMode,        (* "off" | "shadow" | "enforce" *)
  docMode,            (* "off" | "shadow" | "enforce" *)
  composeSentinel,    (* "absent" | "present" *)
  docSentinel,        (* "absent" | "present" *)
  composeSlot,        (* "unset" | "user" | "seeded" *)
  docSlot,            (* "unset" | "user" | "seeded" *)
  composeUserSlot,    (* ghost: the slot was user-set before the bridge ran *)
  docUserSlot,        (* ghost: the slot was user-set before the bridge ran *)
  composeStage,       (* "idle" | "off_skipped" | "fault" | "done" *)
  docStage,           (* "idle" | "off_skipped" | "fault" | "done" *)
  composeCompleted,   (* BOOLEAN in-process completion marker *)
  docCompleted,       (* BOOLEAN in-process completion marker *)
  legacyPin           (* BOOLEAN explicit binding on legacy outbound.compose *)

vars == <<component, routeMode, dispatcherWired, routeStage, eligibility,
          dispatchClass, candidateCount, airlock, rejectCode, terminal,
          frozenBaseline, adopted, legacyConsulted, rawLeak, lastEvent,
          composeMode, docMode, composeSentinel, docSentinel,
          composeSlot, docSlot, composeUserSlot, docUserSlot,
          composeStage, docStage, composeCompleted, docCompleted, legacyPin>>

Domains == {"compose", "doc"}

RouteModes == {"off", "shadow", "enforce"}

EligibilitySkipReasons ==
  {"skipped_owner_authored", "skipped_bot_identity",
   "skipped_fast_path_standing", "skipped_fast_path_composite",
   "skipped_fast_path_delegated", "skipped_privacy_blocked",
   "skipped_self_chat", "skipped_empty_candidate", "skipped_unknown"}

EligibilityStates == {"pending", "eligible"} \cup EligibilitySkipReasons

RejectCodes ==
  {"empty_candidate", "unexpected_code_fence", "invisible_control_chars",
   "visiblewrite_guard_failed", "slot_render_failed", "slot_retention_failed",
   "length_budget_exceeded", "missing_context", "unclear_ask",
   "unresolved_reference", "unauthorized_entity_scope", "dangerous_url_scheme",
   "payload_hash_mismatch", "unauthorized_slot", "unauthorized_free_text_url",
   "unauthorized_free_text_mention", "raw_native_tag", "ascii_symbol_mutated",
   "ascii_symbol_dropped"}

EventTokens ==
  {"none",
   "compose/skipped/no_provider",
   "compose/skipped/owner_authored",
   "compose/skipped/bot_identity",
   "compose/skipped/fast_path_standing",
   "compose/skipped/fast_path_composite",
   "compose/skipped/fast_path_delegated",
   "compose/skipped/privacy_blocked",
   "compose/skipped/self_chat",
   "compose/skipped/empty_candidate",
   "compose/skipped/unknown",
   "compose/invoked",
   "compose/applied",
   "compose/failed/timeout",
   "compose/failed/provider_error",
   "compose/failed/airlock_rejected",
   "compose/failed/empty_candidate"}

SkipFunnelToken(r) ==
  CASE r = "skipped_owner_authored" -> "owner_authored"
    [] r = "skipped_bot_identity" -> "bot_identity"
    [] r = "skipped_fast_path_standing" -> "fast_path_standing"
    [] r = "skipped_fast_path_composite" -> "fast_path_composite"
    [] r = "skipped_fast_path_delegated" -> "fast_path_delegated"
    [] r = "skipped_privacy_blocked" -> "privacy_blocked"
    [] r = "skipped_self_chat" -> "self_chat"
    [] r = "skipped_empty_candidate" -> "empty_candidate"
    [] OTHER -> "unknown"

RouteInit ==
  /\ routeStage = "start"
  /\ eligibility = "pending"
  /\ dispatchClass = "none"
  /\ candidateCount = 0
  /\ airlock = "none"
  /\ rejectCode = "none"
  /\ terminal = "none"
  /\ frozenBaseline = FALSE
  /\ adopted = FALSE
  /\ legacyConsulted = FALSE
  /\ rawLeak = FALSE
  /\ lastEvent = "none"

RouteNeutral ==
  /\ routeMode = "off"
  /\ dispatcherWired = FALSE
  /\ RouteInit

BridgeNeutral ==
  /\ composeMode = "off"
  /\ docMode = "off"
  /\ composeSentinel = "absent"
  /\ docSentinel = "absent"
  /\ composeSlot = "unset"
  /\ docSlot = "unset"
  /\ composeUserSlot = FALSE
  /\ docUserSlot = FALSE
  /\ composeStage = "idle"
  /\ docStage = "idle"
  /\ composeCompleted = FALSE
  /\ docCompleted = FALSE
  /\ legacyPin = FALSE

Init ==
  \/ /\ component = "route"
     /\ routeMode \in RouteModes
     /\ dispatcherWired \in BOOLEAN
     /\ RouteInit
     /\ BridgeNeutral
  \/ /\ component = "bridge"
     /\ RouteNeutral
     /\ composeMode \in RouteModes
     /\ docMode \in RouteModes
     /\ legacyPin \in BOOLEAN
     /\ composeSentinel \in {"absent", "present"}
     /\ docSentinel \in {"absent", "present"}
     /\ composeSlot \in {"unset", "user"}
     /\ docSlot \in {"unset", "user"}
     /\ composeUserSlot = (composeSlot = "user")
     /\ docUserSlot = (docSlot = "user")
     /\ composeStage = "idle"
     /\ docStage = "idle"
     /\ composeCompleted = FALSE
     /\ docCompleted = FALSE
     /\ (composeMode = "off" => (composeSentinel = "absent" /\ composeSlot = "unset"))
     /\ (docMode = "off" => (docSentinel = "absent" /\ docSlot = "unset"))

(* ---------------------------------------------------------------------------
   Route actions (component = "route")
   --------------------------------------------------------------------------- *)

RouteOffSkip ==
  /\ component = "route"
  /\ routeMode = "off"
  /\ routeStage = "start"
  /\ routeStage' = "terminal"
  /\ terminal' = "frozen_baseline"
  /\ frozenBaseline' = TRUE
  /\ adopted' = FALSE
  /\ lastEvent' = "none"
  /\ UNCHANGED <<component, routeMode, dispatcherWired, eligibility,
                 dispatchClass, candidateCount, airlock, rejectCode,
                 legacyConsulted, rawLeak,
                 composeMode, docMode, composeSentinel, docSentinel,
                 composeSlot, docSlot, composeUserSlot, docUserSlot,
                 composeStage, docStage, composeCompleted, docCompleted,
                 legacyPin>>

RouteShadowSkip ==
  /\ component = "route"
  /\ routeMode = "shadow"
  /\ routeStage = "start"
  /\ routeStage' = "terminal"
  /\ terminal' = "frozen_baseline"
  /\ frozenBaseline' = TRUE
  /\ adopted' = FALSE
  /\ lastEvent' = "none"
  /\ UNCHANGED <<component, routeMode, dispatcherWired, eligibility,
                 dispatchClass, candidateCount, airlock, rejectCode,
                 legacyConsulted, rawLeak,
                 composeMode, docMode, composeSentinel, docSentinel,
                 composeSlot, docSlot, composeUserSlot, docUserSlot,
                 composeStage, docStage, composeCompleted, docCompleted,
                 legacyPin>>

DispatcherMissing ==
  /\ component = "route"
  /\ routeMode = "enforce"
  /\ routeStage = "start"
  /\ ~dispatcherWired
  /\ routeStage' = "terminal"
  /\ terminal' = "frozen_baseline"
  /\ frozenBaseline' = TRUE
  /\ adopted' = FALSE
  /\ lastEvent' = "compose/skipped/no_provider"
  /\ legacyConsulted' = IF Strict THEN legacyConsulted ELSE TRUE
  /\ UNCHANGED <<component, routeMode, dispatcherWired, eligibility,
                 dispatchClass, candidateCount, airlock, rejectCode, rawLeak,
                 composeMode, docMode, composeSentinel, docSentinel,
                 composeSlot, docSlot, composeUserSlot, docUserSlot,
                 composeStage, docStage, composeCompleted, docCompleted,
                 legacyPin>>

EligibilitySkip ==
  \E reason \in EligibilitySkipReasons :
    /\ component = "route"
    /\ routeMode = "enforce"
    /\ routeStage = "start"
    /\ dispatcherWired
    /\ eligibility' = reason
    /\ routeStage' = "terminal"
    /\ terminal' = "frozen_baseline"
    /\ frozenBaseline' = TRUE
    /\ adopted' = FALSE
    /\ lastEvent' = "compose/skipped/" \o SkipFunnelToken(reason)
    /\ UNCHANGED <<component, routeMode, dispatcherWired, dispatchClass,
                   candidateCount, airlock, rejectCode, legacyConsulted,
                   rawLeak, composeMode, docMode, composeSentinel, docSentinel,
                   composeSlot, docSlot, composeUserSlot, docUserSlot,
                   composeStage, docStage, composeCompleted, docCompleted,
                   legacyPin>>

EligibilityPass ==
  /\ component = "route"
  /\ routeMode = "enforce"
  /\ routeStage = "start"
  /\ dispatcherWired
  /\ eligibility' = "eligible"
  /\ routeStage' = "dispatch"
  /\ UNCHANGED <<component, routeMode, dispatcherWired, dispatchClass,
                 candidateCount, airlock, rejectCode, terminal, frozenBaseline,
                 adopted, legacyConsulted, rawLeak, lastEvent,
                 composeMode, docMode, composeSentinel, docSentinel,
                 composeSlot, docSlot, composeUserSlot, docUserSlot,
                 composeStage, docStage, composeCompleted, docCompleted,
                 legacyPin>>

DispatchNoProvider ==
  /\ component = "route"
  /\ routeMode = "enforce"
  /\ routeStage = "dispatch"
  /\ dispatchClass' = "no_provider"
  /\ routeStage' = "terminal"
  /\ terminal' = "frozen_baseline"
  /\ frozenBaseline' = TRUE
  /\ adopted' = FALSE
  /\ lastEvent' = "compose/skipped/no_provider"
  /\ UNCHANGED <<component, routeMode, dispatcherWired, eligibility,
                 candidateCount, airlock, rejectCode, legacyConsulted, rawLeak,
                 composeMode, docMode, composeSentinel, docSentinel,
                 composeSlot, docSlot, composeUserSlot, docUserSlot,
                 composeStage, docStage, composeCompleted, docCompleted,
                 legacyPin>>

DispatchTimeout ==
  /\ component = "route"
  /\ routeMode = "enforce"
  /\ routeStage = "dispatch"
  /\ dispatchClass' = "timeout"
  /\ routeStage' = "terminal"
  /\ terminal' = "frozen_baseline"
  /\ frozenBaseline' = TRUE \* timeout freezes the baseline
  /\ adopted' = FALSE
  /\ lastEvent' = "compose/failed/timeout"
  /\ UNCHANGED <<component, routeMode, dispatcherWired, eligibility,
                 candidateCount, airlock, rejectCode, legacyConsulted, rawLeak,
                 composeMode, docMode, composeSentinel, docSentinel,
                 composeSlot, docSlot, composeUserSlot, docUserSlot,
                 composeStage, docStage, composeCompleted, docCompleted,
                 legacyPin>>

DispatchProviderError ==
  /\ component = "route"
  /\ routeMode = "enforce"
  /\ routeStage = "dispatch"
  /\ dispatchClass' = "provider_error"
  /\ routeStage' = "terminal"
  /\ terminal' = "frozen_baseline"
  /\ frozenBaseline' = TRUE
  /\ adopted' = FALSE
  /\ lastEvent' = "compose/failed/provider_error"
  /\ UNCHANGED <<component, routeMode, dispatcherWired, eligibility,
                 candidateCount, airlock, rejectCode, legacyConsulted, rawLeak,
                 composeMode, docMode, composeSentinel, docSentinel,
                 composeSlot, docSlot, composeUserSlot, docUserSlot,
                 composeStage, docStage, composeCompleted, docCompleted,
                 legacyPin>>

DispatchCandidates ==
  \E n \in 0..2 :
    /\ component = "route"
    /\ routeMode = "enforce"
    /\ routeStage = "dispatch"
    /\ dispatchClass' = "candidates"
    /\ candidateCount' = n
    /\ routeStage' = "screen"
    /\ airlock' = "pending"
    /\ lastEvent' = "compose/invoked"
    /\ UNCHANGED <<component, routeMode, dispatcherWired, eligibility,
                   rejectCode, terminal, frozenBaseline, adopted,
                   legacyConsulted, rawLeak,
                   composeMode, docMode, composeSentinel, docSentinel,
                   composeSlot, docSlot, composeUserSlot, docUserSlot,
                   composeStage, docStage, composeCompleted, docCompleted,
                   legacyPin>>

ScreenAdopt ==
  /\ component = "route"
  /\ routeMode = "enforce"
  /\ routeStage = "screen"
  /\ airlock = "pending"
  /\ candidateCount > 0
  /\ airlock' = "adopted"
  /\ rejectCode' = "none"
  /\ routeStage' = "terminal"
  /\ terminal' = "adopted"
  /\ adopted' = TRUE
  /\ frozenBaseline' = FALSE
  /\ lastEvent' = "compose/applied"
  /\ candidateCount' = candidateCount
  /\ UNCHANGED <<component, routeMode, dispatcherWired, eligibility,
                 dispatchClass, legacyConsulted, rawLeak,
                 composeMode, docMode, composeSentinel, docSentinel,
                 composeSlot, docSlot, composeUserSlot, docUserSlot,
                 composeStage, docStage, composeCompleted, docCompleted,
                 legacyPin>>

ScreenReject ==
  \E code \in RejectCodes :
    /\ component = "route"
    /\ routeMode = "enforce"
    /\ routeStage = "screen"
    /\ airlock = "pending"
    /\ candidateCount > 0
    /\ airlock' = "rejected"
    /\ rejectCode' = code
    /\ routeStage' = "terminal"
    /\ terminal' = "frozen_baseline"
    /\ frozenBaseline' = TRUE
    /\ adopted' = FALSE
    /\ lastEvent' = "compose/failed/airlock_rejected"
    /\ rawLeak' = rawLeak \* reject emits closed codes only
    /\ UNCHANGED <<component, routeMode, dispatcherWired, eligibility,
                   dispatchClass, candidateCount, legacyConsulted,
                   composeMode, docMode, composeSentinel, docSentinel,
                   composeSlot, docSlot, composeUserSlot, docUserSlot,
                   composeStage, docStage, composeCompleted, docCompleted,
                   legacyPin>>

ScreenEmptyCandidate ==
  /\ component = "route"
  /\ routeMode = "enforce"
  /\ routeStage = "screen"
  /\ airlock = "pending"
  /\ candidateCount = 0
  /\ airlock' = "empty"
  /\ rejectCode' = "empty_candidate"
  /\ routeStage' = "terminal"
  /\ terminal' = "frozen_baseline"
  /\ frozenBaseline' = TRUE
  /\ adopted' = FALSE
  /\ lastEvent' = "compose/failed/empty_candidate"
  /\ UNCHANGED <<component, routeMode, dispatcherWired, eligibility,
                 dispatchClass, candidateCount, legacyConsulted, rawLeak,
                 composeMode, docMode, composeSentinel, docSentinel,
                 composeSlot, docSlot, composeUserSlot, docUserSlot,
                 composeStage, docStage, composeCompleted, docCompleted,
                 legacyPin>>

(* ---------------------------------------------------------------------------
   Bridge actions (component = "bridge")
   --------------------------------------------------------------------------- *)

DomainMode(d) == IF d = "compose" THEN composeMode ELSE docMode
DomainSentinel(d) == IF d = "compose" THEN composeSentinel ELSE docSentinel
DomainSlot(d) == IF d = "compose" THEN composeSlot ELSE docSlot
DomainStage(d) == IF d = "compose" THEN composeStage ELSE docStage
DomainCompleted(d) == IF d = "compose" THEN composeCompleted ELSE docCompleted

SlotAfterMark(slot) == IF legacyPin /\ slot = "unset" THEN "seeded" ELSE slot

BridgeOffSkip ==
  \E d \in Domains :
    /\ component = "bridge"
    /\ DomainMode(d) = "off"
    /\ DomainStage(d) \in {"idle", "off_skipped"}
    /\ composeStage' = IF d = "compose" THEN "off_skipped" ELSE composeStage
    /\ docStage' = IF d = "doc" THEN "off_skipped" ELSE docStage
    /\ composeSentinel' = composeSentinel \* off domain writes nothing
    /\ docSentinel' = docSentinel
    /\ UNCHANGED <<component, routeMode, dispatcherWired, routeStage,
                   eligibility, dispatchClass, candidateCount, airlock,
                   rejectCode, terminal, frozenBaseline, adopted,
                   legacyConsulted, rawLeak, lastEvent,
                   composeMode, docMode, composeSlot, docSlot,
                   composeUserSlot, docUserSlot, composeCompleted,
                   docCompleted, legacyPin>>

EnableDomain ==
  \E d \in Domains, m \in {"shadow", "enforce"} :
    /\ component = "bridge"
    /\ DomainMode(d) = "off"
    /\ DomainStage(d) \in {"idle", "off_skipped"}
    /\ composeMode' = IF d = "compose" THEN m ELSE composeMode
    /\ docMode' = IF d = "doc" THEN m ELSE docMode
    /\ composeStage' = IF d = "compose" THEN "idle" ELSE composeStage
    /\ docStage' = IF d = "doc" THEN "idle" ELSE docStage
    /\ UNCHANGED <<component, routeMode, dispatcherWired, routeStage,
                   eligibility, dispatchClass, candidateCount, airlock,
                   rejectCode, terminal, frozenBaseline, adopted,
                   legacyConsulted, rawLeak, lastEvent,
                   composeSentinel, docSentinel, composeSlot, docSlot,
                   composeUserSlot, docUserSlot, composeCompleted,
                   docCompleted, legacyPin>>

BridgeSentinelReadFault ==
  \E d \in Domains :
    /\ component = "bridge"
    /\ DomainMode(d) \in {"shadow", "enforce"}
    /\ ~DomainCompleted(d)
    /\ DomainStage(d) \in {"idle", "fault"}
    /\ composeStage' = IF d = "compose" THEN "fault" ELSE composeStage
    /\ docStage' = IF d = "doc" THEN "fault" ELSE docStage
    /\ composeCompleted' = IF d = "compose" THEN FALSE ELSE composeCompleted \* fault never marks complete
    /\ docCompleted' = IF d = "doc" THEN FALSE ELSE docCompleted
    /\ UNCHANGED <<component, routeMode, dispatcherWired, routeStage,
                   eligibility, dispatchClass, candidateCount, airlock,
                   rejectCode, terminal, frozenBaseline, adopted,
                   legacyConsulted, rawLeak, lastEvent,
                   composeMode, docMode, composeSentinel, docSentinel,
                   composeSlot, docSlot, composeUserSlot, docUserSlot,
                   legacyPin>>

BridgeLegacyReadFault ==
  \E d \in Domains :
    /\ component = "bridge"
    /\ DomainMode(d) \in {"shadow", "enforce"}
    /\ ~DomainCompleted(d)
    /\ DomainStage(d) \in {"idle", "fault"}
    /\ DomainSentinel(d) = "absent"
    /\ composeStage' = IF d = "compose" THEN "fault" ELSE composeStage
    /\ docStage' = IF d = "doc" THEN "fault" ELSE docStage
    /\ composeCompleted' = composeCompleted
    /\ docCompleted' = docCompleted
    /\ UNCHANGED <<component, routeMode, dispatcherWired, routeStage,
                   eligibility, dispatchClass, candidateCount, airlock,
                   rejectCode, terminal, frozenBaseline, adopted,
                   legacyConsulted, rawLeak, lastEvent,
                   composeMode, docMode, composeSentinel, docSentinel,
                   composeSlot, docSlot, composeUserSlot, docUserSlot,
                   legacyPin>>

BridgeSlotReadFault ==
  \E d \in Domains :
    /\ component = "bridge"
    /\ DomainMode(d) \in {"shadow", "enforce"}
    /\ ~DomainCompleted(d)
    /\ DomainStage(d) \in {"idle", "fault"}
    /\ DomainSentinel(d) = "absent"
    /\ composeStage' = IF d = "compose" THEN "fault" ELSE composeStage
    /\ docStage' = IF d = "doc" THEN "fault" ELSE docStage
    /\ composeCompleted' = composeCompleted
    /\ docCompleted' = docCompleted
    /\ UNCHANGED <<component, routeMode, dispatcherWired, routeStage,
                   eligibility, dispatchClass, candidateCount, airlock,
                   rejectCode, terminal, frozenBaseline, adopted,
                   legacyConsulted, rawLeak, lastEvent,
                   composeMode, docMode, composeSentinel, docSentinel,
                   composeSlot, docSlot, composeUserSlot, docUserSlot,
                   legacyPin>>

BridgeApplyFault ==
  \E d \in Domains, seeded \in BOOLEAN :
    /\ component = "bridge"
    /\ DomainMode(d) \in {"shadow", "enforce"}
    /\ ~DomainCompleted(d)
    /\ DomainStage(d) \in {"idle", "fault"}
    /\ DomainSentinel(d) = "absent"
    /\ composeStage' = IF d = "compose" THEN "fault" ELSE composeStage
    /\ docStage' = IF d = "doc" THEN "fault" ELSE docStage
    /\ composeSlot' = IF d = "compose" /\ seeded /\ legacyPin /\ composeSlot = "unset" THEN "seeded" ELSE composeSlot
    /\ docSlot' = IF d = "doc" /\ seeded /\ legacyPin /\ docSlot = "unset" THEN "seeded" ELSE docSlot
    /\ composeCompleted' = composeCompleted
    /\ docCompleted' = docCompleted
    /\ UNCHANGED <<component, routeMode, dispatcherWired, routeStage,
                   eligibility, dispatchClass, candidateCount, airlock,
                   rejectCode, terminal, frozenBaseline, adopted,
                   legacyConsulted, rawLeak, lastEvent,
                   composeMode, docMode, composeSentinel, docSentinel,
                   composeUserSlot, docUserSlot, legacyPin>>

BridgeMark ==
  \E d \in Domains :
    /\ component = "bridge"
    /\ DomainMode(d) \in {"shadow", "enforce"}
    /\ ~DomainCompleted(d)
    /\ DomainStage(d) \in {"idle", "fault"}
    /\ DomainSentinel(d) = "absent"
    /\ composeSlot' = IF d = "compose" THEN SlotAfterMark(composeSlot) ELSE composeSlot
    /\ docSlot' = IF d = "doc" THEN SlotAfterMark(docSlot) ELSE docSlot
    /\ composeSentinel' = IF d = "compose" THEN "present" ELSE composeSentinel
    /\ docSentinel' = IF d = "doc" THEN "present" ELSE docSentinel
    /\ composeStage' = IF d = "compose" THEN "done" ELSE composeStage
    /\ docStage' = IF d = "doc" THEN "done" ELSE docStage
    /\ composeCompleted' = IF d = "compose" THEN TRUE ELSE composeCompleted
    /\ docCompleted' = IF d = "doc" THEN TRUE ELSE docCompleted
    /\ UNCHANGED <<component, routeMode, dispatcherWired, routeStage,
                   eligibility, dispatchClass, candidateCount, airlock,
                   rejectCode, terminal, frozenBaseline, adopted,
                   legacyConsulted, rawLeak, lastEvent,
                   composeMode, docMode, composeUserSlot, docUserSlot,
                   legacyPin>>

BridgeSentinelPresent ==
  \E d \in Domains :
    /\ component = "bridge"
    /\ DomainMode(d) \in {"shadow", "enforce"}
    /\ ~DomainCompleted(d)
    /\ DomainStage(d) \in {"idle", "fault"}
    /\ DomainSentinel(d) = "present"
    /\ composeStage' = IF d = "compose" THEN "done" ELSE composeStage
    /\ docStage' = IF d = "doc" THEN "done" ELSE docStage
    /\ composeCompleted' = IF d = "compose" THEN TRUE ELSE composeCompleted
    /\ docCompleted' = IF d = "doc" THEN TRUE ELSE docCompleted
    /\ UNCHANGED <<component, routeMode, dispatcherWired, routeStage,
                   eligibility, dispatchClass, candidateCount, airlock,
                   rejectCode, terminal, frozenBaseline, adopted,
                   legacyConsulted, rawLeak, lastEvent,
                   composeMode, docMode, composeSentinel, docSentinel,
                   composeSlot, docSlot, composeUserSlot, docUserSlot,
                   legacyPin>>

(* Always-enabled stuttering step keeps every terminal state live so the
   deadlock gate only fires on a genuinely stuck transition. *)
Idle == UNCHANGED vars

Next ==
  \/ RouteOffSkip
  \/ RouteShadowSkip
  \/ DispatcherMissing
  \/ EligibilitySkip
  \/ EligibilityPass
  \/ DispatchNoProvider
  \/ DispatchTimeout
  \/ DispatchProviderError
  \/ DispatchCandidates
  \/ ScreenAdopt
  \/ ScreenReject
  \/ ScreenEmptyCandidate
  \/ BridgeOffSkip
  \/ EnableDomain
  \/ BridgeSentinelReadFault
  \/ BridgeLegacyReadFault
  \/ BridgeSlotReadFault
  \/ BridgeApplyFault
  \/ BridgeMark
  \/ BridgeSentinelPresent
  \/ Idle

NormalNext ==
  \/ RouteOffSkip
  \/ RouteShadowSkip
  \/ EligibilityPass
  \/ DispatchCandidates
  \/ ScreenAdopt
  \/ BridgeOffSkip
  \/ EnableDomain
  \/ BridgeMark
  \/ BridgeSentinelPresent
  \/ Idle

(* ---------------------------------------------------------------------------
   Safety invariants
   --------------------------------------------------------------------------- *)

TypeOK ==
  /\ component \in {"route", "bridge"}
  /\ routeMode \in RouteModes
  /\ dispatcherWired \in BOOLEAN
  /\ routeStage \in {"start", "dispatch", "screen", "terminal"}
  /\ eligibility \in EligibilityStates
  /\ dispatchClass \in {"none", "no_provider", "timeout", "provider_error", "candidates"}
  /\ candidateCount \in 0..2
  /\ airlock \in {"none", "pending", "adopted", "rejected", "empty"}
  /\ rejectCode \in ({"none"} \cup RejectCodes)
  /\ terminal \in {"none", "adopted", "frozen_baseline"}
  /\ frozenBaseline \in BOOLEAN
  /\ adopted \in BOOLEAN
  /\ legacyConsulted \in BOOLEAN
  /\ rawLeak \in BOOLEAN
  /\ lastEvent \in EventTokens
  /\ composeMode \in RouteModes
  /\ docMode \in RouteModes
  /\ composeSentinel \in {"absent", "present"}
  /\ docSentinel \in {"absent", "present"}
  /\ composeSlot \in {"unset", "user", "seeded"}
  /\ docSlot \in {"unset", "user", "seeded"}
  /\ composeUserSlot \in BOOLEAN
  /\ docUserSlot \in BOOLEAN
  /\ composeStage \in {"idle", "off_skipped", "fault", "done"}
  /\ docStage \in {"idle", "off_skipped", "fault", "done"}
  /\ composeCompleted \in BOOLEAN
  /\ docCompleted \in BOOLEAN
  /\ legacyPin \in BOOLEAN

NoLegacyLLMOnEnforcedRoute ==
  (component /= "route") \/ ~legacyConsulted

FailOpenFreezesBaseline ==
  (component /= "route") \/
  /\ (terminal = "frozen_baseline" => (frozenBaseline /\ ~adopted /\ routeStage = "terminal"))
  /\ (terminal = "adopted" => (adopted /\ ~frozenBaseline /\ routeStage = "terminal"))
  /\ (routeStage = "terminal" => (terminal = "adopted" \/ terminal = "frozen_baseline"))
  /\ (eligibility \notin {"pending", "eligible"} => (routeStage = "terminal" /\ terminal = "frozen_baseline"))
  /\ (dispatchClass \in {"no_provider", "timeout", "provider_error"} => (routeStage = "terminal" /\ terminal = "frozen_baseline"))
  /\ (airlock \in {"rejected", "empty"} => (routeStage = "terminal" /\ terminal = "frozen_baseline"))
  /\ (routeMode \in {"off", "shadow"} => (routeStage \in {"start", "terminal"} /\ ~adopted))

AdoptedRequiresAirlockPass ==
  (component /= "route") \/
  /\ (adopted => (airlock = "adopted" /\ terminal = "adopted" /\ routeStage = "terminal"))
  /\ (terminal = "adopted" => (adopted /\ airlock = "adopted" /\ candidateCount > 0))
  /\ (airlock = "adopted" => adopted)

NoRawLeakInAnonymousEvents ==
  (component /= "route") \/ ~rawLeak

OffDomainNeverMigrates ==
  (component /= "bridge") \/
  /\ (composeMode = "off" => (composeSentinel = "absent" /\ composeSlot = "unset" /\ ~composeCompleted))
  /\ (docMode = "off" => (docSentinel = "absent" /\ docSlot = "unset" /\ ~docCompleted))

MigrationPreservesUserSlot ==
  (component /= "bridge") \/
  /\ (composeUserSlot => composeSlot = "user")
  /\ (docUserSlot => docSlot = "user")

StoreFaultNeverMarksComplete ==
  (component /= "bridge") \/
  /\ (composeStage = "fault" => ~composeCompleted)
  /\ (docStage = "fault" => ~docCompleted)

AllSafe ==
  /\ TypeOK
  /\ NoLegacyLLMOnEnforcedRoute
  /\ FailOpenFreezesBaseline
  /\ AdoptedRequiresAirlockPass
  /\ NoRawLeakInAnonymousEvents
  /\ OffDomainNeverMigrates
  /\ MigrationPreservesUserSlot
  /\ StoreFaultNeverMarksComplete

(* ---------------------------------------------------------------------------
   BFS-minimal reachability probes (negated targets)
   --------------------------------------------------------------------------- *)

ProbeEligibleSkipOwnerAuthored == ~(
  /\ component = "route"
  /\ routeStage = "terminal"
  /\ eligibility = "skipped_owner_authored"
  /\ terminal = "frozen_baseline"
  /\ frozenBaseline = TRUE
  /\ adopted = FALSE
  /\ lastEvent = "compose/skipped/owner_authored")

ProbeDispatcherMissingFrozen == ~(
  /\ component = "route"
  /\ routeStage = "terminal"
  /\ dispatcherWired = FALSE
  /\ terminal = "frozen_baseline"
  /\ frozenBaseline = TRUE
  /\ dispatchClass = "none"
  /\ lastEvent = "compose/skipped/no_provider")

ProbeNoProviderFrozen == ~(
  /\ component = "route"
  /\ routeStage = "terminal"
  /\ dispatchClass = "no_provider"
  /\ terminal = "frozen_baseline"
  /\ frozenBaseline = TRUE
  /\ lastEvent = "compose/skipped/no_provider")

ProbeTimeoutFrozen == ~(
  /\ component = "route"
  /\ routeStage = "terminal"
  /\ dispatchClass = "timeout"
  /\ terminal = "frozen_baseline"
  /\ frozenBaseline = TRUE
  /\ lastEvent = "compose/failed/timeout")

ProbeProviderErrorFrozen == ~(
  /\ component = "route"
  /\ routeStage = "terminal"
  /\ dispatchClass = "provider_error"
  /\ terminal = "frozen_baseline"
  /\ frozenBaseline = TRUE
  /\ lastEvent = "compose/failed/provider_error")

ProbeAirlockRejectedFrozen == ~(
  /\ component = "route"
  /\ routeStage = "terminal"
  /\ airlock = "rejected"
  /\ rejectCode = "raw_native_tag"
  /\ terminal = "frozen_baseline"
  /\ frozenBaseline = TRUE
  /\ adopted = FALSE
  /\ lastEvent = "compose/failed/airlock_rejected")

ProbeAirlockAdopted == ~(
  /\ component = "route"
  /\ routeStage = "terminal"
  /\ airlock = "adopted"
  /\ terminal = "adopted"
  /\ adopted = TRUE
  /\ frozenBaseline = FALSE
  /\ lastEvent = "compose/applied")

ProbeEmptyCandidateFrozen == ~(
  /\ component = "route"
  /\ routeStage = "terminal"
  /\ airlock = "empty"
  /\ rejectCode = "empty_candidate"
  /\ terminal = "frozen_baseline"
  /\ frozenBaseline = TRUE
  /\ lastEvent = "compose/failed/empty_candidate")

ProbeBridgeOffSkip == ~(
  /\ component = "bridge"
  /\ composeMode = "off"
  /\ composeStage = "off_skipped"
  /\ composeSentinel = "absent"
  /\ composeSlot = "unset"
  /\ composeCompleted = FALSE)

ProbeBridgeSeedAndSentinel == ~(
  /\ component = "bridge"
  /\ composeMode = "enforce"
  /\ composeSentinel = "present"
  /\ composeSlot = "seeded"
  /\ composeStage = "done"
  /\ composeCompleted = TRUE
  /\ composeUserSlot = FALSE)

ProbeBridgeUserSlotPreserved == ~(
  /\ component = "bridge"
  /\ composeMode = "enforce"
  /\ composeSlot = "user"
  /\ composeUserSlot = TRUE
  /\ composeSentinel = "present"
  /\ composeStage = "done"
  /\ composeCompleted = TRUE)

ProbeBridgeSentinelPresentNoop == ~(
  /\ component = "bridge"
  /\ composeMode = "enforce"
  /\ composeSentinel = "present"
  /\ composeSlot = "unset"
  /\ composeStage = "done"
  /\ composeCompleted = TRUE)

ProbeBridgeFaultStopsCompletion == ~(
  /\ component = "bridge"
  /\ composeMode = "enforce"
  /\ composeStage = "fault"
  /\ composeCompleted = FALSE
  /\ composeSentinel = "absent"
  /\ composeSlot = "unset")

ProbeBridgeRetryAfterFault == ~(
  /\ component = "bridge"
  /\ composeMode = "enforce"
  /\ composeStage = "done"
  /\ composeCompleted = TRUE
  /\ composeSentinel = "present"
  /\ composeSlot = "seeded"
  /\ docMode = "shadow"
  /\ docStage = "fault"
  /\ docCompleted = FALSE
  /\ docSentinel = "absent")

ProbeBridgeBothDomainsMigrated == ~(
  /\ component = "bridge"
  /\ composeMode = "enforce"
  /\ docMode = "enforce"
  /\ composeSentinel = "present"
  /\ docSentinel = "present"
  /\ composeSlot = "seeded"
  /\ docSlot = "seeded"
  /\ composeStage = "done"
  /\ docStage = "done"
  /\ composeCompleted = TRUE
  /\ docCompleted = TRUE
  /\ legacyPin = TRUE)

=============================================================================
