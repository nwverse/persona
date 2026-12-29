package tuisubmit

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// QueuePath keeps print-mode rewrites out of the interactive bridge's
// lifetime lock, replay scan and acknowledgement history.
func QueuePath(path string) string {
	if path == "" {
		return ""
	}
	return path + ".queue"
}

type queueOriginal struct {
	Text   string
	Images []proto.Image
}

func queueFile(path string) bool {
	if path == "" {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && st.Size() > 2 // An empty journal contains [] or no records.
}

// DecorateQueueNotice projects a stable warning independently of exit
// errors. A report acknowledgement says nothing about the owner seeing it.
func DecorateQueueNotice(path string, s *proto.Session) {
	if s.TurnError != "" && s.TurnErrorKind != "delivery_unknown" {
		return
	}
	path = QueuePath(path)
	if !queueFile(path) {
		return
	}
	// Never publish the tentative snapshot while a rewrite is in flight.
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	lock, err := lockTUIInputs(ctx, path+".lock")
	if err != nil {
		return
	}
	defer lock.Close()
	inputs, err := readTUIInputs(path)
	if err != nil {
		return
	}
	if text := queueNotice(inputs, i18n.Default); text != "" {
		s.TurnError, s.TurnErrorKind = text, "delivery_unknown"
	}
}

func queueNotice(inputs []tuiPendingInput, lang i18n.Lang) string {
	var labels []string
	urgent := false
	for _, in := range inputs {
		var original queueOriginal
		if in.QueuePosition == 0 || json.Unmarshal(in.Line, &original) != nil {
			continue
		}
		text := strings.Join(strings.Fields(original.Text), " ")
		if r := []rune(text); len(r) > 48 {
			text = string(r[:48]) + "…"
		}
		if len(original.Images) > 0 {
			text = strings.TrimSpace(text + " " + i18n.T(lang, "hub-send.queue_photo"))
		}
		labels = append(labels, fmt.Sprintf("%d. %s", in.QueuePosition, text))
		urgent = urgent || in.UrgentAccepted
	}
	if len(labels) == 0 {
		return ""
	}
	args := i18n.Args{"items": strings.Join(labels, " · ")}
	if urgent {
		return i18n.T(lang, "hub-send.queue_urgent_accepted", args)
	}
	return i18n.T(lang, "hub-send.queue_unconfirmed", args)
}

// ResolveQueueNotice runs only after an owner's send succeeds. Prefer the
// original delivery ID. A fresh send can resolve a unique exact draft,
// including an image-only input. Ambiguous matches remain visible.
func ResolveQueueNotice(path, owner, text string, images []proto.Image) {
	path = QueuePath(path)
	if owner == "" || !queueFile(path) {
		return
	}
	j, err := OpenInputJournal(path)
	if err != nil {
		return
	}
	defer j.Close()
	match := -1
	for i, in := range j.inputs {
		if in.QueuePosition == 0 || len(in.Line) == 0 {
			continue
		}
		if in.ID == owner {
			match = i
			break
		}
		var original queueOriginal
		if json.Unmarshal(in.Line, &original) == nil && text == original.Text && slices.Equal(images, original.Images) {
			if match == -1 {
				match = i
			} else {
				match = -2
			}
		}
	}
	if match >= 0 {
		j.inputs[match].Line = nil
		// A failed cleanup leaves the warning visible. Keep outstanding receipts.
		_ = j.save(j.inputs)
	}
}
