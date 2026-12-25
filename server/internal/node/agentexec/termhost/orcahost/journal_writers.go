package orcahost

import (
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/journalwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// userWords writes one text of a user row under who wrote it. A command run for the chat is no message: a /compact is
// the notice it is in a transcript, and one Orca ran on its own in a quiet chat shows as the compaction it made.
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
	it := proto.Item{Role: "user", Kind: proto.KindText, Text: text}
	it.From, it.Source = rowWriter(body)
	w.add(it)
}

// rowWriter is who wrote a user row when the owner did not, as Orca marks the row: a scheduled task's run, another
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
