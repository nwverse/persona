package db

import "time"

// Who took an owner's message, in FrontLaneClaim.Claim.
const (
	FrontLaneMain  = "main"  // the main conversation's queue
	FrontLaneFront = "front" // answered beside it
	FrontLaneLead  = "lead"  // handed to the direction lead in Lead
	FrontLaneSteer = "steer" // the main conversation's, in the turn that runs
)

// FrontLaneClaim is who took one of the owner's messages to a conversation (#52083). Said is kept of a message that the
// conversation itself did not get, Answer of an answered one. ToldBy is the message that told the conversation of it, or
// that it got in place of one a lead gave back.
type FrontLaneClaim struct {
	Conversation string
	ClientMsgID  string
	Claim        string
	Said         string
	Answer       string
	Lead         string
	ToldBy       string
	At           time.Time
}
