package meetingbot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Hearing the meeting through its captions (docs/extensions/bots.md "When Feishu refuses the bot's audio"): when
// neither the app nor the owner gets the meeting's live audio (speak_unavailable realtime_refused), Persona cannot
// hear or speak, and the realtime voice that decides when someone addresses it has nothing to listen to. The meeting
// still has Feishu's captions (bots/events): they fill the live log and feed the meeting's conversation (#28501), and
// here the same decision runs on them. A caption that calls Persona by name, in a meeting Persona attends as a
// participant, is asked about in the meeting's conversation as a heard question (the lines before it are its context,
// as when the owner taps Ask on the phone), and the conversation's answer goes where the meeting can still be told
// without audio: the owner's Feishu chat with the bot, and the meeting page's questions.

// defaultPersonaName is the name a caption calls Persona by, whatever the bot's app is called.
const defaultPersonaName = "Persona"

// captionAskTimeout bounds how long a caption question waits for the meeting conversation's answer.
const captionAskTimeout = 3 * time.Minute

// maxCaptionAsksPerPoll bounds the questions one poll starts (the meeting answers two at a time).
const maxCaptionAsksPerPoll = 2

// captionAsker is a capture port that can ask the meeting's conversation about what was heard (the recording
// module's capturePort): question askID about the lines up to at, answered when the returned ask is.
type captionAsker interface {
	AskHeard(ctx context.Context, id, askID string, at float64) (recordingwire.LiveAsk, error)
}

// captionAsks is a session's part in asking about addressed captions: how far the captions were looked at, and the
// names Persona answers to (looked up once).
type captionAsks struct {
	checked int
	names   []string
}

// addressesPersona says whether caption text calls Persona by one of names: case-insensitively, and for a name
// written in letters only as a whole word ("personal" does not call Persona).
func addressesPersona(text string, names []string) bool {
	low := strings.ToLower(text)
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		if n == "" {
			continue
		}
		for from := 0; from < len(low); {
			i := strings.Index(low[from:], n)
			if i < 0 {
				break
			}
			i += from
			if wordAt(low, i, i+len(n)) {
				return true
			}
			from = i + len(n)
		}
	}
	return false
}

// wordAt says whether s[i:j] stands on its own: no letter or digit of a word-spaced script right before or after it
// (a name in Chinese or Japanese has no spaces around it, so only Latin-like neighbours count).
func wordAt(s string, i, j int) bool {
	if i > 0 {
		r, _ := utf8.DecodeLastRuneInString(s[:i])
		if latinWordRune(r) {
			return false
		}
	}
	if j < len(s) {
		r, _ := utf8.DecodeRuneInString(s[j:])
		if latinWordRune(r) {
			return false
		}
	}
	return true
}

func latinWordRune(r rune) bool {
	return r < 0x2E80 && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_')
}

// personaNames are the names a caption calls Persona by: Persona, and the bot's own name when it has another.
func (sess *session) personaNames(ctx context.Context) []string {
	sess.mu.Lock()
	names := sess.heard.names
	sess.mu.Unlock()
	if names != nil {
		return names
	}
	names = []string{defaultPersonaName}
	infoCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	info, err := sess.client.BotInfo(infoCtx)
	cancel()
	if err == nil {
		if n := strings.TrimSpace(info.Name); n != "" && !strings.EqualFold(n, defaultPersonaName) {
			names = append(names, n)
		}
	}
	sess.mu.Lock()
	sess.heard.names = names
	sess.mu.Unlock()
	return names
}

// addressedCaption is a caption that called Persona, and where it ends on the recording's timeline.
type addressedCaption struct {
	key     string
	speaker string
	text    string
	at      float64
}

