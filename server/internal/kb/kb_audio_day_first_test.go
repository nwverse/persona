package kb

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

func newDayAudioRangeStore(t *testing.T, id string) *Store {
	t.Helper()
	t.Setenv(dayAudioFirstChunkTTLEnv, "")
	st := newAudioRangeTestStoreFor(t, id)
	raw := []byte(`{"kind":"day"}` + "\n")
	if err := os.WriteFile(st.Path(KindRecording, id, "meta.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return st
}

func readDayDeadline(t *testing.T, st *Store, id string) (time.Time, []byte) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(st.dayAudioDir(recordingwire.ID(id)), recordingwire.DayAudioDeadlineFile))
	if err != nil {
		t.Fatal(err)
	}
	due, err := time.Parse(time.RFC3339Nano, string(raw))
	if err != nil {
		t.Fatalf("deadline %q: %v", raw, err)
	}
	return due, raw
}

func TestAudioDayFirstChunkCreatesAndReuses36HourWindow(t *testing.T) {
	st := newDayAudioRangeStore(t, audioRangeTestID)
	id := audioRangeTestID
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)

	state, err := st.AudioPutRangeDayFirstChunk(id, 0, audioPCM(0, 40), now)
	if err != nil {
		t.Fatalf("first chunk: %v", err)
	}
	if len(state.Spans()) != 1 || state.Spans()[0] != [2]int64{0, 40} || state.ConfirmedTo() != 40 {
		t.Fatalf("first chunk state = %+v", state)
	}
	due, marker := readDayDeadline(t, st, id)
	if want := now.Add(36 * time.Hour); !due.Equal(want) {
		t.Fatalf("deadline = %s, want %s", due, want)
	}
	if !state.until.Equal(due) {
		t.Fatalf("PUT state deadline = %s, want %s", state.until, due)
	}

	// A retry/later chunk at a different time never extends the deadline.
	later := now.Add(6 * time.Hour)
	second, err := st.AudioAppendDayFirstChunk(id, 40, audioPCM(40, 10), later)
	if err != nil {
		t.Fatalf("second chunk: %v", err)
	}
	if !second.until.Equal(due) {
		t.Fatalf("later state deadline = %s, want unchanged %s", second.until, due)
	}
	_, again := readDayDeadline(t, st, id)
	if string(again) != string(marker) {
		t.Fatalf("deadline changed from %q to %q", marker, again)
	}

	// The persisted marker also governs a fresh Store/range process.
	reopened, err := NewStore(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.AudioPutRangeDayFirstChunk(id, 50, audioPCM(50, 10), now.Add(12*time.Hour)); err != nil {
		t.Fatalf("write after reopen: %v", err)
	}
	_, afterReopen := readDayDeadline(t, reopened, id)
	if string(afterReopen) != string(marker) {
		t.Fatalf("deadline after reopen changed from %q to %q", marker, afterReopen)
	}
}

func TestAudioDayFirstChunkInjectedClockAcrossCalendar(t *testing.T) {
	tests := []struct {
		name string
		now  time.Time
	}{
		{name: "month boundary in the past", now: time.Date(2026, 11, 30, 23, 30, 0, 0, time.UTC)},
		{name: "far future", now: time.Date(2126, 1, 1, 8, 0, 0, 0, time.UTC)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := newDayAudioRangeStore(t, audioRangeTestID)
			state, err := st.AudioPutRangeDayFirstChunk(audioRangeTestID, 0, audioPCM(0, 40), tc.now)
			if err != nil {
				t.Fatalf("first chunk: %v", err)
			}
			if len(state.Spans()) != 1 || state.Spans()[0] != [2]int64{0, 40} || state.ConfirmedTo() != 40 || state.Final() {
				t.Fatalf("first chunk state = %+v", state)
			}
			due, _ := readDayDeadline(t, st, audioRangeTestID)
			if want := tc.now.Add(dayAudioFirstChunkTTL); !due.Equal(want) {
				t.Fatalf("deadline = %s, want %s", due, want)
			}
		})
	}
}

