package transcript

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// Orca (docs/integrations/orca.md "What Orca writes around a message") gives an agent it runs as a chat every message
// in one text with its own words around it: context in front (a bot's other chats, its open items, a memory file that
// changed, new rules), a line saying that no person sent it, another agent's mail, or a chat app's message between
// markers. Pieces are set apart by a blank line, now and then by one line break.
//
// Read as typed, all of it was the owner's bubble. Here the context is taken off, a run is a scheduled task's
// (Item.Source), a mail its sender's (Item.From), Orca's own prompts and an update of a bot's items a notice, and a chat
// app's message the words between its markers, under the writer's name when that is not the owner.
//
// Two rules decide every doubt: nothing the owner typed is hidden, and nothing Orca wrote is shown as typed by them. So
// an envelope that does not read to its end stays as written, and context that has no end mark (new rules, SOUL.md: any
// text at all) is not cut off by a guess. It is kept whole, in a notice the apps fold (orcaLine.kept), up to the next
// thing Orca marks; when nothing marked follows, the message cannot be told from it and stays in there.

// OrcaInput is a user line of an Orca chat as people should read it.
type OrcaInput struct {
	Text   string               // the words, Orca's own context taken off; "" when the line held nothing else
	From   string               // who wrote them when not the owner (Item.From)
	Source *proto.MessageSource // an automated input's source; nil for a person's words
}

// orcaTitle is the name on a notice Orca itself wrote.
const orcaTitle = "Orca"

func orcaScheduled() *proto.MessageSource {
	return &proto.MessageSource{Kind: proto.SourceScheduledTask}
}

func orcaNotice() *proto.MessageSource {
	return &proto.MessageSource{Kind: proto.SourceNotice, Title: orcaTitle}
}

// ReadOrcaInput reads a user line of a chat Orca runs. false: it holds none of Orca's envelopes, or one that does not
// read to its end, and the text is as typed. Mails delivered together come as one text here, under their sender's name
// when it is one; a transcript shows them apart (orcaItems).
func ReadOrcaInput(text string) (OrcaInput, bool) {
	line, ok := readOrcaLine(text)
	if !ok {
		return OrcaInput{Text: text}, false
	}
	if len(line.said) == 0 {
		if line.kept != "" {
			return OrcaInput{Text: line.kept, Source: orcaNotice()}, true
		}
		return OrcaInput{}, true
	}
	in := line.said[0]
	for _, next := range line.said[1:] {
		in.Text += "\n\n" + next.Text
		if in.Source != nil && next.Source == nil {
			in.Source, in.From = nil, next.From // an agent's words beside an update of the items
		} else if next.Source == nil && next.From != in.From {
			in.From = FromSession
		}
	}
	return in, true
}

// orcaNoReply is what an agent of an Orca chat answers when it has nothing to say.
const orcaNoReply = "NO_REPLY"

// ReadOrcaReply is an agent's reply in a chat Orca runs without Orca's marker for "nothing to say", as Orca reads it:
// silent when the marker, repeated or not, is all there is (words is "" then), else the words, without the lines at
// their start and end that hold only the marker. A marker inside the words is part of them.
func ReadOrcaReply(text string) (words string, silent bool) {
	if !strings.Contains(text, orcaNoReply) {
		return text, false
	}
	lines := strings.Split(text, "\n")
	lo, hi := 0, len(lines)
	for i := 0; i < len(lines); i++ {
		if orcaMarkerLine(lines[i]) {
			lo = i + 1
		} else if strings.TrimSpace(lines[i]) != "" {
			break
		}
	}
	for i := len(lines) - 1; i >= lo; i-- {
		if orcaMarkerLine(lines[i]) {
			hi = i
		} else if strings.TrimSpace(lines[i]) != "" {
			break
		}
	}
	if lo == 0 && hi == len(lines) {
		return text, false
	}
	words = strings.TrimSpace(strings.Join(lines[lo:hi], "\n"))
	return words, words == ""
}

