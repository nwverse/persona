package frontlane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/wireids"
)

// How long the front lane may keep a message. A late decision or answer is none, and the message goes on.
const (
	decideWithin = 2 * time.Second
	answerWithin = 6 * time.Second
)

// steersFor is how long after its decision a correction goes into the running turn. A later try is an ordinary message:
// the turn it was about may be over.
const steersFor = time.Minute

// What decided, beside those of Route.
const (
	byFull     = "full"      // too many messages were being decided about
	byNoAnswer = "no_answer" // it could not answer what it was to answer
	byGroup    = "group"     // it belongs to the message it was sent right after
)

// The latest messages a new one may refer to.
const (
	earlierMost = 4
	earlierFor  = time.Hour
)

// What a manager that starts looks at: claims this old, and this many.
const (
	recoverFor  = 24 * time.Hour
	recoverMost = 20
)

// Store keeps who took each message.
type Store interface {
	FrontLaneClaims(ctx context.Context, conversation, id string) ([]db.FrontLaneClaim, error)
	ClaimFrontLane(ctx context.Context, parts ...db.FrontLaneClaim) ([]db.FrontLaneClaim, error)
	ReturnFrontLane(ctx context.Context, conversation, id string, part int, by string) (bool, error)
	FrontLaneTaken(ctx context.Context, conversation string, since time.Time, most int) ([]db.FrontLaneClaim, error)
	TellFrontLane(ctx context.Context, conversation, by string) ([]db.FrontLaneClaim, error)
	FrontLaneNotTold(ctx context.Context, conversation, by string) error
}

// Lane takes the owner's messages to the main conversation that can be answered while it works, or that belong to a
// direction lead (#52083), and sends a correction into the running turn. Every message gets one claim, or one for each of
// two requests in it, written before anything acts on it: whoever holds the claim is
// the only one that acts. Everything else, and any doubt, is the conversation's, and goes the way it always did.
type Lane struct {
	line    *Line
	store   Store
	router  modapi.OwnerMessageRouter // the loaded module that decides and answers, nil without one
	leads   Leads
	state   func() (string, bool)
	message func(ctx context.Context, text string) modapi.OwnerMessage
	show    func(ctx context.Context, id string, a assistantwire.FrontLaneAnswer) error
	decided func(state, outcome, by string, took time.Duration)
}

// New is the lane of one conversation. state is what the conversation is doing and whether that is work, message the
// owner's message as router is given it, show puts an answer or a receipt into the conversation's feed, once for each
// id, and decided counts a decision.
func New(line *Line, store Store, router modapi.OwnerMessageRouter, leads Leads, state func() (string, bool),
	message func(ctx context.Context, text string) modapi.OwnerMessage,
	show func(ctx context.Context, id string, a assistantwire.FrontLaneAnswer) error,
	decided func(state, outcome, by string, took time.Duration)) Lane {
	return Lane{line: line, store: store, router: router, leads: leads, state: state, message: message, show: show, decided: decided}
}

// interjects is the send parameter of a message that is read in the running turn (session.send).
const interjects = "interject_background"

