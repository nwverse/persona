package livesnapshot

import "github.com/nwverse/persona/server/internal/prompts"

// ApplyLiveOverrides populates the live snapshot's deduplicated ToneCard and DirectionNotes
// override sections (including explicit cleared notices when a previously configured tone card
// or direction note is empty) so removals supersede frozen opening instructions even after a
// node restart resets the per-conversation snapshot diff baseline.
func ApplyLiveOverrides(c *prompts.AssistantContext, background, cleanRound, toneCarries bool, toneBlock, toneOwner string, hasDirection, notesActive bool, notes prompts.DirectionNotes) {
	c.ToneCard = toneOwner
	if background || cleanRound {
		return
	}
	c.ToneCardCleared = toneCarries && toneBlock == "" && toneOwner == ""
	if c.Leader || hasDirection {
		if c.Leader || notesActive {
			c.DirectionNotes = prompts.RenderDirectionNotes(notes)
		}
		c.DirectionNotesCleared = c.DirectionNotes == ""
	}
}
