package meetingbook

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type sessionAuxTestLocker struct {
	mu        sync.Mutex
	afterLock func()
}

func (l *sessionAuxTestLocker) Lock() {
	l.mu.Lock()
	if l.afterLock != nil {
		l.afterLock()
	}
}
func (l *sessionAuxTestLocker) Unlock() { l.mu.Unlock() }

type sessionAuxTestCore struct {
	dir       string
	id        recordingwire.ID
	files     *sessionAuxTestLocker
	deleted   bool
	writes    int
	notifies  int
	meetingCh int
}

func (c *sessionAuxTestCore) Recording(recordingwire.ID) (*recordingwire.Recording, bool) {
	return &recordingwire.Recording{ID: c.id}, true
}
func (c *sessionAuxTestCore) Tombstoned(recordingwire.ID) bool { return c.deleted }
func (c *sessionAuxTestCore) ReadOnly() bool                   { return false }
func (c *sessionAuxTestCore) Path(id recordingwire.ID, file recordingwire.File) string {
	return filepath.Join(c.dir, string(id), string(file))
}
func (c *sessionAuxTestCore) Locks() recordingwire.Locks {
	return recordingwire.Locks{Files: c.files, FilesRead: c.files}
}
func (c *sessionAuxTestCore) WriteDurable(path string, data []byte) error {
	c.writes++
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}
func (c *sessionAuxTestCore) Notify(recordingwire.ID, recordingwire.Change) { c.notifies++ }
func (c *sessionAuxTestCore) MeetingChanged(recordingwire.ID, []recordingwire.MeetingPart) {
	c.meetingCh++
}

func TestRecordingAuxWriteRechecksRetentionAfterFilesLock(t *testing.T) {
	const id = recordingwire.ID("0f8fad5b-d9cb-469f-a165-70867728950e")
	tests := []struct {
		name       string
		file       recordingwire.File
		deleted    bool
		wantStatus int
	}{
		{name: "trimmed live", file: recordingwire.FileLive, wantStatus: http.StatusConflict},
		{name: "trimmed hub segments", file: recordingwire.FileHubSegments, wantStatus: http.StatusConflict},
		{name: "trimmed speaker turns", file: recordingwire.FileSpeakerTurns, wantStatus: http.StatusConflict},
		{name: "deleted live", file: recordingwire.FileLive, deleted: true, wantStatus: http.StatusGone},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			core := &sessionAuxTestCore{dir: t.TempDir(), id: id, files: &sessionAuxTestLocker{}}
			core.files.afterLock = func() {
				if tc.deleted {
					core.deleted = true
					return
				}
				meta := core.Path(id, recordingwire.FileMeta)
				if err := os.MkdirAll(filepath.Dir(meta), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(meta, []byte(`{"trimmed_at":"2026-12-22T00:00:00Z"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			handler := NewSessionHandler(nil, func(context.Context) (any, error) { return core, nil })
			body, err := json.Marshal(recordingAuxWriteRequest{
				DomainID: string(id), File: string(tc.file), Data: []byte(`{"late":true}`), CreateOnly: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, RecordingSessionPrefix+"aux/write", bytes.NewReader(body))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("write status = %d, want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.deleted {
				var body struct {
					Error string `json:"error"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Error != "recording_deleted" {
					t.Fatalf("deleted error body = %s (%v), want recording_deleted", rec.Body.String(), err)
				}
			}
			if core.writes != 0 || core.notifies != 0 || core.meetingCh != 0 {
				t.Fatalf("rejected write side effects: writes=%d notifications=%d meeting=%d", core.writes, core.notifies, core.meetingCh)
			}
			if _, err := os.Stat(core.Path(id, tc.file)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("aux file exists after retention rejection: %v", err)
			}
		})
	}
}

func TestRecordingAuxReadRechecksDeletionAfterFilesReadLock(t *testing.T) {
	const id = recordingwire.ID("0f8fad5b-d9cb-469f-a165-70867728950e")
	core := &sessionAuxTestCore{dir: t.TempDir(), id: id, files: &sessionAuxTestLocker{}}
	core.files.afterLock = func() { core.deleted = true }
	handler := NewSessionHandler(nil, func(context.Context) (any, error) { return core, nil })
	body, err := json.Marshal(recordingAuxReadRequest{DomainID: string(id), File: string(recordingwire.FileLive)})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, RecordingSessionPrefix+"aux/read", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("read status = %d, want 410: %s", rec.Code, rec.Body.String())
	}
	var wire struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &wire); err != nil || wire.Error != "recording_deleted" {
		t.Fatalf("error body = %s (%v), want recording_deleted", rec.Body.String(), err)
	}
}

// The notes of an all-day recording's hours are the writer's own file: kept and compared as the others, told to nobody.
func TestRecordingAuxKeepsRecapNotes(t *testing.T) {
	const id = recordingwire.ID("0f8fad5b-d9cb-469f-a165-70867728950e")
	core := &sessionAuxTestCore{dir: t.TempDir(), id: id, files: &sessionAuxTestLocker{}}
	if err := core.WriteDurable(core.Path(id, recordingwire.FileMeta), []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	handler := NewSessionHandler(nil, func(context.Context) (any, error) { return core, nil })
	call := func(path string, body any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, RecordingSessionPrefix+path, bytes.NewReader(raw)))
		return w
	}
	write := recordingAuxWriteRequest{DomainID: string(id), File: string(recordingwire.FileRecapNotes), Data: []byte(`{"chunks":[]}`), CreateOnly: true}
	if w := call("aux/write", write); w.Code != http.StatusOK {
		t.Fatalf("write: %d %s", w.Code, w.Body)
	}
	if w := call("aux/write", write); w.Code != http.StatusConflict {
		t.Errorf("a second first write: %d %s", w.Code, w.Body)
	}
	if w := call("aux/read", recordingAuxReadRequest{DomainID: string(id), File: string(recordingwire.FileRecapNotes)}); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), recordingFileSHA(write.Data)) {
		t.Errorf("read: %d %s", w.Code, w.Body)
	}
	if core.notifies != 0 || core.meetingCh != 0 {
		t.Errorf("told %d and %d times", core.notifies, core.meetingCh)
	}
}