// orcaMarkerLine: a line that says NO_REPLY and nothing else, with what Orca lets stand on it: emphasis and closing
// punctuation, or up to sixteen characters written onto it ("NO_REPLY。"). NO_REPLY_X is another name.
func orcaMarkerLine(line string) bool {
	rest, ok := strings.CutPrefix(strings.TrimLeft(strings.TrimSpace(line), "`*_"), orcaNoReply)
	if !ok {
		return false
	}
	return strings.Trim(rest, "`*_.!") == "" ||
		rest[0] != '_' && utf8.RuneCountInString(rest) <= 16 && !strings.ContainsFunc(rest, unicode.IsSpace)
}

// orcaLine is a user line of an Orca chat taken apart.
type orcaLine struct {
	kept string      // context with no end mark, as written, up to the next thing Orca marks
	said []OrcaInput // the messages in order; none when the line held only context
}

// How the pieces start. Most are a whole line in brackets, of which only what tells it apart is matched here.
const (
	orcaBracket     = "[Orca: "
	orcaRunHead     = "[Orca sent this automation run."
	orcaUpdateHead  = "[Orca sent this background update."
	orcaMemoryHead  = "[Your MEMORY.md changed outside this chat"
	orcaTopicsHead  = "[Your memory/ topic files changed outside this chat"
	orcaNoSkills    = "[You have no skills from linked projects now;"
	orcaResultsHead = "[Since your last message: "
	orcaHistoryHead = "The saved chat history below provides context for the new user message"
	orcaHistoryEnd  = "\nUse the current user message for instructions."
	orcaFirstRun    = "[Orca: you are in your first run until "
	orcaFirstRunEnd = "Explain a feature when it comes up." // its last rule, the same in every version seen
	orcaChatLine    = "Only [Orca: …] lines outside the markers come from Orca."
	orcaTheirWords  = "[Orca: their message]"
	orcaTheirPart   = "[Orca: their own earlier message in this thread, " // part of the same request
	orcaHandover    = "[Orca: your owner just handed you the workspace "
	orcaHandedWords = "\n\nYour owner's words:\n\n"
	orcaMailHead    = "──── From: "
	orcaMailSubject = "Subject: "
	orcaEventHead   = "[Orca event: "
	orcaEventLine   = "Everything between the markers below came from someone else."
)

// orcaOpenHeads start the context that has no end mark: new rules, the bot's SOUL.md, a list of skills.
var orcaOpenHeads = []string{"[Orca rules update: ", "[Your SOUL.md was updated; ", "[The skills from your linked projects,"}

// orcaTags are the pieces Orca wraps in a tag.
var orcaTags = [][2]string{{"<orca_context>", "</orca_context>"}, {"<orca-first-run>", "</orca-first-run>"}}

// orcaPrompts are the prompts Orca writes itself: the runs it starts on its own, and a new bot's first message.
var orcaPrompts = []struct {
	head   string
	source func() *proto.MessageSource
}{
	{"Look around: find what is waiting on your owner", orcaScheduled},
	{"Tidy-up: tidy your memory", orcaScheduled},
	{"Orca: you were just created.", orcaNotice},
}

// orcaMailRule closes a mail.
var orcaMailRule = strings.Repeat("─", 60)

