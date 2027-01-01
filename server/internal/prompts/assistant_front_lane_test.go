package prompts

import "testing"

func TestGoldenFrontLane(t *testing.T) {
	assistantGolden(t, "front_lane_route", RenderFrontLaneRoute())
	assistantGolden(t, "front_lane_input", RenderFrontLaneInput(FrontLaneInput{Message: "How far is the website?", Doing: "Sorting the inbox",
		Leads:   []RouteLeader{{ID: "lead-1", Title: "Website", Project: "site"}, {ID: "lead-2", Title: "Travel"}},
		Earlier: []FrontLaneAnswered{{Said: "Which one?", Answer: "The blue one."}, {Said: "Move it up", Lead: "lead-1"}}}))
	assistantGolden(t, "front_lane_input.bare", RenderFrontLaneInput(FrontLaneInput{Message: "Hello"}))
	assistantGolden(t, "front_lane_answer", RenderFrontLaneAnswer())
	assistantGolden(t, "front_lane_question", RenderFrontLaneQuestion(FrontLaneQuestion{Now: "Fri 2027-01-01 09:00 UTC", Doing: "Sorting the inbox",
		Leads: []RouteLeader{{ID: "lead-1", Title: "Website", Project: "site"}}, Todos: "- Blue button: in review", Followups: "- 10:00 weekly summary",
		Searched: true, Notes: "- The button is blue.", Earlier: []FrontLaneAnswered{{Said: "Which one?", Answer: "The blue one."}}, Message: "How far is it?"}))
	assistantGolden(t, "front_lane_question.bare", RenderFrontLaneQuestion(FrontLaneQuestion{Message: "Hello"}))
	assistantGolden(t, "front_lane_told", RenderFrontLaneTold([]FrontLaneAnswered{{Said: "Which one?", Answer: "The blue one."}, {Said: "Move it up", Lead: "Website"}}))
	assistantGolden(t, "front_lane_lead", RenderFrontLaneLead())
}
