package supervisequeue

import (
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"time"
)

// The kinds of supervision signals.
const (
	// SigReview is the signal that the work looks finished and needs review.
	SigReview = "review"
	// SigUnjudged is the signal that the agents stopped but the judge could not say whether the work is finished.
	SigUnjudged          = "unjudged"
	SigAcceptanceRecheck = "acceptance_recheck"
	SigAdmissionWait     = "admission_wait" // a pinned task is still queued after consecutive resource refusals
	// SigAgentSendReplies: all targets of a conversation's non-handoff agent_send batch have settled.
	SigAgentSendReplies  = "agent_send_replies"
	SigAllStopped        = "all_stopped"        // every current participant stopped with nothing scheduled to resume it
	SigAsk               = "ask"                // its agent's card came to the supervisor before the user (ask_route.go)
	SigBlockersUnblocked = "blockers_unblocked" // the last persistent blocker on an open to-do cleared
	// SigCardlessWait: a pending_review task, or an owner wait held below Needs you, has stayed with no card the owner can
	// answer past the settle time.
	SigCardlessWait = "cardless_wait"
	// SigCheck: a recurring schedule linked to the task (schedule_todo.go) has news of it, the hub's and never its
	// Agent's (#11587). Report says which: its check saw no progress, could not save what it saw, or the owner
	// answered the decision it raised (checkDecided), which did not go to the Agent.
	SigCheck = "check"
	// SigCoveredByDone: the task another to-do covered by (#31238) reached a terminal state; the registering supervisor
	// gets one look-back reminder (todo_covered_by.go).
	SigCoveredByDone = "covered_by_done"
	SigDecide        = "decide"         // a task leader's worker needs a decision its leader cannot make: told the conversation above the leader (task_leader.go)
	SigDecisionReply = "decision_reply" // the owner wrote in a task's Agent chat; its pending decision needs confirmation
	SigDeliveryHold  = "delivery_hold"  // a supervised owner hold with no owner card: open the decision, park, or go on
	// SigDirectionIdle: a direction's round left nothing that will wake it and it has sat idle past
	// assistant.direction_idle_hours (leader_reports.go, #33595): one line in main, no push. Direction-level, no to-do.
	SigDirectionIdle = "direction_idle"
	SigDraftPR       = "draft_pr"  // an own linked PR is still draft, not waiting for upstream review
	SigEscalated     = "escalated" // its leader conversation judged it needs the user (supervise_leader.go): told the main one
	// SigEstimateDue: an explicit expect_minutes checkpoint reached 1x, or an automatic (learned / system_default)
	// estimate reached its bounded high-floor overrun checkpoint (briefClock, briefs.TaskBrief.EstimateCheckpointAt).
	SigEstimateDue       = "estimate_due"
	SigFailed            = "failed"             // its agent did not start
	SigForegroundStalled = "foreground_stalled" // alert from independent pane and transcript observations
	SigHandoffResult     = "handoff_result"
	SigIdle              = "idle" // its agents stopped, and the work is not finished
	// SigInbox: new Inbox messages from other people about the task.
	SigInbox       = "inbox"
	SigInterrupted = "interrupted" // the model service cut its turn off
	// SigLeaderStuck: a leader's task is stuck (leader_reports.go): the main conversation says so in one line, no push
	// (the owner's ruling after H1, #3609). Detail is the direction's name and where it is stuck.
	SigLeaderStuck           = "leader_stuck"
	SigLoopNoop              = "loop_noop"       // repeated no-change results from an Agent native schedule
	SigMergeTrainTurn        = "mergetrain_turn" // retired, decoded to discard previously queued promotions
	SigNeedsUserExternalInfo = "needs_user_external_info"
	SigNeedsYou              = "needs_you"   // an agent waits for an answer
	SigNoProgress            = "no_progress" // working, its session moves, but only waits and repeats: no real progress (supervise_progress.go)
	SigOrphaned              = "orphaned"    // nobody works on it: its agents are closed or offline and nothing brings one back (tasks_orphan.go)
	// SigOutageRecovery: coalesced per-task recovery digest emitted once a provider-wide outage recovers after holding
	// outage-caused interrupted and unjudged signals (supervise_outage.go, #13158).
	SigOutageRecovery = "outage_recovery"
	// SigOverdue: the task's brief passed its clock with no end (briefClock).
	SigOverdue     = "overdue"
	SigOwnerCannot = "owner_cannot_answer" // the owner answered a decision with one of ownerResponses
	// SigOwnerPresent wakes a supervisor when the user becomes present (an app connects online or the
	// user speaks in any conversation) while a task or supervisor conversation is waiting on an
	// owner-only action, so the supervisor can issue a fresh card on the spot.
	SigOwnerPresent = "owner_present"
	// SigOwnerWords tells a supervisor the owner's new words the triage attached to its task waiting on the owner (#29394).
	SigOwnerWords = "owner_words"
	SigPRConflict = "pr_conflict" // a followed open delivery PR of the task has merge conflicts at this head
	SigPREvent    = "pr_event"    // a PR CI failure, review, or discussion comment fell back from direct Agent routing
	// SigPRMerged: an unparked open supervised task's delivery PR merged with no other delivery PR open (pr_merge_wake.go, #13100).
	SigPRMerged = "pr_merged"
	// SigParentCloseout: an open parent to-do with no active Agent has all part_of children done (todo_parent_closeout.go, #13100).
	SigParentCloseout = "parent_closeout"
	SigParkContactDue = "park_contact_due"
	// SigParkDecided: a decision of the owner's was recorded on a task parked for them or for someone else, which
	// ended the parking (parkDecided).
	SigParkDecided     = "park_decided"
	SigParkPRReviewDue = "park_pr_review_due"
	// SigParkedDue: a parked task's time came (parkedDueSignal).
	SigParkedDue     = "parked_due"
	SigParkedSummary = "parked_summary"
	SigRecheck       = "recheck"   // a decision waited over a day: confirm its facts and re-issue it, or close it
	SigRecovered     = "recovered" // a node reconnected after an outage or reboot and left affected work unresumable (node_recovery.go, #14781)
	SigReport        = "report"    // its agent reported to the supervisor (report_to_supervisor, agent_control.go)
	SigReviewNudge   = "review_nudge"
	// SigStaleTodo: an open to-do, including one never dispatched, has no Agent, current owner/review wait,
	// structured wake, reminder, prerequisite or queued start past the stale threshold. It is a supervisor review
	// request, not an automatic dispatch or closure (stale_todo.go, #25853).
	SigStaleTodo = "stale_todo"
	SigStalled   = "stalled" // working, but nothing moved for long
	SigStarted   = "started" // its agent started after the supervisor's retry (start_remedy.go)
	// SigStuck: the stuck watch found it stuck (did not start, stopped, or no progress for long) and wakes its own
	// supervisor; SigStuckEscalated tells main when the incident remains open past stuckEscalateAfter.
	SigStuck          = "stuck"
	SigStuckEscalated = "stuck_escalated"
	SigTimedOut       = "timed_out" // terminal agents stopped after unattended lack of progress
	// SigTodoReady: an open, unstarted dependent to-do has all of its after prerequisites satisfied (todo_after_ready.go, #12606).
	SigTodoReady           = "todo_ready"
	SigTopicFollowup       = "topic_followup"
	SigUndecidable         = "undecidable"    // a needs_user task with nothing the owner can answer: restate it, or close it
	SigWriteConflict       = "write_conflict" // two dispatched tasks declared overlapping write scopes
	UpReportProgress       = "progress"
	UpReportQuestion       = "question"
	UpReportBlocked        = "blocked"
	UpReportDone           = "done"
	CheckDecidedReport     = "decided"
	CheckErrorReport       = "error" // the check, or what it follows, failed
	CheckNoProgressReport  = "no_progress"
	InboxForwardFailure    = "todo_forward_failed"
	ExternalPRReviewPrefix = "external-pr@"
	SupervisionInfo        = "info"
	SupervisionTriage      = "triage"
	WakeRefusalSuffix      = "#wake-refused"
)