// Take decides who has the owner's message p and says whether somebody beside the conversation does. Then it must not be
// delivered. A correction is delivered into the running turn, as p.Params then says, and of a message with two requests
// only the conversation's own one. An error means that the sender tries again.
func (l Lane) Take(ctx context.Context, p assistantwire.SendParams) (bool, error) {
	l.line.recovered.Do(func() { _ = l.Recover(ctx, p.SessionID) }) // an answer it misses comes with a retry of its message
	back, _ := p.Params[assistantwire.FrontLaneBackParam].(string)
	backPart, _ := p.Params[assistantwire.FrontLaneBackPartParam].(float64)
	follows, _ := p.Params[assistantwire.FrontLaneFollowsParam].(string)
	for _, key := range []string{assistantwire.FrontLaneBackParam, assistantwire.FrontLaneBackPartParam, assistantwire.FrontLaneFollowsParam} {
		delete(p.Params, key)
	}
	id, text, plain := ownWords(p)
	before, leave := l.line.enter(p.SessionID)
	defer leave()
	if !plain {
		wait(ctx, before)
		return false, nil
	}
	parts, err := l.store.FrontLaneClaims(ctx, p.SessionID, id)
	if err != nil {
		return false, fmt.Errorf("front lane: %w", err)
	}
	claimed := len(parts) > 0
	if !claimed {
		if back == "" {
			if follows != "" {
				wait(ctx, before) // the message it belongs to has its claim then
			}
			parts = l.decide(ctx, p, text, follows, len(before))
		} else if returned, err := l.giveBack(ctx, p.SessionID, back, int(backPart), id); err != nil || !returned {
			return err == nil, err
		} else {
			parts = []db.FrontLaneClaim{{Claim: db.FrontLaneMain}}
		}
		at := time.Now().UTC()
		for i := range parts {
			parts[i].Conversation, parts[i].ClientMsgID, parts[i].Part, parts[i].At = p.SessionID, id, i, at
		}
		if parts, err = l.store.ClaimFrontLane(ctx, parts...); err != nil {
			return false, fmt.Errorf("front lane: %w", err)
		}
	}
	for _, c := range parts {
		if !conversations(c) {
			if err := l.settle(ctx, c, claimed); err != nil {
				return true, err
			}
		}
	}
	own := parts[0]
	if !conversations(own) {
		return true, nil
	}
	wait(ctx, before)
	if own.Claim == db.FrontLaneSteer && time.Since(own.At) < steersFor {
		p.Params[interjects] = true
	}
	if own.Said != "" {
		p.Params["text"] = own.Said
	}
	return own.ToldBy != "", nil // the conversation got its words as the message that took it back
}

// conversations reports whether c is the conversation's own.
func conversations(c db.FrontLaneClaim) bool {
	return c.Claim == db.FrontLaneMain || c.Claim == db.FrontLaneSteer
}

// errTakenBack refuses to send a message a second time. Its sender keeps the words, so nothing is lost when the first time
// failed and nobody heard.
var errTakenBack = i18n.Err("assistant-front_lane.taken_back")

// giveBack takes a part of message id from the lead it was handed to, for the conversation to get it as message by. false:
// the lead keeps it. An error when the conversation has it already, as another message.
func (l Lane) giveBack(ctx context.Context, conversation, id string, part int, by string) (bool, error) {
	parts, err := l.store.FrontLaneClaims(ctx, conversation, id)
	at := slices.IndexFunc(parts, func(c db.FrontLaneClaim) bool { return c.Part == part })
	if err != nil || at < 0 {
		return err == nil, err // no claim: it is long gone, and its words are a new message
	}
	c := parts[at]
	give := func() (bool, error) { return l.store.ReturnFrontLane(ctx, conversation, id, part, by) }
	if c.Claim != db.FrontLaneLead {
		if returned, err := give(); err != nil || returned {
			return returned, err
		}
		return false, errTakenBack
	}
	returned, err := l.leads.back(ctx, c, give)
	if err == nil && !returned {
		err = l.settle(ctx, c, true) // a manager that stopped in between may have left it with nobody
	}
	return returned, err
}

// settle does what claim c says: it shows the answer, or hands the message to the lead and shows that. Each happens once
// however often it is called. again: it may have been called for c before.
func (l Lane) settle(ctx context.Context, c db.FrontLaneClaim, again bool) error {
	ctx = context.WithoutCancel(ctx)
	shown := assistantwire.FrontLaneAnswer{ClientMsgID: wireids.ClientMsgID(c.ClientMsgID), Part: c.Part, Said: c.Said, Answer: c.Answer}
	if c.Claim != db.FrontLaneLead {
		return l.show(ctx, receiptPrefix+key(c), shown)
	}
	if err := l.leads.open(ctx, c); err != nil {
		return err
	}
	shown.Lead = l.leads.receipt(ctx, c)
	if err := l.show(ctx, receiptPrefix+key(c), shown); err != nil {
		return err
	}
	return l.leads.hand(ctx, c, again)
}

// key names message c in the hand-overs and the feed.
func key(c db.FrontLaneClaim) string {
	of := c.Conversation + "\x00" + c.ClientMsgID
	if c.Part > 0 {
		of += fmt.Sprintf("\x00%d", c.Part)
	}
	sum := sha256.Sum256([]byte(of))
	return hex.EncodeToString(sum[:12])
}