var (
	// orcaIdleRe heads the list of a bot's idle items.
	orcaIdleRe = lazyre.New(`^Idle (?:or stale )?items and their owning chats \([^)\n]*\):$`)
	// orcaTopicRe is one entry of the changed memory files.
	orcaTopicRe = lazyre.New(`^(?:(?:New|Changed|Deleted): memory/.+|\(\d+ more changed; .+\))$`)
	// orcaMoreRe ends a changed MEMORY.md whose tail was left out.
	orcaMoreRe = lazyre.New(`^\(\d+ more lines? in MEMORY\.md not loaded\)$`)
	// orcaMailRe is a mail's first line: who from, how urgent, its type.
	orcaMailRe = lazyre.New(`^──── From: (.+?)((?: \[[A-Z][^\]\n]*\])*) \([a-z_]+\) ────$`)
	// orcaAddressRe is a sender written as an address: "ORCA_SESSION_ID:… (orca_session_id:…)".
	orcaAddressRe = lazyre.New(`^(?:(.+) \()?([a-z_]+[:_][^\s()]+)\)?$`)
	// orcaChatRe is a chat app's first line: the app and who wrote.
	orcaChatRe = lazyre.New(`^\[Orca: (.+?) · .+? · from (.+)\]$`)
	// orcaUserRe is a writer as a chat app names them: an id with a name, a name with an id, or an id alone.
	orcaUserRe = lazyre.New(`^(?:<[@#][^|>]*\|([^>]+)>|(.*?) ?\(?<[@#][^>]*>\)?)$`)
	// orcaTeammateRe names the people a shared bot's chat, or one message in it, is from.
	orcaTeammateRe = lazyre.New(`^\[Orca: this (?:chat|message) is (?:for |from )?("(?:[^"\\]|\\.)*"(?:, "(?:[^"\\]|\\.)*")*)(?:'s)?, (?:a teammate|teammates) `)
	// orcaSentRe says when a message was sent, in front of each when several are delivered as one.
	orcaSentRe = lazyre.New(`(?m)^\[Orca: sent \d{4}-\d\d-\d\dT[\d:.]+Z(?:, [^\]\n]+ before it reached you)?\]\n`)
	// orcaCheckRe is the notice of waiting mail Orca gives an agent in place of the mail itself.
	orcaCheckRe = lazyre.New("^You have \\d+ (?:new )?orchestration messages?\\b[^\n]*`[^`\n]* orchestration check\\b[^`\n]*`[^\n]*$")
	// orcaEventRe is the first line of the event that started a run, orcaEventNoteRe one for the agent under it, and
	// orcaTimeRe the last line of a run a wait started.
	orcaEventRe     = lazyre.New(`^\[Orca event: (.+) · \d{4}-\d\d-\d\dT[\d:.]+Z\]$`)
	orcaEventNoteRe = lazyre.New("^(?:\\[Orca: this came from [^\n]*\\]|Slack channel [^\n]*|(?:Run )?`orca [^\n]*|Google account [^\n]*|The whole call is in [^\n]*|This is (?:a sample call|the hook's first real call)[^\n]*)$")
	orcaTimeRe      = lazyre.New(`^\[Orca: (?:it is|the deadline|nothing you were waiting for came) [^\n]*\d{4}-\d\d-\d\dT[\d:.]+Z\b[^\n]*(?:the time you were asked to act at|before the event you were waiting for|the wait's only run)\b[^\n]*\]$`)
	// orcaMailActionRe is a line under a mail's words for the agent's command line.
	orcaMailActionRe = lazyre.New(`^\[(?:Reply: |To give this worker more work: |To start more work on |To start a new worker: |To answer its sender: |Its follow-up |This worker was started for item |For your information: )[^\n]*\]$`)
	// orcaMailNoteRe is a line on top of a mail's words that says what the agent may do with it.
	orcaMailNoteRe = lazyre.New(`^\[(?:Inspection only: |Use only the supported legacy action |This bounded recovery replay |Supported action: )[^\n]*\]$`)
	// orcaItemCheckRe is what Orca tells the bot at the end of an update of its items.
	orcaItemCheckRe = lazyre.New("\\n\\nCheck with `[^`\\n]*item show [^`\\n]*` before acting: [^\\n]*$")
	// orcaChatNoteRe is a line Orca adds under a chat app's message.
	orcaChatNoteRe = lazyre.New(`^(?:\[Orca: [^\n]*\]|They (?:wrote this in a thread|mentioned you with no|@mentioned you:)[^\n]*|For the rest of the thread, [^\n]*|Couldn't read the [^\n]*|Skipped attachments from [^\n]*|This message is a merged-forwarded conversation, [^\n]*)$`)
)

// orcaMarked reads data between markers at the start of s: a line of three or more "<", the data, and a line of as many
// ">", more than the data has anywhere. rest starts on the line after it.
func orcaMarked(s string) (data, rest string, ok bool) {
	n := len(s) - len(strings.TrimLeft(s, "<"))
	if n < 3 || n >= len(s) || s[n] != '\n' {
		return "", "", false
	}
	end := "\n" + strings.Repeat(">", n)
	i := strings.Index(s[n:], end)
	if i < 0 {
		return "", "", false
	}
	rest = s[n+i+len(end):]
	if rest != "" && rest[0] != '\n' {
		return "", "", false
	}
	if i > 0 {
		data = s[n+1 : n+i]
	}
	return data, strings.TrimPrefix(rest, "\n"), true
}