type StuckWakeDelivery = stuckWakeDeliveryRecord

type stuckWakeDeliveryRecord struct {
	Phase           WakePhase `json:"phase"`
	QueueAgeSeconds int64     `json:"queue_age_seconds"`
	Blocker         string    `json:"blocker"`
}

type ConcernClosedChildren = concernClosedChildrenRecord

type concernClosedChildrenRecord struct {
	Key      string                        `json:"key"`
	Children []prompts.ParentCloseoutChild `json:"children"`
}

// MergeTrainTurnWake retains the serialized identity of a retired promotion in saved digests.
type MergeTrainTurnWake = mergeTrainTurnWakeRecord

type mergeTrainTurnWakeRecord struct {
	RepoKey       string    `json:"repo_key"`
	PreviousPRURL string    `json:"previous_pr_url"`
	PreviousState string    `json:"previous_state"`
	QueuedAt      time.Time `json:"queued_at,omitzero"`
}

type WriteConflictWake = writeConflictWakeRecord

type writeConflictWakeRecord struct {
	PeerTodo   string `json:"peer_todo"`
	PlanID     string `json:"plan_id"`
	PeerPlanID string `json:"peer_plan_id"`
}

func (w WriteConflictWake) Key() string { return w.PlanID + "|" + w.PeerPlanID }