// decide is who takes text, before it is claimed: with the answer, the lead, or the conversation, and each of two requests
// by itself. follows is the message it was sent right after, "" for none.
func (l Lane) decide(ctx context.Context, p assistantwire.SendParams, text, follows string, deciding int) []db.FrontLaneClaim {
	toMain := []db.FrontLaneClaim{{Claim: db.FrontLaneMain}}
	state, works := l.state()
	if !p.FrontLane || l.router == nil || !works {
		return toMain
	}
	start, route := time.Now(), modapi.OwnerMessageRoute{Outcome: modapi.OwnerMessageMain, By: byFull}
	defer func() { l.decided(state, route.Counted(), route.By, time.Since(start)) }()
	if deciding >= parallel && follows == "" {
		return toMain
	}
	m := l.message(ctx, text)
	if !carries(text) {
		m.Leads = nil
	}
	routing, cancel := context.WithTimeout(ctx, decideWithin)
	defer cancel()
	m.Earlier = l.earlier(routing, p.SessionID, m.Leads, start)
	var grouped bool
	if route, grouped = l.group(routing, p.SessionID, follows, text, m.Leads); !grouped {
		route = l.router.RouteOwnerMessage(routing, m)
	}
	first, second, two := cut(m.Text, &route)
	for _, lead := range []modapi.OwnerMessageRoute{route, {Outcome: route.Then.Outcome, Lead: route.Then.Lead}} {
		if lead.Outcome == modapi.OwnerMessageLeadTo && !offers(m.Leads, string(lead.Lead)) {
			route = modapi.OwnerMessageRoute{Outcome: modapi.OwnerMessageMain, By: byInvalid}
			return toMain
		}
	}
	steers := p.Params["steer"] != false // or the owner asked for the queue
	if !two {
		c := l.claim(ctx, m, route.Outcome, route.Lead, steers)
		if route.Outcome == modapi.OwnerMessageAnswer && c.Claim == db.FrontLaneMain {
			route.By = byNoAnswer
		}
		if conversations(c) {
			c.Said = "" // it gets the message itself
		}
		return []db.FrontLaneClaim{c}
	}
	m.Text = first
	a := l.claim(ctx, m, route.Outcome, route.Lead, steers)
	m.Text = second
	b := l.claim(ctx, m, route.Then.Outcome, route.Then.Lead, steers)
	switch {
	case conversations(a) && conversations(b):
		return toMain // as one message, like any other
	case conversations(b):
		return []db.FrontLaneClaim{b, a}
	}
	return []db.FrontLaneClaim{a, b}
}

// cut is text as its two requests. false: it is one, or both have the same taker.
func cut(text string, route *modapi.OwnerMessageRoute) (first, second string, two bool) {
	then := route.Then
	if then.At > 0 && then.At < len(text) && (then.Outcome != route.Outcome || then.Lead != route.Lead) {
		first, second = strings.TrimSpace(text[:then.At]), strings.TrimSpace(text[then.At:])
	}
	if first == "" || second == "" {
		route.Then = modapi.OwnerMessageThen{}
		return "", "", false
	}
	return first, second, true
}

// claim is m's claim for an outcome: the conversation's when there is no answer.
func (l Lane) claim(ctx context.Context, m modapi.OwnerMessage, outcome string, lead wireids.ConversationID, steers bool) db.FrontLaneClaim {
	c := db.FrontLaneClaim{Claim: db.FrontLaneMain, Said: m.Text}
	switch outcome {
	case modapi.OwnerMessageLeadTo:
		c.Claim, c.Lead = db.FrontLaneLead, string(lead)
	case modapi.OwnerMessageAnswer:
		if c.Answer = l.answer(ctx, m); c.Answer != "" {
			c.Claim = db.FrontLaneFront
		}
	case modapi.OwnerMessageSteer:
		if steers {
			c.Claim = db.FrontLaneSteer
		}
	}
	return c
}

// group is where the message text goes because it was sent right after message follows: one thought in several messages is
// not split between those who take them. false: it is decided about by itself, as after an answer, which takes no more
// messages, after one that was split, or when it names its lead.
func (l Lane) group(ctx context.Context, conversation, follows, text string, leads []modapi.OwnerMessageLead) (modapi.OwnerMessageRoute, bool) {
	if follows == "" || named(text, leads) != "" {
		return modapi.OwnerMessageRoute{}, false
	}
	parts, err := l.store.FrontLaneClaims(ctx, conversation, follows)
	with := modapi.OwnerMessageRoute{Outcome: modapi.OwnerMessageMain, By: byGroup}
	if err != nil || len(parts) == 0 {
		return with, true // what no claim was written for is the conversation's
	}
	c := parts[0]
	switch {
	case c.Claim == db.FrontLaneFront || len(parts) > 1:
		return modapi.OwnerMessageRoute{}, false
	case c.Claim == db.FrontLaneSteer:
		with.Outcome = modapi.OwnerMessageSteer
	case c.Claim == db.FrontLaneLead && offers(leads, c.Lead):
		with.Outcome, with.Lead = modapi.OwnerMessageLeadTo, wireids.ConversationID(c.Lead)
	}
	return with, true
}

