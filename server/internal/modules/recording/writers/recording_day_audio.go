package writers

import (
	"errors"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

const (
	// dayAudioTTL preserves the original staging window when the operator does not configure another one.
	dayAudioTTL    = 36 * time.Hour
	minDayAudioTTL = time.Hour
	maxDayAudioTTL = 168 * time.Hour
	dayAudioTTLEnv = "PERSONA_DAY_AUDIO_TTL"
)

// parseDayAudioTTL accepts a Go duration and keeps the staging window inside the supported range. Unset, empty and
// malformed values use the default; a syntactically valid value outside the range is clamped.
func parseDayAudioTTL(raw string) time.Duration {
	ttl := dayAudioTTL
	if raw = strings.TrimSpace(raw); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil {
			ttl = parsed
		}
	}
	return min(max(ttl, minDayAudioTTL), maxDayAudioTTL)
}

func configuredDayAudioTTL() time.Duration { return parseDayAudioTTL(os.Getenv(dayAudioTTLEnv)) }

// PutDayAudio keeps the original result for callers that only reconcile held spans.
func (w *Writers) PutDayAudio(rawID string, from int64, pcm []byte) (held [][2]float64, err error) {
	held, _, err = w.PutDayAudioWithDeadline(rawID, from, pcm)
	return held, err
}

// PutDayAudioWithDeadline also returns the recording's immutable staging deadline. The deadline is available for
// outcome logging even when a later part of the upload fails.
func (w *Writers) PutDayAudioWithDeadline(rawID string, from int64, pcm []byte) (held [][2]float64, until time.Time, err error) {
	held, err = w.putDayAudio(rawID, from, pcm, &until)
	return held, until, err
}

// Day audio is opt-in on the server. It never opens a transcription socket or
// changes the device transcript, meeting gaps, or recap state.
func (w *Writers) putDayAudio(rawID string, from int64, pcm []byte, untilOut *time.Time) (held [][2]float64, err error) {
	if os.Getenv("PERSONA_DAY_AUDIO_STAGING") != "1" {
		return nil, ErrNotHub
	}
	if from < 0 || len(pcm) == 0 || len(pcm)%2 != 0 {
		return nil, ErrBadAudio
	}
	n := int64(len(pcm) / 2)
	if from >= audioMost || n > audioMost-from {
		return nil, ErrAudioFull
	}
	e := w.engine()
	id, rec, day, err := e.audioReader(rawID)
	if err != nil {
		return nil, err
	}
	if !day {
		return nil, ErrNotHub
	}
	st := e.Store
	if st.ReadOnly() {
		return nil, ErrReadOnly
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	st.recFilesMu.RLock()
	defer st.recFilesMu.RUnlock()
	if err := rec.gone(); err != nil {
		return nil, err
	}
	if !st.photosHereLocked(id) {
		return nil, ErrNotFound
	}
	if st.trimmedLocked(id) {
		return nil, ErrTranscriptExpired
	}
	due, err := st.core.DayAudioDeadlineLocked(recordingwire.ID(id))
	if err != nil {
		return nil, err
	}
	now := e.now()
	if due.IsZero() {
		if err := os.MkdirAll(st.audioPath(id), 0o700); err != nil {
			return nil, err
		}
		due = now.UTC().Add(configuredDayAudioTTL())
		deadline := due.Format(time.RFC3339Nano)
		if err := st.writeRecordingFile(st.audioPath(id, recordingwire.DayAudioDeadlineFile), []byte(deadline)); err != nil {
			return nil, err
		}
	}
	if untilOut != nil {
		*untilOut = due
	}
	if !now.Before(due) {
		return nil, ErrTranscriptionFinal
	}
	if err := rec.loadLocked(st, id); err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rec.closeFileLocked()) }()
	for _, m := range rec.missingLocked(from, from+n) {
		if err := rec.putLocked(st, id, m[0], pcm[(m[0]-from)*2:(m[1]-from)*2]); err != nil {
			return nil, err
		}
	}
	if err := rec.syncLocked(st, id); err != nil {
		return nil, err
	}
	return rec.heldLocked(), nil
}

// dayAudioState is the knowledge-base-owned half of staging completion (kb/day_audio_state.go).
type dayAudioState interface {
	SealDayAudioState(id recordingwire.ID, now time.Time) ([][2]float64, recordingwire.AudioStagingMeta, bool, error)
	ReadDayAudioState(id recordingwire.ID, now time.Time) (recordingwire.AudioStagingMeta, error)
}

type dayAudioAckState interface {
	AckDayAudioState(id recordingwire.ID, held [][2]float64, now time.Time) error
}

// SealDayAudio marks a day recording's staged upload complete. The core stores the mark and held spans; only the
// transition to complete emits a metadata change, after its file lock is released.
func (w *Writers) SealDayAudio(rawID string) (held [][2]float64, meta recordingwire.AudioStagingMeta, err error) {
	if os.Getenv("PERSONA_DAY_AUDIO_STAGING") != "1" {
		return nil, recordingwire.AudioStagingMeta{}, ErrNotHub
	}
	e := w.engine()
	id, _, day, err := e.audioReader(rawID)
	if err != nil {
		return nil, recordingwire.AudioStagingMeta{}, err
	}
	if !day {
		return nil, recordingwire.AudioStagingMeta{}, ErrNotHub
	}
	st := e.Store
	if st.ReadOnly() {
		return nil, recordingwire.AudioStagingMeta{}, ErrReadOnly
	}
	core, ok := w.core.(dayAudioState)
	if !ok {
		return nil, recordingwire.AudioStagingMeta{}, errors.New("day audio state is unavailable")
	}
	held, meta, changed, err := core.SealDayAudioState(recordingwire.ID(id), e.now())
	if err != nil {
		return nil, recordingwire.AudioStagingMeta{}, err
	}
	if changed {
		st.notify(KindRecording, id, string(recordingwire.ChangeMetadata))
	}
	return held, meta, nil
}

// AudioStaging reports the active day window's optional upload state. Meetings and closed or expired windows return
// a zero Until so callers omit all day-only fields.
func (w *Writers) AudioStaging(rawID string) (recordingwire.AudioStagingMeta, error) {
	e := w.engine()
	id, _, day, err := e.audioReader(rawID)
	if err != nil || !day {
		return recordingwire.AudioStagingMeta{}, err
	}
	core, ok := w.core.(dayAudioState)
	if !ok {
		return recordingwire.AudioStagingMeta{}, errors.New("day audio state is unavailable")
	}
	return core.ReadDayAudioState(recordingwire.ID(id), e.now())
}

// Refuse reads at the deadline even between retention passes and after restart.
func (e *engine) dayAudioActiveLocked(id string) bool {
	due, err := e.Store.core.DayAudioDeadlineLocked(recordingwire.ID(id))
	return err == nil && e.now().Before(due)
}

// AckRecordingAudio consumes the complete staged snapshot. A concurrent upload changes held and must be read before
// the consumer can close the recording; the core checks that snapshot under the recording-files lock.
func (w *Writers) AckRecordingAudio(rawID string, held [][2]float64) error {
	e := w.engine()
	id, _, day, err := e.audioReader(rawID)
	if err != nil {
		return err
	}
	if !day {
		return recordingwire.ErrNotDayAudio
	}
	st := e.Store
	if st.ReadOnly() {
		return ErrReadOnly
	}
	core, ok := w.core.(dayAudioAckState)
	if !ok {
		return errors.New("day audio state is unavailable")
	}
	return core.AckDayAudioState(recordingwire.ID(id), held, e.now())
}
