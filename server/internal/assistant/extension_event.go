package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Events extensions tell the main conversation (assistant.event, docs/extensions/extensions.md "Assistant events"). The
// manager checked the extension's assistant.events grant and its rate and says who sent it; this checks the event,
// writes it as a message that says it is an extension's observation and not the user's word (prompts/assistant/
// extension_event.md, source kind extension), and puts it into the main conversation that exists: now when that is
// idle, else queued behind its turn with the relay queue the conversations' messages use. It never starts, restarts or
// replaces a conversation: without a main conversation the answer is no_main_conversation.

const (
	// extensionEventTool marks a queued extension event (relayMsg.Tool); relayMsg.From is then the extension's id and
	// relayMsg.Key the event's key.
	extensionEventTool = "extension_event"

	// extEventQueueMost is how many events of one extension may wait in a conversation's queue. A direct send
	// reserves space there until its outcome is known.
	extEventQueueMost = 10

	// The most characters of each field (the schema says the same: schema/extension/assistant.schema.json).
	extEventKeyMost          = 128
	extEventTitleMost        = 200
	extEventBodyMost         = 4000
	extEventActionMost       = 500
	extEventStateMost        = 64
	extEventNameMost         = 100
	extEventConversationMost = 128
)

// extEventIDRe is an extension id (extension.idPattern).
var extEventIDRe = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// extEventConversationRe validates an optional target conversation_id (no whitespace or control characters).
var extEventConversationRe = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)

// extEventBook serializes the queueing of events, so the replace-or-add decision and the cap of extEventQueueMost
// hold for calls that arrive together.
type extEventBook struct {
	mu     sync.Mutex
	direct map[[2]string]int // (conversation, extension) -> direct sends with a reserved queue slot
}

func (s *Service) reserveDirectExtensionEvent(key [2]string) bool {
	b := &s.extEvents
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.direct[key] >= extEventQueueMost || s.queuedFor(key[0]) != 0 {
		return false
	}
	if b.direct == nil {
		b.direct = make(map[[2]string]int)
	}
	b.direct[key]++
	return true
}

func (b *extEventBook) releaseDirectLocked(key [2]string) {
	if b.direct[key] <= 1 {
		delete(b.direct, key)
	} else {
		b.direct[key]--
	}
}

// extensionEventRequest answers assistant.extension_event; false for any other method.
func (s *Service) extensionEventRequest(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
	if method != assistantwire.MethodExtensionEvent {
		return nil, false, nil
	}
	decode := func(out any) error {
		return strictParams(method, params, out)
	}
	return handleAssistantRequest(ctx, assistantwire.ExtensionEventMethod, decode, s.extensionEvent)
}

// checkedEvent is an event whose fields are within their limits, trimmed, with its severity and replace filled in.
type checkedEvent struct {
	assistantwire.AssistantEventParams
	replace bool
}

// checkEvent holds raw, an extension's assistant.event params, to the schema's limits (invalid_params otherwise).
func checkEvent(raw json.RawMessage) (checkedEvent, error) {
	var p assistantwire.AssistantEventParams
	if err := strictParams(assistantwire.MethodAssistantEvent, raw, &p); err != nil {
		return checkedEvent{}, err
	}
	bad := func(msg string) error { return conversationsInvalid(assistantwire.MethodAssistantEvent, msg) }
	p.Key, p.Title = strings.TrimSpace(p.Key), strings.TrimSpace(p.Title)
	p.Body, p.ActionHint = strings.TrimSpace(p.Body), strings.TrimSpace(p.ActionHint)
	p.State = assistantwire.AssistantEventState(strings.TrimSpace(string(p.State)))
	rawConv := string(p.ConversationID)
	trimmedConv := strings.TrimSpace(rawConv)
	if rawConv != "" && trimmedConv == "" {
		return checkedEvent{}, bad("conversation_id must not be blank")
	}
	p.ConversationID = assistantwire.AssistantConversationID(trimmedConv)
	for _, f := range []struct {
		name  string
		value string
		most  int
		need  bool
	}{
		{"key", p.Key, extEventKeyMost, true}, {"title", p.Title, extEventTitleMost, true}, {"body", p.Body, extEventBodyMost, false},
		{"action_hint", p.ActionHint, extEventActionMost, false}, {"state", string(p.State), extEventStateMost, false},
		{"conversation_id", string(p.ConversationID), extEventConversationMost, false},
	} {
		if f.need && f.value == "" {
			return checkedEvent{}, bad(f.name + " is required")
		}
		if n := utf8.RuneCountInString(f.value); n > f.most {
			return checkedEvent{}, bad(f.name + " is longer than " + strconv.Itoa(f.most) + " characters")
		}
	}
	if p.ConversationID != "" && !extEventConversationRe.MatchString(string(p.ConversationID)) {
		return checkedEvent{}, bad("conversation_id has invalid characters")
	}
	switch p.Severity {
	case "":
		p.Severity = assistantwire.EventSeverityInfo
	case assistantwire.EventSeverityInfo, assistantwire.EventSeverityWarning, assistantwire.EventSeverityCritical:
	default:
		return checkedEvent{}, bad("severity must be info, warning or critical")
	}
	return checkedEvent{AssistantEventParams: p, replace: p.Replace.Replaces()}, nil
}

