package projection

// ReviewState is what task_get tells the model about reviewing an open supervised task before it calls task_review
// (#36515): the conversation that supervises it, whether the asking conversation may review it, and the accepted
// refusals already known. A refusal the model can see coming costs no failed call.
type ReviewState struct {
	Supervisor        string   `json:"supervisor"`
	Here              bool     `json:"here"`
	AcceptedBlockedBy []string `json:"accepted_blocked_by,omitempty"`
	Next              string   `json:"next,omitempty"`
}

// ReviewBlockedNewRound: the task's agent started a round of work that has not been judged yet, so accepted is refused.
const ReviewBlockedNewRound = "new_round_pending"

// ReviewStateOf builds the review hint for a task supervised by supervisor. here says the asking conversation may
// review it; newRound says an accepted review would be refused for the agent's unjudged new round.
func ReviewStateOf(supervisor string, here, newRound bool) *ReviewState {
	st := &ReviewState{Supervisor: supervisor, Here: here}
	switch {
	case !here:
		st.Next = "Only the supervising conversation reviews this task: send what you found there with conversation_send, or leave it."
	case newRound:
		st.Next = "accepted is refused until the agent's new round is judged; wait for the next supervision message."
	}
	if newRound {
		st.AcceptedBlockedBy = []string{ReviewBlockedNewRound}
	}
	return st
}