type testRecordingBlobCodec struct {
	aead cipher.AEAD
}

func newTestRecordingBlobCodec(t *testing.T) kb.BlobCodec {
	t.Helper()
	block, err := aes.NewCipher(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	return &testRecordingBlobCodec{aead: aead}
}

func (c *testRecordingBlobCodec) Seal(_ context.Context, scope kb.KeyScope, aad, plaintext []byte) ([]byte, error) {
	nonce := make([]byte, c.aead.NonceSize())
	return c.aead.Seal(nonce, nonce, plaintext, append([]byte(string(scope)+"|"), aad...)), nil
}

func (c *testRecordingBlobCodec) Open(_ context.Context, scope kb.KeyScope, aad, ciphertext []byte) ([]byte, error) {
	ns := c.aead.NonceSize()
	if len(ciphertext) < ns {
		return nil, errors.New("short ciphertext")
	}
	return c.aead.Open(nil, ciphertext[:ns], ciphertext[ns:], append([]byte(string(scope)+"|"), aad...))
}

func TestRecordingAuxWriteSealedTrimmedMetaAndFailClosed(t *testing.T) {
	const id = recordingwire.ID("0f8fad5b-d9cb-469f-a165-70867728950e")
	codec := newTestRecordingBlobCodec(t)
	st, err := kb.NewStoreWithOptions(t.TempDir(), nil, kb.WithBlobCodec(codec, nil))
	if err != nil {
		t.Fatal(err)
	}
	eng := &kb.Engine{
		Store:             st,
		RecordingDaysFunc: func() int { return 7 },
		MinutesDaysFunc:   func() int { return 0 },
	}
	oldStart := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	rec := &kb.Recording{
		ID:        id,
		Title:     "Old Meeting",
		Kind:      kb.RecordingMeeting,
		StartedAt: oldStart,
		Complete:  true,
	}
	core := eng.RecordingCore()
	if err := core.CommitRecording(rec, []kb.RecordingSegment{{Start: 0, End: 3, Text: "hello"}}); err != nil {
		t.Fatal(err)
	}
	// Persist minutes so retention trims (setting trimmed_at) instead of deleting.
	if err := core.WriteDurable(core.Path(id, recordingwire.FileMinutes), []byte(`{"version":1,"title":"Old Meeting"}`)); err != nil {
		t.Fatal(err)
	}
	if err := core.WriteDurable(core.Path(id, recordingwire.FileMinutesMarkdown), []byte("# Old Meeting\n")); err != nil {
		t.Fatal(err)
	}
	eng.PruneRecordings(oldStart.AddDate(0, 0, 30))

	// Confirm meta.json on disk is sealed ciphertext, not plaintext JSON.
	rawMeta, err := os.ReadFile(core.Path(id, recordingwire.FileMeta))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawMeta, []byte("trimmed_at")) {
		t.Fatalf("expected trimmed meta.json to be sealed on disk, got %q", rawMeta)
	}

	handler := NewSessionHandler(nil, func(context.Context) (any, error) { return core, nil })
	for _, file := range []recordingwire.File{recordingwire.FileHubSegments, recordingwire.FileSpeakerTurns} {
		body, err := json.Marshal(recordingAuxWriteRequest{
			DomainID: string(id), File: string(file), Data: []byte(`{"late":true}`), CreateOnly: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, RecordingSessionPrefix+"aux/write", bytes.NewReader(body)))
		if w.Code != http.StatusConflict {
			t.Fatalf("aux/write(%s) on sealed trimmed recording = %d (%s), want 409 Conflict", file, w.Code, w.Body.String())
		}
		if _, err := os.Stat(core.Path(id, file)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("aux file %s must not be created after sealed trim rejection: %v", file, err)
		}
	}

	// Fail closed when raw meta.json is unreadable/non-JSON (e.g. sealed envelope without decoder or corrupted meta).
	plainCore := &sessionAuxTestCore{dir: t.TempDir(), id: id, files: &sessionAuxTestLocker{}}
	if err := plainCore.WriteDurable(plainCore.Path(id, recordingwire.FileMeta), []byte{0xff, 0x00, 0xfe, 0x01}); err != nil {
		t.Fatal(err)
	}
	plainCore.writes = 0
	failClosedHandler := NewSessionHandler(nil, func(context.Context) (any, error) { return plainCore, nil })
	body, err := json.Marshal(recordingAuxWriteRequest{
		DomainID: string(id), File: string(recordingwire.FileHubSegments), Data: []byte(`{"late":true}`), CreateOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	failClosedHandler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, RecordingSessionPrefix+"aux/write", bytes.NewReader(body)))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("aux/write on undecodable meta.json = %d (%s), want 503 Service Unavailable (fail-closed)", w.Code, w.Body.String())
	}
	if plainCore.writes != 0 {
		t.Fatalf("undecodable meta.json must not allow aux write, got writes=%d", plainCore.writes)
	}
}