// orcaUnmarked is text with the marker lines around its data taken off.
func orcaUnmarked(text string) string {
	if !strings.Contains(text, "<<<\n") {
		return text
	}
	var b strings.Builder
	for s := text; s != ""; {
		if data, rest, ok := orcaMarked(s); ok {
			b.WriteString(data + "\n")
			s = rest
			continue
		}
		line, rest, _ := strings.Cut(s, "\n")
		b.WriteString(line + "\n")
		s = rest
	}
	return strings.TrimRight(b.String(), "\n")
}

// orcaKind is what a piece at the start of a line is.
type orcaKind int

const (
	orcaNone    orcaKind = iota // none of the pieces around a message: it starts here
	orcaContext                 // context that ends where its marks say
	orcaRun                     // a schedule or an event sent what follows
	orcaUpdate                  // Orca itself sent what follows
	orcaOpen                    // context with no end mark
)

// orcaPiece reads the piece at the start of s: what it is, and what comes after it.
func orcaPiece(s string) (rest string, kind orcaKind) {
	if s == "" || s[0] != '[' && s[0] != '<' && s[0] != 'I' && s[0] != 'T' {
		return s, orcaNone
	}
	head, after, _ := strings.Cut(s, "\n")
	bracket := strings.HasSuffix(head, "]")
	for _, open := range orcaOpenHeads {
		if bracket && strings.HasPrefix(head, open) {
			return after, orcaOpen
		}
	}
	switch {
	case strings.HasPrefix(head, orcaBracket):
		if strings.HasPrefix(head, orcaHandover) || orcaChatHead(head, after) {
			return s, orcaNone // the message itself
		}
		if strings.HasPrefix(head, orcaFirstRun) { // a list of rules, before Orca 1.4.322 wrapped them in a tag
			_, rest, ok := strings.Cut(after, orcaFirstRunEnd)
			if ok && (rest == "" || rest[0] == '\n') {
				return rest, orcaContext
			}
			return after, orcaOpen
		}
		if strings.HasPrefix(after, "<<<") {
			_, rest, ok := orcaMarked(after)
			if ok && !bracket { // the bracket closes after the data: "[Orca: …:", the data, "…]"
				var last string
				last, rest, _ = strings.Cut(rest, "\n")
				ok = strings.HasSuffix(last, "]")
			}
			if ok {
				return rest, orcaContext
			}
			return s, orcaNone
		}
		if bracket {
			return after, orcaContext
		}
	case bracket && strings.HasPrefix(head, orcaRunHead):
		return after, orcaRun
	case bracket && strings.HasPrefix(head, orcaUpdateHead):
		return after, orcaUpdate
	case bracket && strings.HasPrefix(head, orcaNoSkills):
		return after, orcaContext
	case bracket && strings.HasPrefix(head, orcaMemoryHead):
		rest, ok := orcaChanges(after)
		if !ok {
			return s, orcaNone
		}
		if more, next, _ := strings.Cut(strings.TrimPrefix(rest, "\n"), "\n"); orcaMoreRe.MatchString(more) {
			rest = next
		}
		return rest, orcaContext
	case bracket && strings.HasPrefix(head, orcaTopicsHead):
		rest := after
		for {
			entry, next, _ := strings.Cut(rest, "\n")
			if !orcaTopicRe.MatchString(entry) {
				return rest, orcaContext
			}
			changed, ok := orcaChanges(next)
			if !ok {
				return s, orcaNone
			}
			rest = changed
		}
	case strings.HasPrefix(head, orcaResultsHead):
		// The results of runs since the owner's last message, a line each; the last one closes the bracket.
		last, rest := head, after
		for strings.HasPrefix(rest, "- ") || strings.HasPrefix(rest, "+") {
			last, rest, _ = strings.Cut(rest, "\n")
		}
		if last != head && strings.HasSuffix(last, "]") {
			return rest, orcaContext
		}
	case orcaIdleRe.MatchString(head):
		if _, rest, ok := orcaMarked(after); ok {
			return rest, orcaContext
		}
	case strings.HasPrefix(head, orcaHistoryHead):
		if _, rest, ok := strings.Cut(after, orcaHistoryEnd); ok && (rest == "" || rest[0] == '\n') {
			return rest, orcaContext
		}
	}
	for _, tag := range orcaTags {
		if strings.HasPrefix(s, tag[0]) {
			if _, rest, ok := strings.Cut(s, tag[1]); ok {
				return rest, orcaContext
			}
		}
	}
	return s, orcaNone
}

