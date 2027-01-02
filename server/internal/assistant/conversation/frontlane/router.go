// Package frontlane decides who takes a message the owner sends while the main conversation works: an answer beside it, a
// direction lead, the running turn, or the main conversation itself (#52083). It knows nothing of typing, voice or
// delivery, so any way of talking to Persona can ask it. Every doubt, error and late answer is the main conversation's.
//
//persona:layer application
package frontlane

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/wireids"
)

// What decided, in OwnerMessageRoute.By.
const (
	byNamed   = "named"   // the message opens with one lead's name and a colon
	byModel   = "model"   // the model's answer
	byNoText  = "no_text" // pictures or files alone
	byTimeout = "timeout"
	byError   = "error"
	byInvalid = "invalid" // the model named an outcome or a lead that does not exist
)

// messageMost is how much of a message and of what Persona is doing the model reads, in characters.
const (
	messageMost = 2000
	doingMost   = 400
	earlierClip = 200
)

// answer is the model's (prompts assistant/front_lane_route).
type answer struct {
	Outcome string `json:"outcome"`
	Lead    string `json:"lead"`
	Then    struct {
		From    string `json:"from"` // the first words of a second request
		Outcome string `json:"outcome"`
		Lead    string `json:"lead"`
	} `json:"then"`
}

// Route decides about m.
func Route(ctx context.Context, m modapi.OwnerMessage) modapi.OwnerMessageRoute {
	toMain := func(by string) modapi.OwnerMessageRoute {
		return modapi.OwnerMessageRoute{Outcome: modapi.OwnerMessageMain, By: by}
	}
	text := strings.TrimSpace(m.Text)
	if text == "" {
		return toMain(byNoText)
	}
	if id := named(text, m.Leads); id != "" {
		return modapi.OwnerMessageRoute{Outcome: modapi.OwnerMessageLeadTo, Lead: id, By: byNamed}
	}
	in := prompts.FrontLaneInput{Message: clip(text, messageMost), Doing: clip(strings.TrimSpace(m.Doing), doingMost)}
	for _, l := range m.Leads {
		in.Leads = append(in.Leads, prompts.RouteLeader{ID: string(l.ID), Title: l.Title, Project: l.Project})
	}
	for _, e := range m.Earlier {
		in.Earlier = append(in.Earlier, prompts.FrontLaneAnswered{Said: clip(e.Said, earlierClip), Answer: clip(e.Answer, earlierClip), Lead: string(e.Lead)})
	}
	var a answer
	err := m.Ask(ctx, prompts.RenderFrontLaneRoute(), prompts.RenderFrontLaneInput(in), &a)
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		return toMain(byTimeout)
	case err != nil:
		return toMain(byError)
	}
	outcome, lead, ok := exists(a.Outcome, a.Lead, m.Leads)
	route := modapi.OwnerMessageRoute{Outcome: outcome, Lead: lead, By: byModel}
	if from := strings.TrimSpace(a.Then.From); from != "" && ok {
		route.Then.Outcome, route.Then.Lead, ok = exists(a.Then.Outcome, a.Then.Lead, m.Leads)
		// Words that come twice, or not at all, or open the message say nothing about where to cut it.
		if route.Then.At = strings.Index(m.Text, from); strings.Count(m.Text, from) != 1 || strings.TrimSpace(m.Text[:route.Then.At]) == "" {
			ok = false
		}
	}
	if !ok {
		return toMain(byInvalid)
	}
	return route
}

// exists checks an outcome and its lead as the model wrote them. Any other outcome than a lead's has none.
func exists(outcome, lead string, leads []modapi.OwnerMessageLead) (string, wireids.ConversationID, bool) {
	switch lead = strings.TrimSpace(lead); outcome {
	case modapi.OwnerMessageAnswer, modapi.OwnerMessageSteer, modapi.OwnerMessageMain:
		return outcome, "", true
	case modapi.OwnerMessageLeadTo:
		return outcome, wireids.ConversationID(lead), offers(leads, lead)
	}
	return "", "", false
}

// named is the lead the owner addressed by name, as in "Website: move the button": the one lead whose whole name comes
// before the first colon. "" when none or several are called that.
func named(text string, leads []modapi.OwnerMessageLead) (id wireids.ConversationID) {
	at := strings.IndexAny(text, ":：\n") // i18n-ignore: both colons an owner types
	if at <= 0 || text[at] == '\n' {
		return ""
	}
	if _, size := utf8.DecodeRuneInString(text[at:]); strings.TrimSpace(text[at+size:]) == "" {
		return ""
	}
	name := strings.TrimSpace(text[:at])
	for _, l := range leads {
		if strings.EqualFold(strings.TrimSpace(l.Title), name) {
			if id != "" {
				return ""
			}
			id = l.ID
		}
	}
	return id
}

func clip(s string, most int) string {
	if r := []rune(s); len(r) > most {
		return string(r[:most])
	}
	return s
}