// extensionEvent delivers one event of extension req.Extension into the main conversation, or into an explicit
// active owner assistant conversation when ev.ConversationID is set.
func (s *Service) extensionEvent(ctx context.Context, req assistantwire.ExtensionEvent) (assistantwire.AssistantEventResult, error) {
	if !extEventIDRe.MatchString(req.Extension) { // the manager's word, but it ends up in the assistant's prompt as it is
		return assistantwire.AssistantEventResult{}, conversationsInvalid(assistantwire.MethodExtensionEvent, "extension is not an extension id")
	}
	ev, err := checkEvent(json.RawMessage(req.Params))
	if err != nil {
		return assistantwire.AssistantEventResult{}, err
	}
	here := s.settings(ctx)
	targeted := ev.ConversationID != ""
	var (
		machine string
		to      string
		c       proto.Session
		ok      bool
	)
	if !targeted {
		machine, to = here.mainRouteMachine(), here.Main // the main conversation lives where settings bind it, not always on the default machine
		if machine == "" || to == "" {
			return assistantwire.AssistantEventResult{}, &rpc.Error{Code: assistantwire.CodeNoMainConversation, Message: assistantwire.MethodAssistantEvent + ": there is no main conversation to tell"}
		}
		c, ok = s.session(ctx, machine, to)
	} else {
		targetID := string(ev.ConversationID)
		machine, c, ok = s.findSession(ctx, targetID, here.mainRouteMachine())
		if !ok || machine == "" || !c.Assistant || c.IsDeleted() || c.Archived || s.isArchived(targetID) ||
			s.isRoom(targetID) || s.isBackgroundSession(ctx, targetID) {
			return assistantwire.AssistantEventResult{}, &rpc.Error{
				Code:    assistantwire.CodeConversationNotFound,
				Message: assistantwire.MethodAssistantEvent + ": conversation not found: " + targetID,
			}
		}
		if _, guest, gerr := s.guestOf(ctx, machine, targetID); gerr != nil || guest {
			return assistantwire.AssistantEventResult{}, &rpc.Error{
				Code:    assistantwire.CodeConversationNotFound,
				Message: assistantwire.MethodAssistantEvent + ": conversation not found: " + targetID,
			}
		}
		to = targetID
	}
	name := strings.Join(strings.Fields(req.Name), " ")
	if name == "" {
		name = req.Extension
	}
	name = cutRunes(name, extEventNameMost)
	budget := eventExternalBytes
	switch ev.Severity {
	case assistantwire.EventSeverityInfo:
		budget = eventFYIBytes
	case assistantwire.EventSeverityCritical:
		budget = eventActionBytes
	}
	body, err := s.budgetSystemEvent(ctx, machine, to, systemEvent{
		budget: budget, key: ev.Key, title: ev.Title, source: req.Extension,
		status: firstNonEmpty(string(ev.State), ev.Severity), payload: ev.Body,
	})
	if err != nil {
		return assistantwire.AssistantEventResult{}, err
	}
	msg := relayMsg{
		From: req.Extension, FromTitle: name, Tool: extensionEventTool, Key: ev.Key, Title: ev.Title, State: ev.Severity, At: time.Now().UTC(),
		Text: prompts.RenderExtensionEvent(prompts.ExtensionEvent{ID: req.Extension, Severity: ev.Severity, Name: name, Key: ev.Key,
			Title: ev.Title, Body: body, ActionHint: ev.ActionHint, State: string(ev.State)}),
	}
	idle := ok && c.Status != proto.StatusWorking && !c.Starting
	directFailed, directErr := false, error(nil)
	directKey := [2]string{to, msg.From}
	if idle && s.reserveDirectExtensionEvent(directKey) {
		defer func() {
			if !directFailed { // Otherwise queueExtensionEvent consumes the reservation under the queueing lock.
				book := &s.extEvents
				book.mu.Lock()
				book.releaseDirectLocked(directKey)
				book.mu.Unlock()
			}
		}()
		dctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		err := s.tryDirectRelay(dctx, machine, to, &msg)
		cancel()
		if err == nil {
			return assistantwire.AssistantEventResult{Delivery: assistantwire.EventDelivered}, nil
		}
		if s.refusedDirect(ctx, machine, to, msg, err) {
			return assistantwire.AssistantEventResult{}, err
		}
		if relayFailureOf(err) == relayFailedGone {
			s.logf("extension %s: event %q: %v; dropped", req.Extension, ev.Key, err)
			goneCode := assistantwire.CodeNoMainConversation
			if targeted {
				goneCode = assistantwire.CodeConversationNotFound
			}
			return assistantwire.AssistantEventResult{}, &rpc.Error{
				Code:    goneCode,
				Message: assistantwire.MethodAssistantEvent + ": " + err.Error(),
			}
		}
		directFailed, directErr = true, err
		msg.Attempted = true // the node may know this text: nothing is joined into it (relay_batch.go)
		s.logf("extension %s: direct send of event %q: %v", req.Extension, ev.Key, err)
	}
	bg := backgroundRunning(c)
	if directFailed {
		if fresh, ok := s.session(ctx, machine, to); ok {
			c = fresh
			idle = fresh.Status != proto.StatusWorking && !fresh.Starting
			bg = backgroundRunning(fresh)
		} else {
			idle = false
			bg = false
		}
	}
	delivery, shouldDrain, err := s.queueExtensionEvent(machine, to, targeted, msg, ev.replace, directFailed, directErr, bg)
	if err != nil {
		return assistantwire.AssistantEventResult{}, err
	}
	s.publish(ctx) // shown waiting above the composer
	if shouldDrain && idle {
		s.drainRelays(machine, []proto.Session{c})
	}
	return assistantwire.AssistantEventResult{Delivery: delivery}, nil
}

