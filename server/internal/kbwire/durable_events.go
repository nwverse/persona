package kbwire

import (
	"errors"
	"time"
)

// These references describe Core-owned, retained archive revisions. The
// connector's SourceRef remains the provenance of a connector item.
type (
	SourceID       string
	SourceRevision string
	SourceEpoch    string
	ArchiveChatID  string
	SourceEventID  string
	EventStreamID  string
	EventPosition  int64
	EventConsumer  string
)

// DurableSourceRef locates the archived material at a particular revision.
// A day is an archive segment in the zone used when the event was committed;
// an empty day refers to the chat's source metadata. Digest verifies the
// actual retained bytes (or the source-owned metadata fields).
type DurableSourceRef struct {
	SourceID       SourceID       `json:"source_id"`
	SourceRevision SourceRevision `json:"source_revision"`
	SourceEpoch    SourceEpoch    `json:"source_epoch"`
	ChatID         ArchiveChatID  `json:"chat_id"`
	Day            string         `json:"day,omitempty"`
	Digest         string         `json:"digest"`
	ObservedAt     time.Time      `json:"observed_at"`
}

func (r DurableSourceRef) Equal(other DurableSourceRef) bool {
	return r.SourceID == other.SourceID && r.SourceRevision == other.SourceRevision && r.SourceEpoch == other.SourceEpoch &&
		r.ChatID == other.ChatID && r.Day == other.Day && r.Digest == other.Digest && r.ObservedAt.Equal(other.ObservedAt)
}

type SourceEventKind string

const (
	SourceCommitted SourceEventKind = "source_committed"
	SourceUpdated   SourceEventKind = "source_updated"
)

// DurableEvent is the reference-only receipt of a committed archive revision.
// Its EventID is also the idempotency key. Stream and Position are assigned
// after the archive commit, before a manager may publish the event.
type DurableEvent struct {
	StreamID   EventStreamID      `json:"stream_id"`
	Position   EventPosition      `json:"position"`
	EventID    SourceEventID      `json:"event_id"`
	Kind       SourceEventKind    `json:"kind"`
	SourceRefs []DurableSourceRef `json:"source_refs"`
	ObservedAt time.Time          `json:"observed_at"`
}

type SourceAvailability string

const (
	SourceAvailable   SourceAvailability = "available"
	SourceUnavailable SourceAvailability = "unavailable"
	SourceSuperseded  SourceAvailability = "superseded"
	SourceUnverified  SourceAvailability = "unverified"
)

const SourceEventPageMost = 128

var ErrSourceEventGap = errors.New("source event gap requires reconciliation")
