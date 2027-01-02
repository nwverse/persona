package db

import "time"

// Who took an owner's message, in FrontLaneClaim.Claim.
const (
	FrontLaneMain  = "main"  // the main conversation's queue
	FrontLaneFront = "front" // answered beside it
)

// FrontLaneClaim is who took one of the owner's messages to a conversation (#52083). Said and Answer are an answered
// message's alone.
type FrontLaneClaim struct {
	Conversation string
	ClientMsgID  string
	Claim        string
	Said         string
	Answer       string
	At           time.Time
}
