package assistantwire

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

const CardMetadataRoute = "GET /api/v1/interactions/metadata"

// CardMetadata deliberately has no embedded interaction, resolution or open-ended payload.
type CardMetadata struct {
	ID          string        `json:"id"`
	Kind        string        `json:"kind"`
	Status      string        `json:"status"`
	TodoID      string        `json:"todo_id,omitempty"`
	DirectionID string        `json:"direction_id,omitempty"`
	CreatedAt   time.Time     `json:"created_at"`
	ResolvedAt  *time.Time    `json:"resolved_at,omitempty"`
	Attempts    []CardAttempt `json:"attempts"`
}

// Occurrence separates reused runtime IDs even below PostgreSQL timestamp precision.
func (c CardMetadata) Occurrence() string {
	sum := sha256.Sum256([]byte(c.ID + "\x00" + c.CreatedAt.UTC().Format(time.RFC3339Nano)))
	return hex.EncodeToString(sum[:])
}

type CardAttempt struct {
	At        time.Time `json:"at"`
	Channel   string    `json:"channel"`
	Status    string    `json:"status"`
	ErrorCode string    `json:"error_code,omitempty"`
	Devices   int       `json:"devices,omitempty"`
	Kept      int       `json:"kept,omitempty"`
}

type CardMetadataPage struct {
	Interactions []CardMetadata `json:"interactions"`
}

// CardOccurrence is also available on substitute alerts that carry only the card reference.
func (n Notification) CardOccurrence() string {
	if !n.ForCard && n.Interaction != nil && n.Interaction.ID != "" {
		return (CardMetadata{ID: n.Interaction.ID, CreatedAt: n.Interaction.CreatedAt}).Occurrence()
	}
	if n.ForCard && n.CardID != "" && !n.CardCreatedAt.IsZero() {
		return (CardMetadata{ID: n.CardID, CreatedAt: n.CardCreatedAt}).Occurrence()
	}
	return ""
}
