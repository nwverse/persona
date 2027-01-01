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
	FrontLaneClaim(ctx context.Context, conversation, id string) (db.FrontLaneClaim, bool, error)
	ClaimFrontLane(ctx context.Context, c db.FrontLaneClaim) (db.FrontLaneClaim, error)
	ReturnFrontLane(ctx context.Context, conversation, id, by string) (bool, error)
	FrontLaneTaken(ctx context.Context, conversation string, since time.Time, most int) ([]db.FrontLaneClaim, error)
	TellFrontLane(ctx context.Context, conversation, by string) ([]db.FrontLaneClaim, error)
	FrontLaneNotTold(ctx context.Context, conversation, by string) error
}

// Lane takes the owner's messages to the main conversation that can be answered while it works, or that belong to a
// direction lead (#52083), and sends a correction into the running turn. Every message gets one claim, written before anything acts on it: whoever holds the claim is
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
// delivered. A correction is delivered into the running turn, as p.Params then says. An error means that the sender tries
// again.
func (l Lane) Take(ctx context.Context, p assistantwire.SendParams) (bool, error) {
	l.line.recovered.Do(func() { _ = l.Recover(ctx, p.SessionID) }) // an answer it misses comes with a retry of its message
	back, _ := p.Params[assistantwire.FrontLaneBackParam].(string)
	follows, _ := p.Params[assistantwire.FrontLaneFollowsParam].(string)
	delete(p.Params, assistantwire.FrontLaneBackParam)
	delete(p.Params, assistantwire.FrontLaneFollowsParam)
	id, text, plain := ownWords(p)
	before, leave := l.line.enter(p.SessionID)
	defer leave()
	if !plain {
		wait(ctx, before)
		return false, nil
	}
	c, claimed, err := l.store.FrontLaneClaim(ctx, p.SessionID, id)
	if err != nil {
		return false, fmt.Errorf("front lane: %w", err)
	}
	if !claimed {
		if back == "" {
			if follows != "" {
				wait(ctx, before) // the message it belongs to has its claim then
			}
			c = l.decide(ctx, p, text, follows, len(before))
		} else if returned, err := l.giveBack(ctx, p.SessionID, back, id); err != nil || !returned {
			return err == nil, err
		} else {
			c = db.FrontLaneClaim{Claim: db.FrontLaneMain}
		}
		c.Conversation, c.ClientMsgID, c.At = p.SessionID, id, time.Now().UTC()
		if c, err = l.store.ClaimFrontLane(ctx, c); err != nil {
			return false, fmt.Errorf("front lane: %w", err)
		}
	}
	if c.Claim == db.FrontLaneMain || c.Claim == db.FrontLaneSteer {
		wait(ctx, before)
		if c.Claim == db.FrontLaneSteer && time.Since(c.At) < steersFor {
			p.Params[interjects] = true
		}
		return c.ToldBy != "", nil // the conversation got its words as the message that took it back
	}
	return true, l.settle(ctx, c, claimed)
}

// errTakenBack refuses to send a message a second time. Its sender keeps the words, so nothing is lost when the first time
// failed and nobody heard.
var errTakenBack = i18n.Err("assistant-front_lane.taken_back")

// giveBack takes message id from the lead it was handed to, for the conversation to get it as message by. false: the lead
// keeps it. An error when the conversation has it already, as another message.
func (l Lane) giveBack(ctx context.Context, conversation, id, by string) (bool, error) {
	c, ok, err := l.store.FrontLaneClaim(ctx, conversation, id)
	if err != nil || !ok {
		return err == nil, err // no claim: it is long gone, and its words are a new message
	}
	give := func() (bool, error) { return l.store.ReturnFrontLane(ctx, conversation, id, by) }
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
	shown := assistantwire.FrontLaneAnswer{ClientMsgID: wireids.ClientMsgID(c.ClientMsgID), Said: c.Said, Answer: c.Answer}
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
	sum := sha256.Sum256([]byte(c.Conversation + "\x00" + c.ClientMsgID))
	return hex.EncodeToString(sum[:12])
}

// decide is who takes text, before it is claimed: with the answer, the lead, or the conversation. follows is the message it
// was sent right after, "" for none.
func (l Lane) decide(ctx context.Context, p assistantwire.SendParams, text, follows string, deciding int) db.FrontLaneClaim {
	toMain := db.FrontLaneClaim{Claim: db.FrontLaneMain}
	state, works := l.state()
	if !p.FrontLane || l.router == nil || !works {
		return toMain
	}
	start, route := time.Now(), modapi.OwnerMessageRoute{Outcome: modapi.OwnerMessageMain, By: byFull}
	defer func() { l.decided(state, route.Outcome, route.By, time.Since(start)) }()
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
	switch route.Outcome {
	case modapi.OwnerMessageLeadTo:
		if !offers(m.Leads, string(route.Lead)) {
			route = modapi.OwnerMessageRoute{Outcome: modapi.OwnerMessageMain, By: byInvalid}
			return toMain
		}
		return db.FrontLaneClaim{Claim: db.FrontLaneLead, Said: text, Lead: string(route.Lead)}
	case modapi.OwnerMessageAnswer:
		if answer := l.answer(ctx, m); answer != "" {
			return db.FrontLaneClaim{Claim: db.FrontLaneFront, Said: text, Answer: answer}
		}
		route.By = byNoAnswer
	case modapi.OwnerMessageSteer:
		if p.Params["steer"] != false { // the owner asked for the queue
			return db.FrontLaneClaim{Claim: db.FrontLaneSteer}
		}
	}
	return toMain
}

// group is where the message text goes because it was sent right after message follows: one thought in several messages is
// not split between those who take them. false: it is decided about by itself, as after an answer, which takes no more
// messages, or when it names its lead.
func (l Lane) group(ctx context.Context, conversation, follows, text string, leads []modapi.OwnerMessageLead) (modapi.OwnerMessageRoute, bool) {
	if follows == "" || named(text, leads) != "" {
		return modapi.OwnerMessageRoute{}, false
	}
	c, ok, err := l.store.FrontLaneClaim(ctx, conversation, follows)
	with := modapi.OwnerMessageRoute{Outcome: modapi.OwnerMessageMain, By: byGroup}
	switch {
	case err != nil || !ok: // what no claim was written for is the conversation's
	case c.Claim == db.FrontLaneFront:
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