// orcaChanges takes what was added to and removed from a memory file off the start of s, when it has any.
func orcaChanges(s string) (rest string, ok bool) {
	for _, head := range []string{"Added:\n", "Removed:\n"} {
		after, found := strings.CutPrefix(s, head)
		if !found {
			continue
		}
		if _, s, ok = orcaMarked(after); !ok {
			return "", false
		}
	}
	return s, true
}

// orcaMayStart: s can start a piece or a message of Orca's: the cheap test before anything is read.
func orcaMayStart(s string) bool {
	if s == "" {
		return false
	}
	switch s[0] {
	case '[':
		return strings.HasPrefix(s, "[Orca") || strings.HasPrefix(s, "[Your ") || strings.HasPrefix(s, "[The skills ") ||
			strings.HasPrefix(s, orcaNoSkills) || strings.HasPrefix(s, orcaResultsHead)
	case '<':
		return strings.HasPrefix(s, "<orca")
	case 'I':
		return strings.HasPrefix(s, "Idle ")
	case 'T':
		return strings.HasPrefix(s, orcaHistoryHead) || strings.HasPrefix(s, "Tidy-up: ")
	case 'L':
		return strings.HasPrefix(s, "Look around: ")
	case 'O':
		return strings.HasPrefix(s, "Orca: ")
	case 'Y':
		return strings.HasPrefix(s, "You have ")
	}
	return strings.HasPrefix(s, orcaMailHead)
}

// readOrcaLine takes a user line apart; false for one that holds nothing of Orca's.
func readOrcaLine(text string) (orcaLine, bool) {
	s := strings.TrimSpace(text)
	if !orcaMayStart(s) {
		// A run whose prompt comes first: what started it is under it, and before Orca 1.4.314 nothing in front said so.
		if words, run := orcaRunWords(s); run {
			return orcaLine{said: []OrcaInput{{Text: words, Source: orcaScheduled()}}}, true
		}
		return orcaLine{}, false
	}
	return orcaRest(s, OrcaInput{})
}

// orcaResumeMost bounds how many places after context with no end mark are tried for the next thing Orca marks.
const orcaResumeMost = 64

// orcaRest reads s from a piece or a message on; from is who sent the message, as far as the pieces before said. false:
// s starts with neither, or with one that does not read to its end.
func orcaRest(s string, from OrcaInput) (orcaLine, bool) {
	read, sent := false, false
	for {
		s = strings.TrimSpace(s)
		rest, kind := orcaPiece(s)
		if kind == orcaNone {
			break
		}
		switch kind {
		case orcaRun:
			from.Source = orcaScheduled()
		case orcaUpdate:
			from.Source = orcaNotice()
		case orcaContext:
			head, _, _ := strings.Cut(s, "\n")
			if m := orcaTeammateRe.FindStringSubmatch(head); m != nil {
				from.From = orcaQuotedNames(m[1])
			}
			sent = sent || orcaSentRe.MatchString(head+"\n")
		case orcaOpen:
			return orcaAfterOpen(s, rest, from), true
		}
		s, read = rest, true
	}
	if s == "" {
		return orcaLine{}, read
	}
	if said, ok := orcaMessages(s); ok {
		if from.Source != nil && len(said) == 1 && said[0].Source == nil && said[0].From == "" {
			said[0].Source = from.Source
		}
		return orcaLine{said: said}, true
	}
	if !read {
		return orcaLine{}, false
	}
	words, run := orcaRunWords(s)
	if run && from.Source == nil {
		from.Source = orcaScheduled()
	}
	if sent {
		words = strings.TrimSpace(orcaSentRe.ReplaceAllString(words, ""))
	}
	if from.Text = words; from.Source != nil {
		from.From = "" // no person sent it
	}
	return orcaLine{said: []OrcaInput{from}}, true
}

