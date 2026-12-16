// Package triagepace decides when the Inbox asks the triage model (the inbox.triage purpose) about an item again, so
// it asks less often without delaying what is aimed at the owner (docs/assistant/inbox.md "AI triage", Triage pacing).
//
//   - An item the model already sorted waits a cooldown (inbox.triage_cooldown_minutes, 10 by default; 0 turns the
//     pacing off) from its last committed sort before new activity is sorted again. A direct message, an @ of the
//     owner, a line naming the owner or an alias (NFKC, case-folded) and a reply to or under the owner's own message
//     are sorted at once; they are looked for in every line since the last sort (Book keeps which lines it covered).
//     A group chat's FYI or noise by its own rules, with none of these and no @all, keeps the item's grade by rule.
//   - The recheck of open "Needs you" items for being handled elsewhere runs every inbox.recheck_minutes (60 by
//     default), and asks the model only when what came after concerns the owner (inboxcontext.SettleConcernsOwner).
//   - Failed asks back off exponentially with a cap: the rule-tiered retries, and (with some jitter) the new items held
//     back from admission and the external routing events, each stage of a route on its own run; success resets them.
//
// Book is the memory of all three, bounded and in memory only: a restarted hub asks once more and starts again. Now is
// the clock the Inbox reads for them, so a test can drive a whole Service (SetClock).
//
//persona:layer application
package triagepace