func TestAudioDayFirstChunkOnlyOptInForEmptyDay(t *testing.T) {
	t.Run("meeting refused", func(t *testing.T) {
		st := newAudioRangeTestStore(t)
		before := time.Now().UTC()
		if _, err := st.AudioAppendDayFirstChunk(audioRangeTestID, 0, audioPCM(0, 10), before); !errors.Is(err, recordingwire.ErrNotHub) {
			t.Fatalf("meeting first chunk = %v, want ErrNotHub", err)
		}
		if _, err := os.Stat(st.audioRangeDir(audioRangeTestID)); !os.IsNotExist(err) {
			t.Fatalf("meeting audio directory was created: %v", err)
		}
		if _, err := os.Stat(filepath.Join(st.dayAudioDir(recordingwire.ID(audioRangeTestID)), recordingwire.DayAudioDeadlineFile)); !os.IsNotExist(err) {
			t.Fatalf("meeting deadline was created: %v", err)
		}
	})

	t.Run("missing recording refused", func(t *testing.T) {
		st, err := NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		_, err = st.AudioAppendDayFirstChunk(audioRangeTestID, 0, audioPCM(0, 10), time.Now())
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing recording = %v, want ErrNotFound", err)
		}
	})

	t.Run("empty body rejected before marker", func(t *testing.T) {
		st := newDayAudioRangeStore(t, audioRangeTestID)
		if _, err := st.AudioPutRangeDayFirstChunk(audioRangeTestID, 0, nil, time.Now()); !errors.Is(err, recordingwire.ErrBadAudio) {
			t.Fatalf("empty first chunk = %v, want ErrBadAudio", err)
		}
		if _, err := os.Stat(st.dayAudioDir(recordingwire.ID(audioRangeTestID))); !os.IsNotExist(err) {
			t.Fatalf("empty upload created day directory: %v", err)
		}
	})
}

func TestAudioDayFirstChunkDoesNotReviveOrExtendOldState(t *testing.T) {
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)

	t.Run("orphan chunks without marker stay fail closed", func(t *testing.T) {
		st := newDayAudioRangeStore(t, audioRangeTestID)
		id := audioRangeTestID
		// The ordinary range path can leave PCM with no day marker. Simulate the
		// crash residue explicitly so no valid deadline is ever created.
		if _, err := st.AudioPutRange(id, 0, audioPCM(0, 20)); err != nil {
			t.Fatal(err)
		}
		chunk := audioChunkBytes(t, st, id, 0)
		if _, err := st.AudioAppendDayFirstChunk(id, 20, audioPCM(20, 10), now); !errors.Is(err, recordingwire.ErrTranscriptionFinal) {
			t.Fatalf("orphan first chunk = %v, want final", err)
		}
		if got := audioChunkBytes(t, st, id, 0); string(got) != string(chunk) {
			t.Fatal("orphan chunk was modified")
		}
		if _, err := os.Stat(filepath.Join(st.dayAudioDir(recordingwire.ID(id)), recordingwire.DayAudioDeadlineFile)); !os.IsNotExist(err) {
			t.Fatalf("orphan state gained a marker: %v", err)
		}
	})

	t.Run("expired marker is not extended", func(t *testing.T) {
		st := newDayAudioRangeStore(t, audioRangeTestID)
		id := audioRangeTestID
		if err := os.MkdirAll(st.dayAudioDir(recordingwire.ID(id)), 0o700); err != nil {
			t.Fatal(err)
		}
		expired := now.Add(-time.Hour).UTC().Format(time.RFC3339Nano)
		markerPath := filepath.Join(st.dayAudioDir(recordingwire.ID(id)), recordingwire.DayAudioDeadlineFile)
		if err := os.WriteFile(markerPath, []byte(expired), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := st.AudioPutRangeDayFirstChunk(id, 0, audioPCM(0, 10), now); !errors.Is(err, recordingwire.ErrTranscriptionFinal) {
			t.Fatalf("expired first chunk = %v, want final", err)
		}
		if got, err := os.ReadFile(markerPath); err != nil || string(got) != expired {
			t.Fatalf("expired marker changed to %q err=%v", got, err)
		}
	})

	t.Run("sealed marker stays closed", func(t *testing.T) {
		st := newDayAudioRangeStore(t, audioRangeTestID)
		id := audioRangeTestID
		if _, err := st.AudioPutRangeDayFirstChunk(id, 0, audioPCM(0, 20), now); err != nil {
			t.Fatal(err)
		}
		if err := st.closeDayAudioLocked(recordingwire.ID(id)); err != nil {
			t.Fatal(err)
		}
		// close removes PCM and leaves "closed"; the range authority must refuse
		// before recreating chunks or replacing the marker.
		if _, err := st.AudioAppendDayFirstChunk(id, 20, audioPCM(20, 10), now.Add(time.Hour)); !errors.Is(err, recordingwire.ErrTranscriptionFinal) {
			t.Fatalf("sealed first chunk = %v, want final", err)
		}
		if got, err := os.ReadFile(filepath.Join(st.dayAudioDir(recordingwire.ID(id)), recordingwire.DayAudioDeadlineFile)); err != nil || string(got) != "closed" {
			t.Fatalf("closed marker = %q err=%v", got, err)
		}
	})
}

