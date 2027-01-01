package prompts

// FrontLaneInput is what the front lane's model reads (#52083): the owner's message, what the main conversation is
// doing, the leads the message may go to, and what was answered or handed to a lead just before (Lead is then its id).
type FrontLaneInput struct {
	Message string
	Doing   string
	Leads   []RouteLeader
	Earlier []FrontLaneAnswered
}

// RenderFrontLaneRoute is the system prompt that decides who takes an owner's message while the main conversation
// works (assistant/front_lane_route). It never changes between calls, so a provider can cache it.
func RenderFrontLaneRoute() string { return render("assistant/front_lane_route", nil) }

// RenderFrontLaneInput is the message it decides about.
func RenderFrontLaneInput(in FrontLaneInput) string { return render("assistant/front_lane_input", in) }

// FrontLaneAnswered is a message the front lane answered, or handed to the lead called Lead.
type FrontLaneAnswered struct{ Said, Answer, Lead string }

// FrontLaneQuestion is what the front lane answers from.
type FrontLaneQuestion struct {
	Now, Doing       string
	Leads            []RouteLeader
	Todos, Followups string
	Searched         bool // the notes were searched, and Notes is what was found
	Notes            string
	Earlier          []FrontLaneAnswered
	Message          string
}

// RenderFrontLaneAnswer is the system prompt that answers an owner's message beside the main conversation
// (assistant/front_lane_answer). It never changes between calls.
func RenderFrontLaneAnswer() string { return render("assistant/front_lane_answer", nil) }

// RenderFrontLaneQuestion is the message it answers, and the material.
func RenderFrontLaneQuestion(in FrontLaneQuestion) string {
	return render("assistant/front_lane_question", in)
}

// RenderFrontLaneLead tells a lead why an owner's message, quoted above it, came straight to it.
func RenderFrontLaneLead() string { return render("assistant/front_lane_lead", nil) }

// RenderFrontLaneTold tells the main conversation what was answered for it or handed to a lead, in front of the owner's next message.
func RenderFrontLaneTold(answered []FrontLaneAnswered) string {
	return render("assistant/front_lane_told", answered)
}
