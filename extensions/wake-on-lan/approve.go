package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	approvalWait = 10 * time.Minute // the words of the card say so too
	approvalPoll = 2 * time.Second
	hubWait      = 10 * time.Second // for one call to the hub

	withdrawRetry = time.Minute

	optionSend = "send"
	optionSkip = "skip"
)

// decisions are the hub's owner decisions (scope decisions.raise). Only the user answers one: the assistant can't, and
// neither can the autonomous policy.
type decisions interface {
	RaiseDecision(context.Context, ext.RaiseDecisionRequest) (ext.RaiseDecisionResult, error)
	GetDecision(ctx context.Context, id string) (ext.OutsideDecision, error)
	WithdrawDecision(ctx context.Context, id string) (ext.OutsideDecision, error)
}

func hubDecisions(in *ext.Init) (decisions, error) { return in.HubHTTPClient() }

// cardFor is the card for one wake. Its ref comes from the request, so raising it again finds the same card.
func cardFor(d device, request wire.CloudRequestID, t *words) ext.RaiseDecisionRequest {
	sum := sha256.Sum256([]byte(string(d.id) + "\x00" + string(request)))
	no := false
	return ext.RaiseDecisionRequest{
		Ref:        "wake-" + hex.EncodeToString(sum[:]),
		Title:      fmt.Sprintf(t.askTitle, d.name),
		Background: fmt.Sprintf(t.askBackground, d.name, d.addr),
		WhyOwner:   "irreversible",
		Options: []ext.OutsideDecisionOption{
			{ID: optionSend, Label: t.askSend, LeadsTo: t.askSendLeads},
			{ID: optionSkip, Label: t.askSkip, LeadsTo: t.askSkipLeads},
		},
		Recommend: optionSend, CostOfWaiting: t.askWaiting,
		Reversible: &no, AllowDefault: &no,
	}
}

var (
	errSettled = errors.New("the card is from an earlier run or already settled")
	// errLost: the hub may or may not have put up the card.
	errLost = errors.New("no answer from the hub")
)

// raise puts up the card and returns its id. A card of an earlier run is never acted on: its packet may have been sent.
func (a *app) raise(ctx context.Context, ask ext.RaiseDecisionRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, hubWait)
	defer cancel()
	out, err := a.decisions.RaiseDecision(ctx, ask)
	switch {
	case errors.As(err, new(*ext.HubHTTPError)):
		return "", err
	case err != nil:
		return "", fmt.Errorf("%w: %w", errLost, err)
	case out.Decision.State != ext.OutsideDecisionPending:
		return "", errSettled
	case out.Decision.CreatedAt.Before(a.began):
		go a.withdraw(out.Decision.ID)
		return "", errSettled
	}
	a.mu.Lock()
	a.cards.add(out.Decision.ID)
	a.mu.Unlock()
	return out.Decision.ID, nil
}

// answer waits for the user's answer to a card: nil to send, else why nothing is sent. With no card id yet (the hub's
// answer was lost), it finds the card first.
func (a *app) answer(ask ext.RaiseDecisionRequest, card string) text {
	end := time.Now().Add(approvalWait)
	ctx, cancel := context.WithDeadline(a.life, end)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return a.expire(card, end)
		case <-time.After(a.poll):
		}
		if card == "" {
			found, err := a.raise(ctx, ask)
			if err != nil && !errors.Is(err, errLost) {
				return func(t *words) string { return t.settled }
			}
			card = found
			continue
		}
		got, err := a.decision(ctx, card)
		if err != nil || got.State == ext.OutsideDecisionPending {
			continue // unknown is not approved
		}
		a.settled(card)
		return verdict(got)
	}
}

// expire ends the wait for a card. An approval given just before the end still counts, a later one does not.
func (a *app) expire(card string, end time.Time) text {
	if card == "" {
		return func(t *words) string { return t.notAsked }
	}
	if err := a.withdrawOnce(card); err == nil {
		return func(t *words) string { return t.expired }
	} else if isRefusal(err) {
		if got, err := a.decision(a.life, card); err == nil && approved(got) && !got.Answer.AnsweredAt.After(end) {
			a.settled(card)
			return nil
		}
	}
	go a.withdraw(card)
	return func(t *words) string { return t.expired }
}

func (a *app) decision(ctx context.Context, card string) (ext.OutsideDecision, error) {
	ctx, cancel := context.WithTimeout(ctx, hubWait)
	defer cancel()
	return a.decisions.GetDecision(ctx, card)
}

func verdict(d ext.OutsideDecision) text {
	if approved(d) {
		return nil
	}
	return func(t *words) string { return t.declined }
}

// approved holds only for the user's own choice of the send option; free text and the fixed answers are not one.
func approved(d ext.OutsideDecision) bool {
	return d.State == ext.OutsideDecisionAnswered && d.Answer != nil &&
		d.Answer.AnsweredBy == ext.OutsideAnswerOwner && d.Answer.OptionID == optionSend
}

// withdraw takes back a card nobody acts on any more, and keeps trying: a card has no deadline of its own. The next
// start goes on with the ones left in the file.
func (a *app) withdraw(card string) {
	for {
		err := a.withdrawOnce(card)
		if err == nil || isRefusal(err) {
			a.settled(card)
			return
		}
		log.Printf("wake-on-lan: withdrawing a card: %v", err)
		select {
		case <-a.life.Done():
			return
		case <-time.After(withdrawRetry):
		}
	}
}

func (a *app) withdrawOnce(card string) error {
	ctx, cancel := context.WithTimeout(a.life, hubWait)
	defer cancel()
	_, err := a.decisions.WithdrawDecision(ctx, card)
	if err == nil {
		a.settled(card)
	}
	return err
}

// isRefusal: the card is answered already, or gone.
func isRefusal(err error) bool {
	var e *ext.HubHTTPError
	return errors.As(err, &e) && (e.StatusCode == http.StatusNotFound || e.StatusCode == http.StatusConflict)
}

func (a *app) settled(card string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cards.remove(card)
}

// cardFile keeps the ids of the open cards across a restart. It decides nothing: losing it leaves a card in Needs you
// that no longer does anything.
type cardFile struct {
	path string // "" keeps nothing (a program run elsewhere has no data directory)
	ids  []string
}

func openCards(dir string) cardFile {
	if dir == "" {
		return cardFile{}
	}
	c := cardFile{path: filepath.Join(dir, "open-cards.json")}
	raw, err := os.ReadFile(c.path)
	if err == nil {
		err = json.Unmarshal(raw, &c.ids)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("wake-on-lan: reading the open cards: %v", err)
	}
	return c
}

func (c *cardFile) list() []string { return slices.Clone(c.ids) }

func (c *cardFile) add(id string) {
	if !slices.Contains(c.ids, id) {
		c.ids = append(c.ids, id)
	}
	c.save()
}

func (c *cardFile) remove(id string) {
	c.ids = slices.DeleteFunc(c.ids, func(have string) bool { return have == id })
	c.save()
}

func (c *cardFile) save() {
	if c.path == "" {
		return
	}
	raw, err := json.Marshal(c.ids)
	if err == nil {
		err = os.WriteFile(c.path+".new", raw, 0o600)
	}
	if err == nil {
		err = os.Rename(c.path+".new", c.path)
	}
	if err != nil {
		log.Printf("wake-on-lan: keeping the open cards: %v", err)
	}
}