func TestParseDayAudioFirstChunkTTL(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want time.Duration
	}{
		{name: "unset", raw: "", want: 36 * time.Hour},
		{name: "blank", raw: "   ", want: 36 * time.Hour},
		{name: "malformed", raw: "thirty-six hours", want: 36 * time.Hour},
		{name: "valid", raw: "72h", want: 72 * time.Hour},
		{name: "whitespace", raw: " 72h\n", want: 72 * time.Hour},
		{name: "minimum accepted", raw: "1h", want: time.Hour},
		{name: "maximum accepted", raw: "168h", want: 168 * time.Hour},
		{name: "below minimum clamped", raw: "59m", want: time.Hour},
		{name: "zero clamped", raw: "0s", want: time.Hour},
		{name: "negative clamped", raw: "-2h", want: time.Hour},
		{name: "above maximum clamped", raw: "169h", want: 168 * time.Hour},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseDayAudioFirstChunkTTL(tc.raw); got != tc.want {
				t.Fatalf("parseDayAudioFirstChunkTTL(%q) = %s, want %s", tc.raw, got, tc.want)
			}
		})
	}
}

func TestAudioDayFirstChunkConfiguredTTLIsUsedOnce(t *testing.T) {
	st := newDayAudioRangeStore(t, audioRangeTestID)
	t.Setenv(dayAudioFirstChunkTTLEnv, "72h")
	id := audioRangeTestID
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	state, err := st.AudioPutRangeDayFirstChunk(id, 0, audioPCM(0, 20), now)
	if err != nil {
		t.Fatalf("first chunk: %v", err)
	}
	want := now.Add(72 * time.Hour)
	if !state.until.Equal(want) {
		t.Fatalf("state deadline = %s, want %s", state.until, want)
	}
	due, marker := readDayDeadline(t, st, id)
	if !due.Equal(want) {
		t.Fatalf("marker deadline = %s, want %s", due, want)
	}

	// Changing the operator value after the window exists neither moves nor
	// re-creates it, including for a duplicate/later first-chunk request.
	t.Setenv(dayAudioFirstChunkTTLEnv, "1h")
	second, err := st.AudioPutRangeDayFirstChunk(id, 0, audioPCM(0, 20), now.Add(6*time.Hour))
	if err != nil {
		t.Fatalf("duplicate chunk: %v", err)
	}
	if !second.until.Equal(want) {
		t.Fatalf("duplicate state deadline = %s, want unchanged %s", second.until, want)
	}
	_, after := readDayDeadline(t, st, id)
	if string(after) != string(marker) {
		t.Fatalf("configured TTL changed existing marker: %q -> %q", marker, after)
	}
}

func TestAudioDayFirstChunkAtDeadlineIsRejectedWithoutExtension(t *testing.T) {
	st := newDayAudioRangeStore(t, audioRangeTestID)
	id := audioRangeTestID
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	if err := os.MkdirAll(st.dayAudioDir(recordingwire.ID(id)), 0o700); err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(st.dayAudioDir(recordingwire.ID(id)), recordingwire.DayAudioDeadlineFile)
	raw := now.UTC().Format(time.RFC3339Nano)
	if err := os.WriteFile(markerPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AudioPutRangeDayFirstChunk(id, 0, audioPCM(0, 10), now); !errors.Is(err, recordingwire.ErrTranscriptionFinal) {
		t.Fatalf("write at deadline = %v, want final", err)
	}
	if got, err := os.ReadFile(markerPath); err != nil || string(got) != raw {
		t.Fatalf("deadline marker changed to %q err=%v", got, err)
	}
}

// TestAudioDayFirstChunkSyncFaultKeepsDeadline proves a durability failure is
// not acknowledged and does not lose or restart the staging window: the marker
// is written with the first chunk before PCM sync, survives the error, and a
// retry at a later time reuses it byte-for-byte.
func TestAudioDayFirstChunkSyncFaultKeepsDeadline(t *testing.T) {
	st := newDayAudioRangeStore(t, audioRangeTestID)
	id := audioRangeTestID
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	pcmFault := errors.New("injected pcm sync fault")
	st.audioRangeSyncPCM = func(*os.File) error { return pcmFault }
	if _, err := st.AudioPutRangeDayFirstChunk(id, 0, audioPCM(0, 20), now); !errors.Is(err, pcmFault) {
		t.Fatalf("first chunk with sync fault = %v, want %v", err, pcmFault)
	}
	due, marker := readDayDeadline(t, st, id)
	if want := now.Add(36 * time.Hour); !due.Equal(want) {
		t.Fatalf("deadline after failed sync = %s, want %s", due, want)
	}
	st.audioRangeSyncPCM = nil
	if _, err := st.AudioPutRangeDayFirstChunk(id, 0, audioPCM(0, 20), now.Add(9*time.Hour)); err != nil {
		t.Fatalf("retry after fault cleared: %v", err)
	}
	_, after := readDayDeadline(t, st, id)
	if string(after) != string(marker) {
		t.Fatalf("retry restarted deadline: %q -> %q", marker, after)
	}
}
