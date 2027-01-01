package orcahost

import (
	"net/url"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/journalwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// userWords writes one text of a user row under who wrote it; one that held only Orca's own context makes no item. A
// command run for the chat is no message: a /compact is the notice it is in a transcript, and one Orca ran on its own in a
// quiet chat shows as the compaction it made.
func (w *itemWriter) userWords(body orcart.JournalBody, text string) {
	if c := body.Command; c != nil {
		switch {
		case c.Idle:
			return
		case c.Name == "compact":
			w.notice(transcript.CompactNotice)
			return
		}
	}
	if in := rowInput(body, text); in.Text != "" {
		w.add(proto.Item{Role: "user", Kind: proto.KindText, Text: in.Text, From: in.From, Source: in.Source})
	}
}

// rowInput is one text of a user row as people should read it, and who wrote it. Orca says who on the row (rowWriter),
// and in the text, where another agent's mail, a run or a chat app's message comes in words of Orca's own
// (transcript.ReadOrcaInput takes them off). Either is enough: the words are the owner's only when both leave them so.
// Of two that name someone else the row's stands, as it is a field and no wording, unless all it says is that it was
// not the owner.
func rowInput(body orcart.JournalBody, text string) proto.Item {
	in, _ := transcript.ReadOrcaInput(text)
	from, source := rowWriter(body)
	known := in.From != "" || in.Source != nil
	switch {
	case source != nil && (source.Kind == proto.SourceScheduledTask || !known):
		in.From, in.Source = "", source
	case from != "" && (from != transcript.FromSession || !known):
		in.From, in.Source = from, nil
	}
	return in
}

// userImage writes one user image-ref block as a lazy KindImage item under the row's provenance. A path already listed
// in an <attached_images> block on the same row is skipped so the picture does not show twice.
func (w *itemWriter) userImage(body orcart.JournalBody, block orcart.JournalBlock) {
	if c := body.Command; c != nil && (c.Idle || c.Name == "compact") {
		return
	}
	if attached := userAttachedPhotos(body); len(attached) > 0 {
		if p := blockLocalPath(block); p != "" && attached[p] {
			return
		}
		if p := strings.TrimSpace(block.Path); p != "" && attached[p] {
			return
		}
	}
	from, source := rowProvenance(body)
	w.add(proto.Item{
		Role:   "user",
		Kind:   proto.KindImage,
		Image:  &proto.Image{Mime: imageBlockMime(block), Lazy: true},
		From:   from,
		Source: source,
	})
	if w.images != nil && !w.muted && len(w.items) > 0 {
		w.images[w.items[len(w.items)-1].ID] = block
	}
}

// rowProvenance combines the row's metadata marks (rowWriter) with any Orca envelope in its text blocks so a picture
// sent alongside an envelope (including one with an empty body) carries the same non-owner writer.
func rowProvenance(body orcart.JournalBody) (from string, source *proto.MessageSource) {
	from, source = rowWriter(body)
	if from != "" && from != transcript.FromSession || source != nil && source.Kind == proto.SourceScheduledTask {
		return from, source
	}
	var textFrom string
	var textSource *proto.MessageSource
	hasOwnerText := false
	for _, b := range body.Blocks {
		if b.Type != journalwire.BlockText || strings.TrimSpace(b.Text) == "" {
			continue
		}
		in := rowInput(body, b.Text)
		if in.From == "" && in.Source == nil {
			if in.Text != "" {
				hasOwnerText = true
			}
			continue
		}
		if textSource == nil && in.Source != nil {
			textSource = in.Source
		}
		if textFrom == "" && in.From != "" {
			textFrom = in.From
		}
	}
	if !hasOwnerText {
		if textSource != nil && (source == nil || textSource.Kind == proto.SourceScheduledTask) {
			return "", textSource
		}
		if textFrom != "" && (from == "" || from == transcript.FromSession || source != nil && source.Kind != proto.SourceScheduledTask) {
			return textFrom, nil
		}
	}
	return from, source
}

// userAttachedPhotos returns the local image paths already referenced inside <attached_images> blocks on body.
func userAttachedPhotos(body orcart.JournalBody) map[string]bool {
	var paths map[string]bool
	for _, b := range body.Blocks {
		if b.Type != journalwire.BlockText || !strings.Contains(b.Text, "<attached_images>") {
			continue
		}
		rest := b.Text
		for {
			_, after, ok := strings.Cut(rest, "<attached_images>")
			if !ok {
				break
			}
			inner, next, closed := strings.Cut(after, "</attached_images>")
			if !closed {
				break
			}
			for line := range strings.SplitSeq(inner, "\n") {
				p := strings.TrimSpace(line)
				if after, ok := strings.CutPrefix(p, "path:"); ok {
					p = strings.TrimSpace(after)
				}
				if p != "" {
					if paths == nil {
						paths = map[string]bool{}
					}
					paths[p] = true
				}
			}
			rest = next
		}
	}
	return paths
}

// blockLocalPath returns the local filesystem path referenced by an image-ref block's path or file:// URL.
func blockLocalPath(block orcart.JournalBlock) string {
	if p := strings.TrimSpace(block.Path); p != "" {
		return p
	}
	raw := strings.TrimSpace(block.URL)
	if !strings.HasPrefix(strings.ToLower(raw), "file://") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "file" || u.Path == "" {
		return ""
	}
	return u.Path
}

// imageBlockMime guesses a picture's MIME type from a data: URL or file extension for lazy KindImage placeholders.
func imageBlockMime(block orcart.JournalBlock) string {
	raw := strings.TrimSpace(block.URL)
	if strings.HasPrefix(strings.ToLower(raw), "data:") {
		if header, _, ok := strings.Cut(raw[len("data:"):], ","); ok {
			mime, _, _ := strings.Cut(header, ";")
			mime = strings.ToLower(strings.TrimSpace(mime))
			if strings.HasPrefix(mime, "image/") {
				return mime
			}
		}
	}
	ref := firstOf(block.Path, raw)
	if u, err := url.Parse(ref); err == nil && u.Path != "" {
		ref = u.Path
	}
	switch strings.ToLower(filepath.Ext(ref)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".heic":
		return "image/heic"
	case ".avif":
		return "image/avif"
	case ".bmp":
		return "image/bmp"
	case ".svg":
		return "image/svg+xml"
	default:
		return "image/png"
	}
}

// fromOwner: a user row is a message the owner wrote, a picture without words included. One that held only Orca's
// context is nobody's.
func fromOwner(body orcart.JournalBody) bool {
	hasContent := false
	for _, b := range body.Blocks {
		switch b.Type {
		case journalwire.BlockImage:
			hasContent = true
		case journalwire.BlockText:
			if strings.TrimSpace(b.Text) == "" {
				continue
			}
			in := rowInput(body, b.Text)
			if in.From != "" || in.Source != nil {
				return false
			}
			if in.Text != "" {
				hasContent = true
			}
		}
	}
	if !hasContent {
		return false
	}
	from, source := rowWriter(body)
	return from == "" && source == nil
}

// replyWords is what a message of the agent's says, without Orca's marker for "nothing to say" (transcript.ReadOrcaReply)
// and with inline pages separated as in transcripts (transcript.OrcaVisuals): words when it has any, else the pages'
// names. quiet: the marker is all there is to the message, a picture, page or anything else beside it included.
func replyWords(body orcart.JournalBody) (words string, quiet bool) {
	var parts []string
	marked, more := false, false
	for _, b := range body.Blocks {
		if b.Type != journalwire.BlockText {
			more = true
			continue
		}
		part, pages := transcript.OrcaVisuals(b.Text)
		part, silent := transcript.ReadOrcaReply(part)
		marked = marked || silent && len(pages) == 0
		if part = strings.TrimSpace(part); part != "" {
			parts = append(parts, part)
		} else if len(pages) > 0 {
			parts = append(parts, visualNames(pages))
		}
	}
	return strings.Join(parts, "\n\n"), marked && len(parts) == 0 && !more
}

// visualNames is what a reader of plain words is told of a reply's pages: each page's title, else its file name.
func visualNames(pages []transcript.VisualizationRef) string {
	names := make([]string, len(pages))
	for i, page := range pages {
		names[i] = firstOf(page.Title, page.Path)
	}
	return strings.Join(names, ", ")
}

// rowWriter is who wrote a user row when the owner did not, as Orca marks the row itself: a scheduled task's run, another
// agent, someone in a chat app, or Orca itself (a bot's first prompt, and any origin it adds later). Both are empty for
// the owner's own words, which a chat app can carry too. A marked row is never the owner's, however its words read: a
// line that passes for the owner's can answer an Agent's question and settle a decision
// (docs/assistant/owner-utterances.md). Orca's typedBy says nothing here: it has what Persona sends down as an agent's, and
// a computer of the owner's that is signed in to another Orca account as not their own.
func rowWriter(body orcart.JournalBody) (from string, source *proto.MessageSource) {
	switch {
	case body.AutomationRun != nil || body.Origin == journalwire.OriginAutomation:
		source = &proto.MessageSource{Kind: proto.SourceScheduledTask}
		if run := body.AutomationRun; run != nil {
			source.Title = firstLine(run.Automation.Name)
		}
		return "", source
	case body.From != nil:
		name := ""
		for i, sender := range body.From.Senders {
			if i > 0 && sender.Name != name {
				name = "" // several, in one text
				break
			}
			name = sender.Name
		}
		return firstOf(firstLine(name), transcript.FromSession), nil
	case body.Asker != nil && body.Asker.Role == journalwire.AskerOwner:
		return "", nil
	case body.Asker != nil:
		return firstOf(firstLine(body.Asker.Name), transcript.FromSession), nil
	case body.Origin == journalwire.OriginConnector:
		return transcript.FromSession, nil
	case body.Origin != "":
		return "", &proto.MessageSource{Kind: proto.SourceNotice, Title: proto.EngineNames[proto.EngineOrca]}
	}
	return "", nil
}
