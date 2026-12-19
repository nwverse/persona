package agysubagent

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// The background task messages Antigravity writes: into a conversation's transcript as system messages, and into its
// message files, one per message. A task's end ("Task id "<conversation>/task-N" finished …"), a task's message to
// its conversation ("[Message] timestamp=… sender=…") and a restart notice say what became of its background tasks.

var (
	taskName    = lazyre.New(`^task-[0-9]+$`)
	taskEnd     = lazyre.New(`(?i)\bTask id "([^"\n]+)" (?:was )?(finished|failed|canceled|cancelled|killed|stopped)\b`)
	taskMessage = lazyre.New(`(?m)^[ \t]*\[Message\] timestamp=(\S+) sender=(\S+) priority=\S+ content=([\s\S]*)`)
)

// messageRead: a message file is read up to this many bytes (its sender and first words are at the start).
const messageRead = 4 << 10

// IsTaskName says whether name is a background task's name as agy gives it (task-N).
func IsTaskName(name string) bool { return taskName.MatchString(name) }

// TaskEndIn and TaskMessageIn look for their patterns only in content holding the literal text every match has.
// Neither pattern starts with a literal, so the regexp engine tries one at every byte of every system message, a
// fifth of what parsing a transcript cost. TaskEndIn's match is the task id and how it ended; TaskMessageIn's the
// message's timestamp, sender and content.
func TaskEndIn(content string) []string {
	// `Task id "` in any case: it has `d "` or `D "`.
	if !strings.Contains(content, `d "`) && !strings.Contains(content, `D "`) {
		return nil
	}
	return taskEnd.FindStringSubmatch(content)
}

func TaskMessageIn(content string) []string {
	if !strings.Contains(content, "[Message] timestamp=") {
		return nil
	}
	return taskMessage.FindStringSubmatch(content)
}

// TaskEndedContent reports whether a task message's content announces that the task has ended: finished, failed,
// canceled, killed or stopped, the ends the transcript's task list knows too (TaskEndIn). Only the first line is
// checked so command output after a newline cannot match.
func TaskEndedContent(content string) bool {
	if !strings.HasPrefix(content, "Task id ") {
		return false
	}
	line, _, _ := strings.Cut(content, "\n")
	return TaskEndIn(line) != nil
}

// ReadTaskMessage reads one message file of conversation: the task whose end it reports (from <conversation>/task-N,
// "Task id … finished" or "Task id … was canceled"), or the time of a restart notice (from system,
// "… stopped due to server restart"). ok is false for a file that could not be read or is not complete yet.
func ReadTaskMessage(path, conversation string) (task string, restart time.Time, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", time.Time{}, false
	}
	defer f.Close()
	head := make([]byte, messageRead)
	k, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", time.Time{}, false
	}
	head = head[:k]
	if k == 0 {
		return "", time.Time{}, false
	}
	if k < messageRead && !bytes.HasSuffix(bytes.TrimSpace(head), []byte{'}'}) {
		return "", time.Time{}, false
	}
	sender := messageField(head, "sender")
	content := messageField(head, "content")
	switch {
	case strings.HasPrefix(sender, conversation+"/") && TaskEndedContent(content):
		if name := strings.TrimPrefix(sender, conversation+"/"); IsTaskName(name) {
			task = name
		}
	case sender == "system" && strings.Contains(content, "stopped due to server restart"):
		if t, err := time.Parse(time.RFC3339Nano, messageField(head, "timestamp")); err == nil {
			restart = t
		}
	}
	return task, restart, true
}

// messageField is a string field of a message file's first bytes, read up to the cut when the file is longer: its
// sender, timestamp and the start of its content come before the rest of a long output.
func messageField(head []byte, name string) string {
	key := []byte(`"` + name + `":`)
	i := bytes.Index(head, key)
	if i < 0 {
		return ""
	}
	rest := bytes.TrimLeft(head[i+len(key):], " ")
	if len(rest) == 0 || rest[0] != '"' {
		return ""
	}
	var b strings.Builder
	for j := 1; j < len(rest); j++ {
		c := rest[j]
		switch {
		case c == '"':
			return b.String()
		case c == '\\' && j+1 < len(rest):
			j++
			switch rest[j] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			default:
				b.WriteByte(rest[j]) // \" \\ \/ as themselves; \u escapes are kept as written, never needed here
			}
		default:
			b.WriteByte(c)
		}
	}
	return b.String() // cut at the read's end: what came is enough
}
