package frontlane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/wireids"
)

// How long the front lane may keep a message. A late decision or answer is none, and the message goes on.
const (
	decideWithin = 2 * time.Second
	answerWithin = 6 * time.Second
)

// What decided, beside those of Route.
const (
	byFull     = "full"      // too many messages were being decided about
	byNoAnswer = "no_answer" // it could not answer what it was to answer
)

// The latest answers a new one may refer to.
const (
	earlierMost = 4
	earlierFor  = time.Hour
)

// Store keeps who took each message.
type Store interface {
	FrontLaneClaim(ctx context.Context, conversation, id string) (db.FrontLaneClaim, bool, error)
	ClaimFrontLane(ctx context.Context, c db.FrontLaneClaim) (db.FrontLaneClaim, error)
	FrontLaneAnswers(ctx context.Context, conversation string, since time.Time, most int) ([]db.FrontLaneClaim, error)
	TellFrontLane(ctx context.Context, conversation, by string) ([]db.FrontLaneClaim, error)
	FrontLaneNotTold(ctx context.Context, conversation, by string) error
}

// Lane takes the owner's messages to the main conversation that can be answered while it works (#52083). Every message
// gets one claim, written before anything acts on it: whoever holds the claim is the only one that answers. What cannot
// be answered, in time or at all, is the conversation's, and goes the way it always did.
type Lane struct {
	line    *Line
	store   Store
	router  modapi.OwnerMessageRouter // the loaded module that decides and answers, nil without one
	state   func() (string, bool)
	message func(ctx context.Context, text string) modapi.OwnerMessage
	show    func(ctx context.Context, id string, a assistantwire.FrontLaneAnswer) error
	decided func(state, outcome, by string, took time.Duration)
}

// New is the lane of one conversation. state is what the conversation is doing and whether that is work, message the
// owner's message as router is given it, show puts an answer into the conversation's feed, once for each id, and
// decided counts a decision.
func New(line *Line, store Store, router modapi.OwnerMessageRouter, state func() (string, bool),
	message func(ctx context.Context, text string) modapi.OwnerMessage,
	show func(ctx context.Context, id string, a assistantwire.FrontLaneAnswer) error,
	decided func(state, outcome, by string, took time.Duration)) Lane {
	return Lane{line: line, store: store, router: router, state: state, message: message, show: show, decided: decided}
}

// Take decides who has the owner's message p and says whether it was answered here. Then it must not be delivered. An
// error means that nobody has it, and the sender tries again.
func (l Lane) Take(ctx context.Context, p assistantwire.SendParams) (bool, error) {
	l.line.recovered.Do(func() { _ = l.Recover(ctx, p.SessionID) }) // an answer it misses comes with a retry of its message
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
		c = db.FrontLaneClaim{Conversation: p.SessionID, ClientMsgID: id, Claim: db.FrontLaneMain}
		if answer := l.answer(ctx, p, text, len(before)); answer != "" {
			c.Claim, c.Said, c.Answer = db.FrontLaneFront, text, answer
		}
		c.At = time.Now().UTC()
		if c, err = l.store.ClaimFrontLane(ctx, c); err != nil {
			return false, fmt.Errorf("front lane: %w", err)
		}
	}
	if c.Claim != db.FrontLaneFront {
		wait(ctx, before)
		return false, nil
	}
	return true, l.put(ctx, c)
}

// answer is the front lane's answer to text, "" when the message is the conversation's.
func (l Lane) answer(ctx context.Context, p assistantwire.SendParams, text string, deciding int) (answer string) {
	state, works := l.state()
	if !p.FrontLane || l.router == nil || !works {
		return ""
	}
	start, route := time.Now(), modapi.OwnerMessageRoute{Outcome: modapi.OwnerMessageMain, By: byFull}
	defer func() { l.decided(state, route.Outcome, route.By, time.Since(start)) }()
	if deciding >= parallel {
		return ""
	}
	m := l.message(ctx, text)
	routing, cancel := context.WithTimeout(ctx, decideWithin)
	defer cancel()
	if route = l.router.RouteOwnerMessage(routing, m); route.Outcome != modapi.OwnerMessageAnswer {
		return ""
	}
	answering, done := context.WithTimeout(ctx, answerWithin)
	defer done()
	earlier, _ := l.store.FrontLaneAnswers(answering, p.SessionID, start.Add(-earlierFor), earlierMost) // without them it answers all the same
	for _, e := range earlier {
		m.Earlier = append(m.Earlier, modapi.OwnerMessageAnswered{Said: e.Said, Answer: e.Answer})
	}
	if answer = strings.TrimSpace(l.router.AnswerOwnerMessage(answering, m)); answer == "" {
		route.By = byNoAnswer
	}
	return answer
}

func (l Lane) put(ctx context.Context, c db.FrontLaneClaim) error {
	sum := sha256.Sum256([]byte(c.Conversation + "\x00" + c.ClientMsgID))
	return l.show(context.WithoutCancel(ctx), "feed_front_"+hex.EncodeToString(sum[:12]),
		assistantwire.FrontLaneAnswer{ClientMsgID: wireids.ClientMsgID(c.ClientMsgID), Said: c.Said, Answer: c.Answer})
}

// Recover shows the answers of the last day that a manager which stopped in between may not have shown.
func (l Lane) Recover(ctx context.Context, conversation string) error {
	answers, err := l.store.FrontLaneAnswers(ctx, conversation, time.Now().Add(-24*time.Hour), 20)
	for _, c := range answers {
		if err == nil {
			err = l.put(ctx, c)
		}
	}
	return err
}

// Tell puts what was answered since the last time in front of the owner's message in params, which goes to the
// conversation. A retry of it is told the same again.
func Tell(ctx context.Context, st Store, conversation string, params map[string]any) error {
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
		answered = append(answered, prompts.FrontLaneAnswered{Said: c.Said, Answer: c.Answer})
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
