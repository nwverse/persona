package prompts

import "testing"

func TestGoldenFrontLane(t *testing.T) {
	assistantGolden(t, "front_lane_route", RenderFrontLaneRoute())
	assistantGolden(t, "front_lane_input", RenderFrontLaneInput(FrontLaneInput{Message: "How far is the website?", Doing: "Sorting the inbox",
		Leads: []RouteLeader{{ID: "lead-1", Title: "Website", Project: "site"}, {ID: "lead-2", Title: "Travel"}}}))
	assistantGolden(t, "front_lane_input.bare", RenderFrontLaneInput(FrontLaneInput{Message: "Hello"}))
}
