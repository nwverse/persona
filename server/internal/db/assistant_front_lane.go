package db

import "time"

// Who took an owner's message, in FrontLaneClaim.Claim.
const (
	FrontLaneMain  = "main"  // the main conversation's queue
	FrontLaneFront = "front" // answered beside it
	FrontLaneLead  = "lead"  // handed to the direction lead in Lead
	FrontLaneSteer = "steer" // the main conversation's, in the turn that runs
)

// FrontLaneClaim is who took one of the owner's messages to a conversation, or one of the requests in it (#52083): Part
// counts those, and 0 is the conversation's own where it has one. Said is kept of what the conversation itself did not get,
// and of a message that was split. Answer is an answered one's. ToldBy is the message that told the conversation of it, or
// that it got in place of one a lead gave back.
type FrontLaneClaim struct {
	Conversation string
	ClientMsgID  string
	Part         int
	Claim        string
	Said         string
	Answer       string
	Lead         string
	ToldBy       string
	At           time.Time
}