// queueExtensionEvent queues msg behind conversation to's turn: in the place of the same extension's queued event with
// the same key when replace (assistant.event's replace; only older, untried events can be replaced), else after the others,
// subject to the extension's queue limit and reserved slots. When directFailed is true and the queued message lands at
// the head of a non-draining queue, failure backoff (failedAt, stuck, roleChange) and drainAfterLocked are applied
// atomically under b.mu before s.publish runs; if another message is already ahead at q[0], shouldDrain requests a
// drain so a healthy head is not stalled.
func (s *Service) queueExtensionEvent(machine, to string, targeted bool, msg relayMsg, replace, directFailed bool, directErr error, background bool) (delivery string, shouldDrain bool, err error) {
	book := &s.extEvents
	book.mu.Lock()
	defer book.mu.Unlock()
	directKey := [2]string{to, msg.From}
	if directFailed {
		book.releaseDirectLocked(directKey)
	}

	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(context.Background()) {
		b.mu.Unlock()
		return "", false, &rpc.Error{Code: assistantwire.CodeAssistantOffline, Message: assistantwire.MethodAssistantEvent + ": the relay queue could not be read, try again"}
	}

	inDoubt := directFailed && relayInDoubt(directErr)
	var queuedCopy relayMsg
	if replace {
		q := b.st.Queue[to]
		for i, old := range q {
			// The node may know the original text. Look for a later queue entry that can still be replaced.
			if old.Tool != extensionEventTool || !old.untried() || i == 0 && b.draining[to] {
				continue
			}
			if old.Parts == "" {
				if old.From == msg.From && old.Key == msg.Key && !old.At.After(msg.At) {
					q[i] = msg
					s.saveRelayBestEffortLocked()
					queuedCopy = msg
					delivery = assistantwire.EventReplaced
					break
				}
				continue
			}
			next, found, joined := old.replacePart(to, msg)
			if !found {
				continue
			}
			// A later event with the same key may have been queued independently.
			if joined {
				q[i] = next
				s.saveRelayBestEffortLocked()
				queuedCopy = next
				delivery = assistantwire.EventReplaced
				break
			}

			// Save the reduced batch and its standalone replacement together.
			updated := slices.Clone(q)
			updated[i] = next
			msg.QueuedAt, msg.Depth = time.Now().UTC(), len(updated)+1
			b.st.Queue[to] = append(updated, msg)
			if inDoubt {
				// The node may have accepted the direct send. Keep its attempt in the live queue so a write error
				// cannot make the caller retry it under a new delivery ID.
				s.saveRelayBestEffortLocked()
			} else if err := s.saveRelayLocked(); err != nil && !s.relayReplacementSaved(to, msg) {
				b.st.Queue[to] = q
				b.mu.Unlock()
				return "", false, &rpc.Error{Code: assistantwire.CodeAssistantOffline, Message: assistantwire.MethodAssistantEvent + ": the relay queue could not be saved, try again"}
			}
			queuedCopy = msg
			delivery = assistantwire.EventQueued
			break
		}
	}
	if delivery == "" {
		reserved := book.direct[directKey]
		if queuedEventsLocked(b.st.Queue[to], msg.From)+reserved >= extEventQueueMost {
			b.mu.Unlock()
			targetLabel := "the main conversation"
			if targeted {
				targetLabel = "conversation " + to
			}
			pending := " events waiting for "
			if reserved > 0 {
				pending = " events waiting or being sent to "
			}
			return "", false, &rpc.Error{Code: assistantwire.CodeQueueFull, Message: assistantwire.MethodAssistantEvent + ": " + msg.From + " already has " + strconv.Itoa(extEventQueueMost) + pending + targetLabel}
		}
		if i, _, ok := b.coalesceLocked(to, msg); ok {
			queuedCopy = b.st.Queue[to][i]
		} else {
			msg.QueuedAt, msg.Depth = time.Now().UTC(), len(b.st.Queue[to])+1
			b.st.Queue[to] = append(b.st.Queue[to], msg)
			queuedCopy = msg
		}
		s.saveRelayBestEffortLocked()
		delivery = assistantwire.EventQueued
	}

	if directFailed {
		q := b.st.Queue[to]
		if !b.draining[to] && len(q) > 0 && q[0] == queuedCopy {
			wait := b.retryGap()
			if inDoubt {
				wait = relayLookGap
				delete(b.stuck, to)
				delete(b.failedAt, to)
				delete(b.msgFailedAt, to)
				delete(b.roleChange, to)
			} else {
				now := time.Now()
				if b.failedAt != nil {
					b.failedAt[to] = now
				}
				b.recordMsgFailedLocked(to, queuedCopy, now)
				if b.stuck != nil {
					b.stuck[to] = queuedCopy
				}
				if b.roleChange != nil {
					if roleChangeBusy(directErr) {
						b.roleChange[to] = background
					} else {
						delete(b.roleChange, to)
					}
				}
			}
			s.drainAfterLocked(machine, to, wait)
		} else {
			shouldDrain = !b.draining[to]
		}
	} else {
		shouldDrain = true
	}
	b.mu.Unlock()

	if delivery == assistantwire.EventQueued {
		go s.releaseHeldAsks(to)
	}
	return delivery, shouldDrain, nil
}

// relayReplacementSaved checks whether a failed write reply hid a committed replacement. Read into a separate
// snapshot so the live queue and pending saves for other messages survive the check.
func (s *Service) relayReplacementSaved(to string, msg relayMsg) bool {
	st := s.store()
	if st == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), relayWriteTimeout)
	defer cancel()
	var saved relayState
	if _, err := st.Setting(ctx, relayKey, &saved); err != nil {
		s.logf("check saved relay replacement: %v", err)
		return false
	}
	id := relayMsgID(to, msg)
	return slices.ContainsFunc(saved.Queue[to], func(m relayMsg) bool { return relayMsgID(to, m) == id })
}

func queuedEventsLocked(q []relayMsg, id string) int {
	n := 0
	for _, m := range q {
		if m.Tool != extensionEventTool {
			continue
		}
		if m.Parts == "" {
			if m.From == id {
				n++
			}
			continue
		}
		for _, p := range m.parts("") { // a message that stands for several events counts each of them
			if p.From == id {
				n++
			}
		}
	}
	return n
}

// queuedEvents is how many events of extension id wait in conversation to's queue.
func (s *Service) queuedEvents(to, id string) int {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return 0
	}
	return queuedEventsLocked(b.st.Queue[to], id)
}