// orcaAfterOpen reads s, which starts with context that has no end mark, its head before rest. The context ends at the
// latest where the next thing Orca marks starts; what no mark bounds stays with it. When no person sent the line, all of
// it is the run's: there is no one's words to mistake.
func orcaAfterOpen(s, rest string, from OrcaInput) orcaLine {
	tries := 0
	for at := len(s) - len(rest); at < len(s) && tries < orcaResumeMost; {
		if next := s[at:]; orcaResumes(next) {
			tries++
			if line, ok := orcaRest(next, from); ok {
				line.kept = strings.TrimSpace(strings.TrimSpace(s[:at]) + "\n\n" + line.kept)
				return line
			}
		}
		i := strings.IndexByte(s[at:], '\n')
		if i < 0 {
			break
		}
		at += i + 1
	}
	if from.Source != nil {
		from.From, from.Text = "", s
		return orcaLine{said: []OrcaInput{from}}
	}
	return orcaLine{kept: s}
}

// orcaKnownBrackets are the bracketed lines that end context with no end mark. Any other may be part of its text.
var orcaKnownBrackets = lazyre.New(`^\[Orca: (?:your (?:MEMORY\.md|other chats|live work|items|topic files|owner just handed)|no other chats|you have no live work|you are in your first run|Items? \d|if you asked your owner|this (?:chat|message|conversation)|Worker status|\d+ messages, oldest first)`)

// orcaResumes: a line of context with no end mark where something Orca marks may start.
func orcaResumes(s string) bool {
	if !orcaMayStart(s) {
		return false
	}
	head, after, _ := strings.Cut(s, "\n")
	return !strings.HasPrefix(head, orcaBracket) || orcaKnownBrackets.MatchString(head) || orcaChatHead(head, after)
}

// orcaMessages reads s as messages Orca wrapped, or a prompt of its own; false for any other text.
func orcaMessages(s string) ([]OrcaInput, bool) {
	head, after, _ := strings.Cut(s, "\n")
	switch {
	case strings.HasPrefix(s, orcaMailHead):
		return orcaMails(s)
	case orcaChatHead(head, after):
		in, ok := orcaChat(head, after)
		return in, ok
	case strings.HasPrefix(s, orcaHandover):
		if _, words, ok := strings.Cut(s, orcaHandedWords); ok {
			return []OrcaInput{{Text: strings.TrimSpace(words)}}, true
		}
		return []OrcaInput{{Text: s, Source: orcaNotice()}}, true
	case orcaCheckRe.MatchString(s):
		return []OrcaInput{{Text: s, Source: orcaNotice()}}, true
	}
	for _, p := range orcaPrompts {
		if strings.HasPrefix(s, p.head) {
			return []OrcaInput{{Text: s, Source: p.source()}}, true
		}
	}
	return nil, false
}

// orcaRunWords is a run's prompt without what Orca wrote under it: the time a wait was for (left out) and the event that
// started the run, in plain lines. run is false when nothing of the kind is there, and words is s.
func orcaRunWords(s string) (words string, run bool) {
	if !strings.HasSuffix(s, "]") && !strings.HasSuffix(s, ">>>") {
		return s, false
	}
	if i := strings.LastIndexByte(s, '\n'); orcaTimeRe.MatchString(s[i+1:]) {
		s, run = strings.TrimSpace(s[:i+1]), true
	}
	for at := 0; at < len(s); {
		i := strings.Index(s[at:], orcaEventHead)
		if i < 0 {
			break
		}
		if i += at; i == 0 || strings.HasSuffix(s[:i], "\n\n") {
			if event, ok := orcaEvent(s[i:]); ok {
				return strings.TrimSpace(strings.TrimSpace(s[:i]) + "\n\n" + event), true
			}
		}
		at = i + len(orcaEventHead)
	}
	return s, run
}

// orcaEvent reads what started a run, to the end of s: what happened, then what it was about, someone else's words
// between markers. Orca's lines to the agent are left out.
func orcaEvent(s string) (string, bool) {
	head, rest, _ := strings.Cut(s, "\n")
	m := orcaEventRe.FindStringSubmatch(head)
	if m == nil {
		return "", false
	}
	for rest != "" {
		line, after, _ := strings.Cut(rest, "\n")
		if strings.HasPrefix(line, orcaEventLine) {
			data, end, ok := orcaMarked(after)
			return m[1] + "\n" + strings.TrimSpace(data), ok && end == ""
		}
		if !orcaEventNoteRe.MatchString(line) {
			return "", false
		}
		rest = after
	}
	return m[1], true
}