// BreakerFallback is what a circuit-breaker fallback note says (prompts.BreakerNote): its kind and their facts.
type BreakerFallback = breakerFallbackRecord

type breakerFallbackRecord struct {
	Kind   string `json:"kind"`             // prompts.BreakerAuth or prompts.BreakerAllStopped
	Tool   string `json:"tool,omitempty"`   // the denied tool (BreakerAuth)
	Rounds int    `json:"rounds,omitempty"` // no-progress rounds in a row (BreakerAllStopped)
	Reason string `json:"reason,omitempty"` // why the breaker tripped (BreakerAllStopped)
}

// Outage carries coalesced provider-outage hold metadata on a SigOutageRecovery signal.
type Outage = outageRecord

type outageRecord struct {
	Provider     string          `json:"provider,omitempty"`
	Source       string          `json:"source,omitempty"` // capacity | gateway | ai_pause
	Since        time.Time       `json:"since,omitzero"`
	Recovery     time.Time       `json:"recovery,omitzero"`
	Suppressed   int             `json:"suppressed,omitempty"`
	Interrupted  int             `json:"interrupted,omitempty"`
	Unjudged     int             `json:"unjudged,omitempty"`
	LatestKind   string          `json:"latest_kind,omitempty"`
	LatestAt     time.Time       `json:"latest_at,omitzero"`
	LatestDetail string          `json:"latest_detail,omitempty"`
	GateHeld     bool            `json:"gate_held,omitempty"`
	TurnKeys     []OutageTurnKey `json:"turn_keys,omitempty"`
}

// OutageTurnKey records one turn-ledger signal (Kind, Key) folded into a SigOutageRecovery hold so
// delivery or stale drop marks every folded turn signal told on the turn ledger.
type OutageTurnKey = outageTurnKeyRecord

type outageTurnKeyRecord struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
}

func (o *Outage) Clone() *Outage {
	if o == nil {
		return nil
	}
	cp := *o
	cp.TurnKeys = slices.Clone(o.TurnKeys)
	return &cp
}

