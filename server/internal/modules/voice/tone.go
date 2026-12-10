package voice

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/nwverse/persona/server/internal/i18n"
)

// toneStyle is what GET /api/v1/style/resolve answers (docs/assistant/tone-cards.md), as a call reads it: the voice
// surface's tone card inside its guardrail ("" for none) and the name the owner gave the assistant ("" is Persona).
type toneStyle struct {
	Block         string `json:"block"`
	AssistantName string `json:"assistant_name"`
}

// style reads the tone card a voice call with the owner speaks with, in lang (the call's), for conversation (the one
// the call is bound to, "" for protocol 1: only cards bound to voice itself, or wider, apply).
func (h *hubClient) style(ctx context.Context, lang i18n.Lang, conversation string) (toneStyle, error) {
	q := url.Values{"surface": {"voice"}, "audience": {"owner"}, "channel": {"voice"}}
	switch lang {
	case i18n.En, i18n.ZhHans, i18n.Ja:
		q.Set("lang", string(lang))
	}
	if conversation != "" {
		q.Set("conversation", conversation)
	}
	var out toneStyle
	err := h.call(ctx, "GET", "/api/v1/style/resolve?"+q.Encode(), nil, &out)
	return out, err
}

// tone starts reading the tone card and the assistant's name for a new upstream session, while its socket connects
// (within snapshotWait, as the bound conversation's snapshot), and returns what waits for them. An ordinary call takes
// both; a meeting call only the name (the room hears it: no card); dictation neither. A read that fails (an older
// hub's 404, a timeout) keeps what the call's last session read: none for its first. A changed card speaks from the
// call's next session (a new call, a reconnect, a wake).
func (c *conversation) tone(ctx context.Context) func() toneStyle {
	c.mu.Lock()
	dictation, meeting, conv, last := c.dictation, c.meeting != nil, c.toneConv, c.toneLast
	c.mu.Unlock()
	if dictation {
		return func() toneStyle { return toneStyle{} }
	}
	got := make(chan toneStyle, 1)
	go func() {
		tctx, cancel := context.WithTimeout(ctx, snapshotWait)
		defer cancel()
		s, err := c.pl.hub.style(tctx, c.language(), conv)
		if err != nil {
			if he := (*hubError)(nil); !errors.As(err, &he) || he.Status != http.StatusNotFound {
				c.logf("tone card: %s", hubOutcome(err)) // an older hub has no such route: nothing to say
			}
			s = last
		} else {
			c.pl.name.Store(&s.AssistantName)
		}
		if meeting {
			s.Block = ""
		}
		got <- s
	}()
	return func() toneStyle {
		s := <-got
		c.mu.Lock()
		c.toneLast = s
		c.mu.Unlock()
		return s
	}
}