// orcaQuotedNames is a list of names as Orca quotes them, without the quotes.
func orcaQuotedNames(list string) string {
	var names []string
	if json.Unmarshal([]byte("["+list+"]"), &names) != nil {
		return FromSession
	}
	return oneLine(strings.Join(names, ", "), noteTitleLen)
}

// ---- a chat app's message ----

// orcaChatHead: head and the line after it open a message from a chat app.
func orcaChatHead(head, after string) bool {
	return strings.HasPrefix(after, orcaChatLine) && orcaChatRe.MatchString(head)
}

// orcaChat reads a chat app's message after its first line: a line on how the markers work, then lines in brackets,
// each naming what the markers under it hold, and Orca's notes after a blank line. The person's own words are shown;
// the thread around them, the times and the notes are the agent's context.
func orcaChat(head, after string) ([]OrcaInput, bool) {
	_, rest, _ := strings.Cut(after, "\n")
	var words, other []string
	for rest != "" {
		line, next, _ := strings.Cut(rest, "\n")
		if line == "" {
			for note := range strings.SplitSeq(next, "\n") {
				if note != "" && !orcaChatNoteRe.MatchString(note) {
					return nil, false
				}
			}
			break
		}
		if !strings.HasPrefix(line, orcaBracket) || !strings.HasSuffix(line, "]") {
			return nil, false
		}
		if !strings.HasPrefix(next, "<<<") { // a file they sent, the time it was sent
			if !orcaSentRe.MatchString(line + "\n") {
				other = append(other, line[len(orcaBracket):len(line)-1])
			}
			rest = next
			continue
		}
		data, end, ok := orcaMarked(next)
		if !ok {
			return nil, false
		}
		if data = strings.TrimSpace(data); data != "" && (line == orcaTheirWords || strings.HasPrefix(line, orcaTheirPart)) {
			words = append(words, data)
		}
		rest = end
	}
	if len(words) == 0 {
		words = other // nothing but a file: its line is all there is to show
	}
	if len(words) == 0 {
		return nil, true
	}
	return []OrcaInput{{Text: strings.Join(words, "\n\n"), From: orcaWriter(orcaChatRe.FindStringSubmatch(head))}}, true
}

// orcaWriter is who wrote a chat app's message (orcaChatRe's match): "" for the owner, the bot that wrote it for
// someone, else the person's name, and the app's when it gives none.
func orcaWriter(m []string) string {
	app, who := m[1], m[2]
	if _, bot, ok := strings.Cut(who, " · written for them by their Orca bot "); ok {
		who, _, _ = strings.Cut(bot, ", so the words")
	} else if strings.HasSuffix(who, " (your owner)") {
		return ""
	} else {
		who, _, _ = strings.Cut(who, ", ")
	}
	if id := orcaUserRe.FindStringSubmatch(who); id != nil {
		who = id[1] + id[2]
	}
	who = oneLine(strings.TrimPrefix(who, "@"), noteTitleLen)
	if who == "" || who == "someone" {
		return app
	}
	return who
}

// ---- another agent's mail ----

// orcaMails reads s as the mails it is made of, a blank line between them and Orca's notes after the last; false when
// it holds anything else. A mail's words can quote a whole mail, rule and all: the first rule that leaves something
// readable after it closes a mail.
func orcaMails(s string) ([]OrcaInput, bool) {
	type rule struct{ start, end int }
	var rules []rule
	for at := 0; ; {
		i := strings.Index(s[at:], "\n"+orcaMailRule)
		if i < 0 {
			break
		}
		start := at + i + 1
		at = start + len(orcaMailRule)
		if at == len(s) || s[at] == '\n' {
			rules = append(rules, rule{start, at})
		}
	}
	// From the last rule back: whether what follows one reads to the end.
	closes := make([]bool, len(rules))
	later := false
	for i := len(rules) - 1; i >= 0; i-- {
		tail := strings.TrimLeft(s[rules[i].end:], "\n")
		closes[i] = orcaMailEnd(tail) || later && orcaMailStarts(tail)
		later = later || closes[i]
	}
	var out []OrcaInput
	for at, i := 0, 0; i < len(rules); i++ {
		if rules[i].start < at || !closes[i] {
			continue
		}
		if !orcaMailStarts(s[at:]) {
			return nil, false
		}
		if in := orcaMail(s[at:rules[i].start]); in.Text != "" {
			out = append(out, in)
		}
		if at = rules[i].end; orcaMailEnd(strings.TrimLeft(s[at:], "\n")) {
			return out, true
		}
		at = len(s) - len(strings.TrimLeft(s[at:], "\n"))
	}
	return nil, false
}

