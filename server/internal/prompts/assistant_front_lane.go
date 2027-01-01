package prompts

// FrontLaneInput is what the front lane's model reads (#52083): the owner's message, what the main conversation is
// doing, and the leads the message may go to.
type FrontLaneInput struct {
	Message string
	Doing   string
	Leads   []RouteLeader
}

// RenderFrontLaneRoute is the system prompt that decides who takes an owner's message while the main conversation
// works (assistant/front_lane_route). It never changes between calls, so a provider can cache it.
func RenderFrontLaneRoute() string { return render("assistant/front_lane_route", nil) }

// RenderFrontLaneInput is the message it decides about.
func RenderFrontLaneInput(in FrontLaneInput) string { return render("assistant/front_lane_input", in) }
