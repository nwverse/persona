package infotag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// How often a conversation's turns are tagged (docs/assistant/health.md "How often turns are tagged"): the owner's
// setting ThrottleKey, a JSON document whose every field is optional. Both switches are off by default, and turning
// either on does not reduce calls when turns start with a send, which nearly all do (the owner's message, a
// supervision round, a notice, a scheduled run). Whatever they say, a turn waiting to be tagged is as unknown as an
// untagged one for every use, a send included, which must tag it first (infotagwait): the call moves from the turn's
// end, where nobody waits for it, into the send's budget (infoTagExitTimeout, 3 s by default), and a miss there sends
// categories_unknown, which restarts an idle process.
//
//   - skip_background (default false): a background turn (supervision, a scheduled task, Persona's notice:
//     background) asks no model at its end. Its tagging waits for the conversation's next one: a send's, the next
//     turn's, or one merged call background_minutes after the first such turn (or once mergeTurns of them wait),
//     whichever comes first.
//   - debounce_seconds (default 0, 0 to 600): at most one tagging a turn's end starts per conversation per window.
//     The first turn after a quiet window is tagged at once; turns that end inside it wait for it to end and are
//     tagged together.
//   - background_minutes (default 10, 1 to 60): how long background turns wait at most for their merged call.
//
// Always, with no switch: a conversation that carries every category already is tagged without a call (covers), and
// turns that end while the next one runs are tagged together when it ends (turns.go reads every turn after the last
// one covered).

// ThrottleKey is the setting.
const ThrottleKey = "assistant.info_tag_throttle"

const (
	maxDebounceSeconds   = 600
	defaultBackground    = 10 // minutes
	minBackgroundMinutes = 1
	maxBackgroundMinutes = 60
	// mergeTurns is the most turns one call tags: their texts together are at most mergeTurns × TurnText runes. More
	// waiting turns are tagged in several calls.
	mergeTurns = 8
)

// throttleSetting is the stored document; a field left out keeps its default.
type throttleSetting struct {
	SkipBackground    *bool `json:"skip_background,omitempty"`
	DebounceSeconds   *int  `json:"debounce_seconds,omitempty"`
	BackgroundMinutes *int  `json:"background_minutes,omitempty"`
}

// throttle is the setting in force.
type throttle struct {
	skipBackground bool
	debounce       time.Duration
	background     time.Duration
}

func defaultThrottle() throttle {
	return throttle{background: defaultBackground * time.Minute}
}

// merged is t with what doc sets, each field checked before it becomes a duration: an invalid one is an error.
func (t throttle) merged(doc throttleSetting) (throttle, error) {
	if doc.SkipBackground != nil {
		t.skipBackground = *doc.SkipBackground
	}
	if n := doc.DebounceSeconds; n != nil {
		if *n < 0 || *n > maxDebounceSeconds {
			return t, fmt.Errorf("%s debounce_seconds must be between 0 and %d", ThrottleKey, maxDebounceSeconds)
		}
		t.debounce = time.Duration(*n) * time.Second
	}
	if n := doc.BackgroundMinutes; n != nil {
		if *n < minBackgroundMinutes || *n > maxBackgroundMinutes {
			return t, fmt.Errorf("%s background_minutes must be between %d and %d", ThrottleKey, minBackgroundMinutes,
				maxBackgroundMinutes)
		}
		t.background = time.Duration(*n) * time.Minute
	}
	return t, nil
}

func (t throttle) document() throttleSetting {
	debounce, background := int(t.debounce/time.Second), int(t.background/time.Minute)
	return throttleSetting{SkipBackground: &t.skipBackground, DebounceSeconds: &debounce, BackgroundMinutes: &background}
}

// throttleNow is the setting in force: the defaults under what the owner stored. A stored document that cannot be read
// or is out of range keeps the defaults, which are the stricter values for what stays unknown.
func (c *Component) throttleNow(ctx context.Context) throttle {
	t := defaultThrottle()
	st := c.host.Store()
	if st == nil {
		return t
	}
	var doc throttleSetting
	if found, err := st.Setting(ctx, ThrottleKey, &doc); err != nil || !found {
		return t
	}
	if merged, err := t.merged(doc); err == nil {
		return merged
	}
	return t
}

// ThrottleDocument is the setting in force as JSON, every field present (persona_settings get).
func (c *Component) ThrottleDocument(ctx context.Context) (string, error) {
	raw, err := json.Marshal(c.throttleNow(ctx).document())
	return string(raw), err
}

// SetThrottle checks a sparse document for the setting and merges it over the one in force (persona_settings set). It
// answers as the settings tool's changes do: an unchanged setting only its summary; a change the card's text, for the
// owner's approval, and apply, which stores it.
func (c *Component) SetThrottle(ctx context.Context, raw json.RawMessage) (summary string, card func(i18n.Lang) string,
	apply func(context.Context) (string, error), err error) {
	var doc throttleSetting
	if err := decodeObject(raw, &doc); err != nil {
		return "", nil, nil, fmt.Errorf("%s must be a JSON object with skip_background, debounce_seconds or background_minutes: %w", ThrottleKey, err)
	}
	before := c.throttleNow(ctx)
	after, err := before.merged(doc)
	if err != nil {
		return "", nil, nil, err
	}
	if after == before {
		return ThrottleKey + " is unchanged", nil, nil, nil
	}
	st := c.host.Store()
	if st == nil {
		return "", nil, nil, fmt.Errorf("%s needs the database", ThrottleKey)
	}
	beforeRaw, _ := json.Marshal(before.document())
	afterRaw, _ := json.Marshal(after.document())
	card = func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_info_tag_throttle", i18n.Args{"before": string(beforeRaw), "after": string(afterRaw)})
	}
	apply = func(ctx context.Context) (string, error) {
		if err := st.PutSetting(ctx, ThrottleKey, after.document()); err != nil {
			return "", err
		}
		return ThrottleKey + " saved; it applies from the next turn that ends", nil
	}
	return "", card, apply, nil
}

// decodeObject decodes raw, one JSON object with no field out lacks and nothing after it, into out.
func decodeObject(raw json.RawMessage, out any) error {
	if t := strings.TrimSpace(string(raw)); !strings.HasPrefix(t, "{") {
		return errors.New("not an object")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("more after the object")
	}
	return nil
}