func offers(leads []modapi.OwnerMessageLead, id string) bool {
	return slices.ContainsFunc(leads, func(l modapi.OwnerMessageLead) bool { return string(l.ID) == id })
}

// earlier is what was answered, or handed to one of leads, in the hour before at. Without it a message is decided about by
// itself.
func (l Lane) earlier(ctx context.Context, conversation string, leads []modapi.OwnerMessageLead, at time.Time) (out []modapi.OwnerMessageAnswered) {
	taken, _ := l.store.FrontLaneTaken(ctx, conversation, at.Add(-earlierFor), earlierMost)
	for _, c := range taken {
		if c.Answer != "" || offers(leads, c.Lead) {
			out = append(out, modapi.OwnerMessageAnswered{Said: c.Said, Answer: c.Answer, Lead: wireids.ConversationID(c.Lead)})
		}
	}
	return out
}

// answer is the answer to m. "" is none.
func (l Lane) answer(ctx context.Context, m modapi.OwnerMessage) string {
	ctx, done := context.WithTimeout(ctx, answerWithin)
	defer done()
	return strings.TrimSpace(l.router.AnswerOwnerMessage(ctx, m))
}

// Recover settles the claims of the last day that a manager which stopped in between may have left.
func (l Lane) Recover(ctx context.Context, conversation string) error {
	taken, err := l.store.FrontLaneTaken(ctx, conversation, time.Now().Add(-recoverFor), recoverMost)
	for _, c := range taken {
		if err == nil {
			err = l.settle(ctx, c, true)
		}
	}
	return err
}

// Tell puts what was answered or handed to a lead since the last time in front of the owner's message in params, which
// goes to the conversation. A retry of it is told the same again. title names a lead.
func Tell(ctx context.Context, st Store, title func(ctx context.Context, lead string) string, conversation string, params map[string]any) error {
	id, _ := params["client_msg_id"].(string)
	text, _ := params["text"].(string)
	if id == "" || strings.HasPrefix(strings.TrimSpace(text), "/") {
		return nil
	}
	told, err := st.TellFrontLane(ctx, conversation, id)
	if err != nil || len(told) == 0 {
		return err
	}
	var answered []prompts.FrontLaneAnswered
	for _, c := range told {
		said := prompts.FrontLaneAnswered{Said: c.Said, Answer: c.Answer}
		if c.Claim == db.FrontLaneLead {
			said.Lead = title(ctx, c.Lead)
		}
		answered = append(answered, said)
	}
	params["text"] = strings.TrimSpace(strings.TrimSpace(prompts.RenderFrontLaneTold(answered)) + "\n" + text)
	return nil
}

// ownWords are the id and the text of a message that is only words the owner typed for Persona to take as it sees fit.
// Anything that says where it goes or what it belongs to is not: a picture, a command, an edit, a reply to a card, a
// message sent at once, a shared page, or another person's message.
func ownWords(p assistantwire.SendParams) (id, text string, ok bool) {
	id, _ = p.Params["client_msg_id"].(string)
	text, _ = p.Params["text"].(string)
	text = strings.TrimSpace(text)
	if id == "" || text == "" || strings.HasPrefix(text, "/") || !p.Human || p.ReplyInput || p.VerbatimText || p.ShareTurnToken != "" ||
		strings.HasPrefix(id, "voice-") {
		return "", "", false
	}
	for _, key := range []string{"images", "via", "approval_reply_to", "edit_group_id", "reuse_images_from_item_id", "steer", "apply_switch", "model", "launcher"} {
		switch v := p.Params[key].(type) {
		case nil:
		case string:
			if v != "" {
				return "", "", false
			}
		case bool:
			if v {
				return "", "", false
			}
		case []any:
			if len(v) > 0 {
				return "", "", false
			}
		default:
			return "", "", false
		}
	}
	return id, text, true
}
