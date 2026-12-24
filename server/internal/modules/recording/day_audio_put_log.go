package recording

import (
	"fmt"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
)

// dayAudioPutLog is the entire privacy-safe metadata of one day-audio PUT. It deliberately has no error text, path,
// request body or transcript field.
type dayAudioPutLog struct {
	recordingID string
	fromSample  int64
	bodyBytes   int
	heldSpans   int
	status      int
	errorCode   string
	audioUntil  string
}

func newDayAudioPutLog(id string, bodyBytes int) *dayAudioPutLog {
	prefix := id
	if len(prefix) > 8 {
		prefix = prefix[:8]
	}
	if prefix == "" {
		prefix = "-"
	}
	return &dayAudioPutLog{recordingID: prefix, fromSample: -1, bodyBytes: bodyBytes}
}

// wrap records the actual HTTP status and stable error code while preserving the host's own error noting and
// language lookup through Unwrap.
func (l *dayAudioPutLog) wrap(w http.ResponseWriter) http.ResponseWriter {
	return &dayAudioPutWriter{ResponseWriter: w, entry: l}
}

func (l *dayAudioPutLog) line() string {
	code := l.errorCode
	if code == "" {
		if l.status >= 200 && l.status < 300 {
			code = "ok"
		} else {
			code = "unreported"
		}
	}
	until := l.audioUntil
	if until == "" {
		until = "-"
	}
	return fmt.Sprintf("day_audio_put recording_id=%s from_sample=%d body_bytes=%d held_spans_count=%d status=%d error_code=%s audio_until=%s",
		l.recordingID, l.fromSample, l.bodyBytes, l.heldSpans, l.status, code, until)
}

type dayAudioPutWriter struct {
	http.ResponseWriter
	entry *dayAudioPutLog
}

func (w *dayAudioPutWriter) WriteHeader(status int) {
	w.entry.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *dayAudioPutWriter) Write(p []byte) (int, error) {
	if w.entry.status == 0 {
		w.entry.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func (w *dayAudioPutWriter) NoteError(status int, body map[string]any) {
	w.entry.status = status
	if code, ok := body["code"].(string); ok {
		w.entry.errorCode = code
	}
	apierr.NoteError(w.ResponseWriter, status, body)
}

func (w *dayAudioPutWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func dayAudioUntilRFC3339(until time.Time) string {
	if until.IsZero() {
		return ""
	}
	return until.UTC().Format(time.RFC3339Nano)
}
