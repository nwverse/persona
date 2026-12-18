package writers

import (
	"errors"
	"os"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

const dayAudioTTL = 36 * time.Hour

// Day audio is opt-in on the server. It never opens a transcription socket or
// changes the device transcript, meeting gaps, or recap state.
func (w *Writers) PutDayAudio(rawID string, from int64, pcm []byte) (held [][2]float64, err error) {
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
		deadline := now.UTC().Add(dayAudioTTL).Format(time.RFC3339Nano)
		if err := st.writeRecordingFile(st.audioPath(id, recordingwire.DayAudioDeadlineFile), []byte(deadline)); err != nil {
			return nil, err
		}
	} else if !now.Before(due) {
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

// SealDayAudio marks a day recording's staged upload complete. It is idempotent: the first seal keeps its timestamp,
// and only that transition emits a metadata change. A late missing sample clears the mark in putLocked, so the
// uploader can seal again after sending it.
func (w *Writers) SealDayAudio(rawID string) (held [][2]float64, meta recordingwire.AudioStagingMeta, err error) {
	if os.Getenv("PERSONA_DAY_AUDIO_STAGING") != "1" {
		return nil, recordingwire.AudioStagingMeta{}, ErrNotHub
	}
	e := w.engine()
	id, rec, day, err := e.audioReader(rawID)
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
	changed := false
	err = func() error {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		st.recFilesMu.RLock()
		defer st.recFilesMu.RUnlock()
		if err := rec.gone(); err != nil {
			return err
		}
		if !st.photosHereLocked(id) {
			return ErrNotFound
		}
		if st.trimmedLocked(id) {
			return ErrTranscriptExpired
		}
		due, err := st.core.DayAudioDeadlineLocked(recordingwire.ID(id))
		if err != nil {
			return err
		}
		now := e.now()
		if due.IsZero() {
			return recordingwire.ErrNoDayAudio
		}
		if !now.Before(due) {
			return ErrTranscriptionFinal
		}
		if err := rec.loadLocked(st, id); err != nil {
			return err
		}
		if len(rec.chunks) == 0 {
			return recordingwire.ErrNoDayAudio
		}
		if !rec.uploadComplete {
			rec.uploadComplete = true
			rec.sealedAt = now.UTC()
			rec.dirty = true
			changed = true
		} else if rec.sealedAt.IsZero() { // repair a damaged index without emitting a second change
			rec.sealedAt = now.UTC()
			rec.dirty = true
		}
		if err := rec.syncLocked(st, id); err != nil {
			return err
		}
		held = rec.heldLocked()
		meta = recordingwire.AudioStagingMeta{UploadComplete: true, SealedAt: rec.sealedAt, Until: due}
		return nil
	}()
	if err != nil {
		return nil, recordingwire.AudioStagingMeta{}, err
	}
	if changed {
		st.notify(KindRecording, id, string(recordingwire.ChangeMetadata))
	}
	return held, meta, nil
}

// AudioStaging reports the active day window's optional upload state. Meetings, missing windows, closed audio and
// expired windows return a zero Until so callers omit all day-only fields.
func (w *Writers) AudioStaging(rawID string) (recordingwire.AudioStagingMeta, error) {
	e := w.engine()
	id, rec, day, err := e.audioReader(rawID)
	if err != nil {
		return recordingwire.AudioStagingMeta{}, err
	}
	if !day {
		return recordingwire.AudioStagingMeta{}, nil
	}
	st := e.Store
	rec.mu.Lock()
	defer rec.mu.Unlock()
	st.recFilesMu.RLock()
	defer st.recFilesMu.RUnlock()
	if rec.gone() != nil {
		return recordingwire.AudioStagingMeta{}, nil
	}
	due, err := st.core.DayAudioDeadlineLocked(recordingwire.ID(id))
	if err != nil || due.IsZero() || !e.now().Before(due) {
		return recordingwire.AudioStagingMeta{}, err
	}
	if err := rec.loadLocked(st, id); err != nil {
		return recordingwire.AudioStagingMeta{}, err
	}
	return recordingwire.AudioStagingMeta{UploadComplete: rec.uploadComplete, SealedAt: rec.sealedAt, Until: due}, nil
}

// Refuse reads at the deadline even between retention passes and after restart.
func (e *engine) dayAudioActiveLocked(id string) bool {
	due, err := e.Store.core.DayAudioDeadlineLocked(recordingwire.ID(id))
	return err == nil && e.now().Before(due)
}

// AckRecordingAudio consumes the complete staged snapshot. A concurrent upload
// changes held and must be read before the consumer can close the recording.
func (w *Writers) AckRecordingAudio(rawID string, held [][2]float64) error {
	e := w.engine()
	id, rec, day, err := e.audioReader(rawID)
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
	rec.mu.Lock()
	defer rec.mu.Unlock()
	st.recFilesMu.Lock()
	defer st.recFilesMu.Unlock()
	due, err := st.core.DayAudioDeadlineLocked(recordingwire.ID(id))
	if err != nil {
		return err
	}
	if due.IsZero() {
		return recordingwire.ErrNoDayAudio
	}
	if e.now().Before(due) {
		if err := rec.loadLocked(st, id); err != nil {
			return err
		}
		if len(held) == 0 || !slices.Equal(held, rec.heldLocked()) {
			return recordingwire.ErrAudioChanged
		}
	}
	return st.core.CloseDayAudioLocked(recordingwire.ID(id))
}
