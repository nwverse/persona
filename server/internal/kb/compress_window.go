package kb

import (
	"os"
	"strings"
	"time"
)

// compressWindow is how far one compression reads into a chat's pending messages. One call reads at most
// compressInput bytes of them; a chat that has more (the pacing lets fewer than chat_min_lines long messages wait up to
// chat_min_interval, and a flood can bring more than that between two rounds) is compressed oldest first in as many
// calls as it takes, so every pending message reaches a summary. A window that stopped short leaves rest messages
// pending from until on, and the chat goes on at its next round (Chat.CompressMore). The zero window read them all.
type compressWindow struct {
	until time.Time // where the messages left start: the coverage boundary after this window
	rest  int       // how many messages are left: 0 when the window read every pending one
}

// readPending returns the messages written at or after t (minute precision, as stored), oldest first, at most max
// bytes of them in whole minutes: the window stops before the first minute that does not fit, so the next read starts
// there and reads nothing twice. A first minute longer than max on its own is kept cut to its newest max bytes
// (cutTail, as a first compression's long history is), and the next read starts after it. pending is how many of the
// messages are new (Chat.Pending): when the coverage was reopened far back for a late message or a reaction to an old
// one, so that the messages from t hold more than compressBatch beyond the pending ones, the window starts at the
// pending ones (the newest pending messages; as before, the late one far back is not read again) instead of reading
// every message since t again.
func (s *Store) readPending(chatID string, t time.Time, max, pending int) (string, compressWindow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, readErr := s.settleChatLocked(chatID)
	zone := s.chatReadZoneLocked(chatID)
	from := t.In(zone).Format("2006-01-02")
	days, err := s.messageDays(chatID)
	if readErr == nil {
		readErr = err
	}
	type dayGroup struct {
		day string
		minuteGroup
	}
	var groups []dayGroup
	total := 0
	for _, day := range days {
		if day < from {
			continue
		}
		raw, err := os.ReadFile(s.path(KindChat, chatID, "messages", day+".md"))
		if err != nil {
			if readErr == nil {
				readErr = err
			}
			continue
		}
		block := sinceDay(string(raw), day, zone, t)
		for _, g := range minuteGroups(strings.TrimPrefix(block, "## "+day+"\n")) {
			groups = append(groups, dayGroup{day, g})
			total += g.messages
		}
	}
	first := 0
	if pending > 0 && total > pending+compressBatch {
		for left := total; first < len(groups)-1 && left-groups[first].messages >= pending; first++ {
			left -= groups[first].messages
		}
	}
	left := func(from int) int { // the messages from groups[from] on
		n := 0
		for _, g := range groups[from:] {
			n += g.messages
		}
		return n
	}
	var b strings.Builder
	var w compressWindow
	open := ""
	for i, g := range groups[first:] {
		add := g.text
		if g.day != open {
			add = "## " + g.day + "\n" + add
		}
		at, err := time.ParseInLocation("2006-01-02 15:04", g.day+" "+g.minute, zone)
		switch {
		case b.Len()+len(add) <= max || err != nil:
			// fits, or has no time to stop at: an untimed line goes with what it follows
		case b.Len() == 0: // one minute longer than a whole call: its newest part, and the next read starts after it
			b.WriteString(cutTail(add, max))
			w.until = at.Add(time.Minute)
			w.rest = left(first + i + 1)
			if w.rest == 0 {
				w = compressWindow{}
			}
			return b.String(), w, readErr
		default:
			w.until, w.rest = at, left(first+i)
			return b.String(), w, readErr
		}
		b.WriteString(add)
		open = g.day
	}
	return b.String(), w, readErr
}

// minuteGroup is the messages of one day block written in one minute ("HH:MM"), with their continuation lines.
type minuteGroup struct {
	minute   string
	text     string
	messages int
}

// minuteGroups splits a day block's lines (sinceDay, without its "## " line) into its minutes, in order. A message
// line without a time ("- " shorter than a time) goes with the minute before it. Each group is a slice of lines, not a
// copy built line by line (a long paste would be copied again per line).
func minuteGroups(lines string) []minuteGroup {
	var out []minuteGroup
	start := 0
	for at := 0; at < len(lines); {
		end := strings.IndexByte(lines[at:], '\n') + 1
		if end == 0 {
			end = len(lines) - at
		}
		l := lines[at : at+end]
		isMsg := strings.HasPrefix(l, "- ")
		minute := ""
		if isMsg && len(l) >= 7 {
			minute = l[2:7]
		}
		if len(out) == 0 || isMsg && minute != "" && minute != out[len(out)-1].minute {
			if len(out) > 0 {
				out[len(out)-1].text = lines[start:at]
			}
			out = append(out, minuteGroup{minute: minute})
			start = at
		}
		if isMsg {
			out[len(out)-1].messages++
		}
		at += end
	}
	if len(out) > 0 {
		out[len(out)-1].text = lines[start:]
	}
	return out
}
