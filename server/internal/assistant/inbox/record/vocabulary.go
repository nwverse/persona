package record

// Inbox item vocabulary that the wire and the apps put in words. These values were historically redeclared by the
// assistant root; keeping them with the stored item removes that second declaration.

// TitleBy values: who wrote an item's title and summary.
const (
	TitleByModel = "model" // the grouping model
	TitleByRules = "rules" // the connector's fallback grouping
)

// Now keys (InboxItem.Now). The apps put each in words; "" (an older hub) leaves them on their own state words.
const (
	NowConfirmReply   = "confirm_reply"   // a reply suggestion waits for the user
	NowConfirmAgent   = "confirm_agent"   // an Agent suggestion waits for the user to start it
	NowConfirmHandoff = "confirm_handoff" // a handoff suggestion waits for the user to hand off to an existing conversation
	NowConfirmTodo    = "confirm_todo"    // a to-do suggestion waits for the user to add it
	NowDecide         = "decide"          // a suggestion handed back: the user decides
	NowQueued         = "queued"          // queued for the AI
	NowLooking        = "looking"         // the AI is looking
	NowAgentWorking   = "agent_working"   // an Agent it started is working
	NowWaiting        = "waiting"         // waiting on the other side (Follow says on whom, when to look again, the next step)
	NowFollowUpAsk    = "follow_up_ask"   // looked at again three times with nothing new: back to the user
	NowCheckDue       = "check_due"       // the time to look again came while the AI twin was off: back to the user
	NowFailed         = "failed"          // the AI could not finish (Handling.Error says why)
	NowNeedsYou       = "needs_you"       // needs the user, nothing prepared
	NowFYI            = "fyi"             // worth knowing

	NowDoneReplied   = "done_replied"   // done: the user replied
	NowDoneManager   = "done_manager"   // done: the AI looked, nothing to do
	NowDoneUser      = "done_user"      // done: the user marked it done
	NowDoneRead      = "done_read"      // done: read elsewhere
	NowDoneDismissed = "done_dismissed" // done: the user dismissed it
)

// Item statuses (InboxItem.Status, listed for open items only).
const (
	StatusAction  = "action"  // "Needs you"
	StatusWorking = "working" // "In progress"
	StatusFYI     = "fyi"     // "FYI"
)

// DoneByMuted is a done chain entry's By value for filing by a mute. It is not a done_by value: muted items keep
// done_by "read".
const DoneByMuted = "muted"

// LinkItem is a chain entry link type for a to-do the row was turned into.
const LinkItem = "item"

// Chain entry bounds for the messages a received entry carries and the characters of one preview.
const (
	ChainMessagesMax = 10
	ChainMessageText = 200
)