// askAddressedCaptions looks at the captions that came since the last look: while the meeting runs on captions and
// Persona attends it as a participant, each one that calls Persona by name is asked about in the meeting's
// conversation. Other times they are only marked looked at, so turning back to captions never answers old lines.
// It runs on the session's poll (the run goroutine), after the captions were taken in.
func (sess *session) askAddressedCaptions(ctx context.Context) {
	asker, ok := sess.capture.(captionAsker)
	onCaptions := ok && sess.speakUnavailable() == recordingwire.SpeakRealtimeRefused &&
		sess.currentAttendance() == recordingwire.AttendanceParticipant
	sess.mu.Lock()
	fresh := sess.heard.checked < len(sess.captions)
	if !onCaptions || !fresh {
		sess.heard.checked = len(sess.captions)
		sess.mu.Unlock()
		return
	}
	sess.mu.Unlock()

	names := sess.personaNames(ctx)
	var found []addressedCaption
	sess.mu.Lock()
	recordingID := sess.recordingID
	for _, c := range sess.captions[sess.heard.checked:] {
		if sess.clock == nil || !addressesPersona(c.text, names) {
			continue
		}
		_, end := sess.clock.CaptionSpan(c.startTimeMs, c.endTimeMs, c.seenAt)
		key := c.sentenceID
		if key == "" {
			key = fmt.Sprintf("%s|%s|%d", c.speaker, c.text, c.startTimeMs)
		}
		found = append(found, addressedCaption{key: key, speaker: c.speaker, text: c.text, at: end})
	}
	sess.heard.checked = len(sess.captions)
	sess.mu.Unlock()
	if len(found) == 0 {
		return
	}
	if len(found) > maxCaptionAsksPerPoll {
		found = found[len(found)-maxCaptionAsksPerPoll:] // the latest: an older call was likely answered by the talk since
	}
	// The question is made of the live log's lines before it: upload the captions now so they are there.
	if _, err := sess.uploadState(ctx, false); err != nil {
		sess.svc.logf("meetingbot: upload before a caption question failed recording=%s: %v", recordingID, err)
	}
	for _, c := range found {
		sess.svc.logf("meetingbot: a caption called Persona recording=%s; asking the meeting conversation", recordingID)
		sess.svc.wg.Add(1)
		go func() {
			defer sess.svc.wg.Done()
			sess.askCaption(context.WithoutCancel(ctx), asker, recordingID, c)
		}()
	}
}

// askCaption asks the meeting's conversation about caption c and sends its answer to the owner.
func (sess *session) askCaption(ctx context.Context, asker captionAsker, recordingID string, c addressedCaption) {
	askCtx, cancel := context.WithTimeout(ctx, captionAskTimeout)
	defer cancel()
	a, err := asker.AskHeard(askCtx, recordingID, captionAskID(recordingID, c.key), c.at)
	if err != nil {
		sess.svc.logf("meetingbot: asking about a caption failed recording=%s: %v", recordingID, err)
		return
	}
	answer := strings.TrimSpace(a.Answer)
	if a.State != "answered" || answer == "" {
		sess.svc.logf("meetingbot: a caption question got no answer recording=%s state=%s", recordingID, a.State)
		return
	}
	_, ownerOpenID, _, _, ok := sess.svc.host.BotClient()
	if !ok || ownerOpenID == "" {
		return
	}
	lang := sess.svc.host.UserLang()
	sess.mu.Lock()
	title := sess.topic
	sess.mu.Unlock()
	if title == "" {
		title = i18n.T(lang, "botcard-meeting.default_title")
	}
	speaker := c.speaker
	if speaker == "" {
		speaker = i18n.T(lang, "botcard-meeting.caption_someone")
	}
	msg := i18n.T(lang, "botcard-meeting.caption_answer", i18n.Args{"title": title, "speaker": speaker, "heard": c.text, "answer": answer})
	sendCtx, cancelSend := context.WithTimeout(ctx, cardCallTimeout)
	defer cancelSend()
	if _, _, err := sess.client.SendUser(sendCtx, ownerOpenID, botcard.TypeText, botcard.TextContent(msg), "cap-"+captionAskID(recordingID, c.key)[:32]); err != nil {
		sess.svc.logf("meetingbot: sending a caption answer failed recording=%s: %s", recordingID, errCategory(err))
		return
	}
	sess.svc.logf("meetingbot: answered a caption question recording=%s", recordingID)
}

// captionAskID is the question id of caption key in recording (a UUID, the same on every try).
func captionAskID(recordingID, key string) string {
	sum := sha256.Sum256([]byte("persona-caption-ask:" + recordingID + ":" + key))
	sum[6], sum[8] = sum[6]&0x0f|0x40, sum[8]&0x3f|0x80
	h := hex.EncodeToString(sum[:16])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
