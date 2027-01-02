package inboxlink

// StalePRMode says what Host.StalePR may do with the observation it checks. The zero value only reads.
type StalePRMode struct{ mode uint8 }

// StalePRModeRead only checks whether the PR observation is stale.
func StalePRModeRead() StalePRMode { return StalePRMode{} }

// StalePRModeDeployment first hands the skip to the deployment wait the task is parked on, then checks staleness.
func StalePRModeDeployment() StalePRMode { return StalePRMode{mode: 1} }

// WakeKind says which supervision queue entry Host.QueueWake makes. The zero value is the supervising signal.
type WakeKind struct{ kind uint8 }

// WakeSupervisor queues the signal itself, when supervision of the task allows it.
func WakeSupervisor() WakeKind { return WakeKind{} }

// WakeNeedsUser tells the supervisor of a task waiting for the user what reached its Agent, unless the PR is another
// task's.
func WakeNeedsUser() WakeKind { return WakeKind{kind: 1} }

// AuditKind says which conversation entry Host.AppendAudit writes. The zero value is a routed event.
type AuditKind struct{ kind uint8 }

// AuditRouted records where the event went.
func AuditRouted() AuditKind { return AuditKind{} }

// AuditVerifyDelivery asks once per id for an unconfirmed delivery to be verified.
func AuditVerifyDelivery() AuditKind { return AuditKind{kind: 1} }

// RemoveMode says why Host.RemoveTodo deletes a to-do made from an item. The zero value is the user's Undo.
type RemoveMode struct{ mode uint8 }

// RemoveUndone deletes the to-do the user undid.
func RemoveUndone() RemoveMode { return RemoveMode{} }

// RemoveUnkept deletes a personal to-do whose item was not filed, even after the request ended.
func RemoveUnkept() RemoveMode { return RemoveMode{mode: 1} }

// RelayPhase says how Host.RelayNotice treats the window in which a PR change is announced once. The zero value is a
// direct send.
type RelayPhase struct{ phase uint8 }

// RelayPhaseDirect sends outside the window: a retry of a notice must reach the supervisor under its first id.
func RelayPhaseDirect() RelayPhase { return RelayPhase{} }

// RelayPhasePeek sends nothing and only reports whether the window already holds the change.
func RelayPhasePeek() RelayPhase { return RelayPhase{phase: 1} }

// RelayPhaseAnnounce sends unless the window already holds the change, and records it there once accepted.
func RelayPhaseAnnounce() RelayPhase { return RelayPhase{phase: 2} }