func (o *Outage) HasTurnKey(kind, key string) bool {
	if o == nil || kind == "" || key == "" {
		return false
	}
	for _, tk := range o.TurnKeys {
		if tk.Kind == kind && tk.Key == key {
			return true
		}
	}
	return false
}

func (o *Outage) AddTurnKey(kind, key string) {
	if o == nil || kind == "" || key == "" || o.HasTurnKey(kind, key) {
		return
	}
	o.TurnKeys = append(o.TurnKeys, OutageTurnKey{Kind: kind, Key: key})
}

// Signal is one thing about one task the supervisor should know. Key names the stretch of state it is about:
// the same signal with the same key is told once.
type Signal = signalRecord

type signalRecord struct {
	BgJob           *bgjobwire.Wake    `json:"bg_job,omitempty"`
	RaisedBy        string             `json:"raised_by,omitempty"`
	SpaceSlug       string             `json:"space_slug,omitempty"`
	WakeDelivery    *StuckWakeDelivery `json:"wake_delivery,omitempty"`
	WorkerSet       string             `json:"worker_set,omitempty"` // accepted child generation of an orphaned leader
	Todo, Kind, Key string
	// DecisionAskedAt identifies the decision even when a newer signal inherits an older queue position.
	DecisionAskedAt time.Time `json:"decision_asked_at,omitzero"`
	// DecisionImageAskKey names persisted owner reply images in decision_images for supervisor delivery.
	DecisionImageAskKey string `json:"decision_image_ask_key,omitempty"`
	// Held marks a SigEscalated whose decision is still held for the briefing (can_wait, no phone
	// push and no card yet): the main digest renders the not-pushed variant (#33596). HeldTimeout
	// marks the 2h no-briefing fallback rather than a decision blocking the direction's only work.
	Held         bool   `json:"held,omitempty"`
	HeldTimeout  bool   `json:"held_timeout,omitempty"`
	TaskResultID string `json:"task_result_id,omitempty"`
	// Handoff is an idle-shaped report that an owner's decision or review rework did not reach the agent.
	// It is not a turn-end stop, so a native wakeup must not defer it.
	Handoff bool
	// ParkWake marks a SigReview that a park watch raised after its condition fired: a distinct external event
	// opened a new review round even when the worker's last answer is unchanged. Its round Key must participate
	// in the semantic fingerprint, or the previous round's identical-answer receipt swallows the wake (#26188).
	ParkWake bool `json:"park_wake,omitempty"`
	// P0 is an explicitly supplied top-priority marker from a structured source. It is never inferred from prose.
	// A P0 notice takes the immediate Decision path and releases its recipient's whole held digest.
	P0          bool `json:"p0,omitempty"`
	UserStopped bool `json:"user_stopped,omitempty"`
	// Previous unacknowledged stretches. A reservation alone cannot retire them.
	PendingPredecessors []string
	PRURL               string // the followed PR, revalidated before delivery
	// GenerationKey separates post-reopen PR wakes and reports following a bound leader member.
	GenerationKey string `json:"generation_key,omitempty"`
	// Closeout evidence is captured with the signal so retries render and acknowledge the same facts.
	MergedPRs      []string               `json:"merged_prs,omitzero"`
	ClosedChildren *ConcernClosedChildren `json:"closed_children,omitempty"`
	// CoveredByDone carries the covering task id/outcome for a SigCoveredByDone look-back wake (#31238).
	CoveredByDone  *db.CoveredByDoneSignal `json:"covered_by_done,omitempty"`
	PREventID      string                  `json:"pr_event_id,omitempty"` // names a review or comment, including during owner decisions
	Deliveries     []todoruntime.Key       `json:"todo_deliveries,omitempty"`
	Telling        todoruntime.Telling     `json:"telling,omitzero"` // what counts as told while its delivery stands
	BlockerPRs     []string                `json:"blocker_prs,omitempty"`
	MergeTrainTurn *MergeTrainTurnWake     `json:"merge_train_turn,omitempty"`
	WriteConflict  *WriteConflictWake      `json:"write_conflict,omitempty"`
	// Unreachable: this decision exists because its assigned task leader Agent or Assistant supervisor could not be
	// reached, not because the worker waits for the user. It stays a decision even when the worker is not needs_user.
	// Recipient distinguishes an unreachable Assistant supervisor from the existing task-leader-Agent escalation.
	Unreachable      bool
	At               time.Time
	Machine, Session string
	// Launcher is the actual launcher a failed start used. Recipient is the final conversation or task-leader
	// destination, and NotBefore holds a repeated failure until its persistent deduplication window expires.
	Launcher           string
	Recipient          string
	NotBefore          time.Time
	Remedying          bool
	InterruptAttempted bool `json:"interrupt_attempted,omitempty"`
	// Failed-start event or stop reservation, independent of queue position.
	Generation     time.Time `json:"generation,omitzero"`
	FailedClaim    string    `json:"-"`
	Detail, Ask    string
	RenderedDetail *string `json:"rendered_detail,omitempty"`
	// AgentSendIncomplete records whether any target settled without a reply.
	AgentSendIncomplete        bool                        `json:"agent_send_incomplete,omitempty"`
	AgentSendTargets           []agentwait.ReplyWakeTarget `json:"agent_send_targets,omitempty"`
	AgentSendReplyWake         agentwait.ReplyWakeMode     `json:"agent_send_reply_wake,omitzero"`
	AgentSendReplyWakeInterval time.Duration               `json:"agent_send_reply_wake_interval_ns,omitempty"`
	AgentSendTracked           bool                        `json:"-"` // created by this manager's live reply tracker
	// Unlinked identifies the unreadable panes. Candidate conversations are resolved only for the final recipient.
	Unlinked []UnlinkedPane `json:"unlinked,omitempty"`
	Minutes  int
	// A report's (SigReport): its kind (progress, question, blocked, done), evidence and the step it is on.
	DeliveryAssociationPR string // exact PR whose association failure is rechecked before delivery
	SourcePermission      proto.SourcePermission
	Report                string
	// LatestReportAt preserves the newest Agent report time when At keeps a merged report's place in the queue.
	LatestReportAt time.Time `json:"latest_report_at,omitzero"`
	Evidence       []string
	Step, Steps    int
	// Calls: the tool calls the hub saw in the stretch, and how many were waits or repeats (supervise_progress.go).
	Calls, Waits int
	// Orphan: why nobody works on it (SigOrphaned): orphanError, orphanClosed or orphanOffline.
	Orphan string
	// To is the conversation it goes to when that is not digestTo's to say: a card's rung (SigAsk), the main
	// conversation for a leader's escalated cards.
	To string
	// OriginOnly records that this signal reached its dispatcher through the no-main fallback. The queue preserves
	// that delivery provenance so restoring it after main returns cannot turn it into a legacy closeout grant.
	OriginOnly bool `json:",omitempty"`
	// Cards: the exact rendered cards in an ask delivery, or legacy ask_escalate receipts already handed to the owner.
	Cards []prompts.SuperviseAsk
	// Decision: the decision a recheck or an owner_cannot_answer signal is about, as it was asked (decision.go); for
	// owner_cannot_answer Detail is the owner's answer (decide_yourself, not_what_i_asked, explain_first).
	Decision *prompts.SuperviseDecision
	// Told: a check's decided signal whose answer is already in the task Agent's chat (decisionTold, checkDecided).
	Told bool
	// Inbox: the Inbox item an inbox signal names, and how many new messages it tells (supervise_inbox.go).
	Inbox *prompts.SuperviseInbox
	// Thread guards a linked-topic notification if the task is rebound while its digest waits.
	Thread *db.TodoThread
	// Optional routine batching keeps these in memory only, after routing and before delivery. They are never part of
	// a persisted relay payload: once admitted, the existing queue owns delivery.
	BatchTo                    string    `json:"-"`
	BatchUntil                 time.Time `json:"-"`
	StalledShell               string    `json:"-"`                // current stall identity, recomputed at final screening only
	Rewound                    time.Time `json:"rewound,omitzero"` // when it was told in a message a rewind took out: it is told once more, without the words (rewoundEntry)
	Untold                     bool      `json:"untold,omitzero"`  // it, or one it took the place of (over), is Rewound: no fingerprint says it was told
	DeliveredID, LeaderAttempt string    `json:"-"`
	LeaderReceipt              bool      `json:"-"`
	RetryEpoch                 time.Time `json:"-"`
	ReservedFrom               *Owner    `json:"-"`
	RetryBound                 bool      `json:"-"` // a worker routed through its task ledger, as opposed to an explicitly addressed session
	RetrySave                  time.Time `json:"-"` // checkpoint this stretch again before dispatch
	RetryHold                  Hold      `json:"-"` // a put-back's wait before it is taken again; the same Key raised again keeps it
	AskOnly                    bool      `json:"-"` // signalAgain asks whether raising it would add it to the outbox; it is not added
	QueuedCopy                 bool      `json:"-"` // read from the queue: marked as told when that took it, which its own check looks past
	// DigestUrgency is the in-memory fail-open urgency verdict for an optional digest Notice. Empty means not judged;
	// routine permits the window, immediate releases at once. It is deliberately not persisted or sent to briefings.
	DigestUrgency string `json:"-"`
	// Breaker: why the background supervisor's circuit breaker handed this signal once to the main conversation;
	// digestEntry puts it above the entry in the digest's language (breakerNote).
	Breaker *BreakerFallback `json:"breaker,omitempty"`
	// BreakerNote is that fact as finished text, as a signal queued by an older hub carries it: shown as it is.
	BreakerNote string `json:"breaker_note,omitempty"`
	// ExternalSource names the source of external information arriving during reviewNeedsUser (#13112).
	ExternalSource string `json:"external_source,omitempty"`
	// Outage carries coalesced provider-outage hold state for SigOutageRecovery (#13158).
	Outage *Outage `json:"outage,omitempty"`
	// JudgeDown: an unjudged stop because the judge itself failed (no model set up, or the service kept failing), not
	// because it read the turn and could not tell. It is a notice (relay.SignalClass): such stops are told together.
	JudgeDown  bool `json:"judge_down,omitempty"`
	Unfinished bool `json:"unfinished,omitempty"` // ordinary not_done judgment, never a decision or delivery failure
	// DriftCheck carries a sanitized, read-only stage drift advisory attached during model_led supervision
	// (supervise_drift.go), persisted on queued digests so rechecks render identically without extra model calls.
	// DriftCheckRound and DriftCheckReopenedAt bind the advisory to the exact supervision round/reopen generation.
	DriftCheck           string    `json:"drift_check,omitempty"`
	DriftCheckRound      int       `json:"drift_check_round,omitempty"`
	DriftCheckReopenedAt time.Time `json:"drift_check_reopened_at,omitzero"`
}

type signalWire Signal

func (g Signal) MarshalJSON() ([]byte, error) {
	return g.RetryHold.EncodePending(json.Marshal(signalWire(g)))
}

func (g *Signal) UnmarshalJSON(raw []byte) error {
	if err := json.Unmarshal(raw, (*signalWire)(g)); err != nil {
		return err
	}
	return g.RetryHold.RestorePending(raw)
}

// UnlinkedPane identifies the task link that produced the node's unavailable-history notice. Candidate
// conversations belong to the recipient's current inventory, never to this record.
type UnlinkedPane = unlinkedPaneRecord

type unlinkedPaneRecord struct {
	MachineID string    `json:"machine_id"`
	SessionID string    `json:"session_id"`
	LinkedAt  time.Time `json:"linked_at"`
}