// orcaMailStarts: s starts with a mail's first line and its subject.
func orcaMailStarts(s string) bool {
	head, after, _ := strings.Cut(s, "\n")
	return strings.HasPrefix(after, orcaMailSubject) && strings.HasPrefix(head, orcaMailHead) && orcaMailRe.MatchString(head)
}

// orcaMailEnd: s, what is left after a mail, is nothing but Orca's notes on mail.
func orcaMailEnd(s string) bool {
	for line := range strings.SplitSeq(s, "\n") {
		if line != "" && !(strings.HasSuffix(line, "]") && (strings.HasPrefix(line, "[Agent mail. ") || strings.HasPrefix(line, orcaBracket))) {
			return false
		}
	}
	return true
}

// orcaMail reads one mail up to its closing rule: its subject and words, without the lines for the agent's command
// line around them. Mail Orca sends itself (an update of the bot's items) is a notice.
func orcaMail(s string) OrcaInput {
	head, rest, _ := strings.Cut(s, "\n")
	subject, body, _ := strings.Cut(rest, "\n")
	subject = strings.TrimSpace(strings.TrimPrefix(subject, orcaMailSubject))
	for {
		note, next, _ := strings.Cut(body, "\n")
		if !orcaMailNoteRe.MatchString(note) {
			break
		}
		body = next
	}
	body = strings.TrimSpace(body)
	for {
		i := strings.LastIndexByte(body, '\n')
		if !orcaMailActionRe.MatchString(body[i+1:]) {
			break
		}
		body = strings.TrimSpace(body[:i+1])
	}
	name, own := orcaSender(orcaMailRe.FindStringSubmatch(head)[1])
	if i := strings.LastIndex("\n"+body, "\n[Payload: "); i >= 0 && strings.HasSuffix(body, "]") {
		if payload := body[i+len("[Payload: ") : len(body)-1]; json.Valid([]byte(payload)) {
			body = strings.TrimSpace(body[:i])
			if name == "" {
				name = orcaPayloadSender(payload)
			}
		}
	}
	if own {
		if i := orcaItemCheckRe.FindStringIndex(body); i != nil {
			body = body[:i[0]]
		}
		return OrcaInput{Text: strings.TrimSpace(subject + "\n\n" + orcaUnmarked(body)), Source: orcaNotice()}
	}
	if name == "" {
		name = FromSession
	}
	return OrcaInput{Text: strings.TrimSpace(subject + "\n\n" + body), From: name}
}

// orcaSender is the name on a mail, "" when it is only an address (a session, a worker, a run). own: Orca itself
// sent it (orca:items, orca:automations…).
func orcaSender(who string) (name string, own bool) {
	m := orcaAddressRe.FindStringSubmatch(who)
	if m == nil {
		return oneLine(who, noteTitleLen), false
	}
	if strings.HasPrefix(m[2], "orca:") {
		return "", true
	}
	if strings.EqualFold(m[1], m[2]) {
		return "", false
	}
	return oneLine(m[1], noteTitleLen), false
}

// orcaPayloadSender is the bot a mail between bots says it is from, "" for any other mail.
func orcaPayloadSender(payload string) string {
	type party struct {
		From any `json:"from"`
	}
	var p struct {
		Request party `json:"botRequest"`
		Answer  party `json:"botAnswer"`
	}
	if json.Unmarshal([]byte(payload), &p) != nil {
		return ""
	}
	for _, from := range []any{p.Request.From, p.Answer.From} {
		if name, ok := from.(string); ok && strings.TrimSpace(name) != "" {
			return oneLine(name, noteTitleLen)
		}
	}
	return ""
}
