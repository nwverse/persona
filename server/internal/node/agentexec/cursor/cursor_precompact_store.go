package cursor

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	preCompactSnapshotsVersion = 1
	PreCompactSnapshotsFile    = "cursor-precompact-snapshots.json"
	preCompactSnapshotsMax     = 128
	preCompactSnapshotsMaxSize = 256 << 10
)

// PreCompactReport is the parsed wire payload of a preCompact cursor.hook request.
type PreCompactReport struct {
	trigger             string
	contextUsagePercent *float64
	contextTokens       int
	contextWindowSize   int
	messageCount        int
	messagesToCompact   int
	isFirstCompaction   *bool
}

// NewPreCompactReport constructs a PreCompactReport value.
func NewPreCompactReport(
	trigger string,
	contextUsagePercent *float64,
	contextTokens, contextWindowSize, messageCount, messagesToCompact int,
	isFirstCompaction *bool,
) PreCompactReport {
	return PreCompactReport{
		trigger:             trigger,
		contextUsagePercent: contextUsagePercent,
		contextTokens:       contextTokens,
		contextWindowSize:   contextWindowSize,
		messageCount:        messageCount,
		messagesToCompact:   messagesToCompact,
		isFirstCompaction:   isFirstCompaction,
	}
}

// HookInput is a validated, parsed cursor.hook socket payload.
type HookInput struct {
	event          string
	conversation   string
	transcriptPath string
	command        string
	preCompact     PreCompactReport
}

func (h HookInput) Event() string                      { return h.event }
func (h HookInput) Conversation() string               { return h.conversation }
func (h HookInput) TranscriptPath() string             { return h.transcriptPath }
func (h HookInput) Command() string                    { return h.command }
func (h HookInput) IsPreCompact() bool                 { return h.event == nodeclient.CursorEventPreCompact }
func (h HookInput) PreCompactReport() PreCompactReport { return h.preCompact }

// ParseHookInput validates and parses a raw cursor.hook JSON input payload.
func ParseHookInput(raw json.RawMessage) (HookInput, bool) {
	var rep struct { // nodeclient.CursorReportJSON
		Event               string   `json:"event"`
		Conversation        string   `json:"conversation"`
		TranscriptPath      string   `json:"transcript_path"`
		Command             string   `json:"command"`
		Trigger             string   `json:"trigger"`
		ContextUsagePercent *float64 `json:"context_usage_percent"`
		ContextTokens       int      `json:"context_tokens"`
		ContextWindowSize   int      `json:"context_window_size"`
		MessageCount        int      `json:"message_count"`
		MessagesToCompact   int      `json:"messages_to_compact"`
		IsFirstCompaction   *bool    `json:"is_first_compaction"`
	}
	if len(raw) > cursorReportBytes || json.Unmarshal(raw, &rep) != nil || !cursorUUID.MatchString(rep.Conversation) {
		return HookInput{}, false
	}
	canonEvent, known := nodeclient.CanonicalCursorEvent(rep.Event)
	if !known {
		return HookInput{}, false
	}
	return HookInput{
		event:          canonEvent,
		conversation:   strings.ToLower(rep.Conversation),
		transcriptPath: rep.TranscriptPath,
		command:        rep.Command,
		preCompact: PreCompactReport{
			trigger:             rep.Trigger,
			contextUsagePercent: rep.ContextUsagePercent,
			contextTokens:       rep.ContextTokens,
			contextWindowSize:   rep.ContextWindowSize,
			messageCount:        rep.MessageCount,
			messagesToCompact:   rep.MessagesToCompact,
			isFirstCompaction:   rep.IsFirstCompaction,
		},
	}, true
}

type preCompactDiskRecord struct {
	ConversationID      string    `json:"conversation_id"`
	Trigger             string    `json:"trigger,omitempty"`
	ContextUsagePercent float64   `json:"context_usage_percent,omitempty"`
	ContextTokens       int       `json:"context_tokens,omitempty"`
	ContextWindowSize   int       `json:"context_window_size,omitempty"`
	MessageCount        int       `json:"message_count,omitempty"`
	MessagesToCompact   int       `json:"messages_to_compact,omitempty"`
	IsFirstCompaction   bool      `json:"is_first_compaction,omitempty"`
	Compactions         int       `json:"compactions,omitempty"`
	CalibrationRatio    float64   `json:"calibration_ratio,omitempty"`
	ObservedAt          time.Time `json:"observed_at"`
}

func (r preCompactDiskRecord) toSnapshot() PreCompactSnapshot {
	return NewPreCompactSnapshot(
		r.ConversationID,
		r.Trigger,
		r.ContextUsagePercent,
		r.ContextTokens,
		r.ContextWindowSize,
		r.MessageCount,
		r.MessagesToCompact,
		r.IsFirstCompaction,
		r.Compactions,
		r.CalibrationRatio,
		r.ObservedAt,
	)
}

type preCompactDiskFile struct {
	Version   int                    `json:"version"`
	Snapshots []preCompactDiskRecord `json:"snapshots"`
}

// PreCompactStore holds node-level PreCompact snapshots keyed by lowercase conversation UUID,
// backed by a lightweight JSON file under <node-dir>/run/cursor-precompact-snapshots.json.
type PreCompactStore struct {
	mu        sync.Mutex
	loaded    bool
	loadedFor string
	byConv    map[string]preCompactDiskRecord
	persistMu sync.Mutex
}

func (s *PreCompactStore) ensureLoadedLocked(path string) {
	if s.loaded && s.loadedFor == path {
		return
	}
	s.loaded = true
	s.loadedFor = path
	if s.byConv == nil {
		s.byConv = make(map[string]preCompactDiskRecord)
	}
	if path == "" {
		return
	}
	st, err := os.Stat(path)
	if err != nil || st.IsDir() || st.Size() == 0 || st.Size() > preCompactSnapshotsMaxSize {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var file preCompactDiskFile
	if json.Unmarshal(raw, &file) != nil || file.Version != preCompactSnapshotsVersion {
		return
	}
	for _, snap := range file.Snapshots {
		conv := strings.ToLower(strings.TrimSpace(snap.ConversationID))
		if !cursorUUID.MatchString(conv) {
			continue
		}
		snap.ConversationID = conv
		if _, exists := s.byConv[conv]; !exists {
			s.byConv[conv] = snap
		}
	}
}

// Get returns the latest PreCompact snapshot for conv (loading from disk lazily if needed).
func (s *PreCompactStore) Get(path, conv string) (PreCompactSnapshot, bool) {
	conv = strings.ToLower(strings.TrimSpace(conv))
	if !cursorUUID.MatchString(conv) {
		return PreCompactSnapshot{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked(path)
	rec, ok := s.byConv[conv]
	if !ok {
		return PreCompactSnapshot{}, false
	}
	return rec.toSnapshot(), true
}

// Record stores a PreCompact observation by conversation UUID, persists it atomically, and
// forwards it to bridge (if non-nil) for live calibration and early-warning reset.
func (s *PreCompactStore) Record(path, conv string, rep PreCompactReport, now time.Time, bridge *ACPBridge) PreCompactSnapshot {
	conv = strings.ToLower(strings.TrimSpace(conv))
	s.mu.Lock()
	s.ensureLoadedLocked(path)
	prev := s.byConv[conv]
	rec := preCompactDiskRecord{
		ConversationID:    conv,
		Trigger:           rep.trigger,
		ContextTokens:     rep.contextTokens,
		ContextWindowSize: rep.contextWindowSize,
		MessageCount:      rep.messageCount,
		MessagesToCompact: rep.messagesToCompact,
		Compactions:       prev.Compactions + 1,
		CalibrationRatio:  prev.CalibrationRatio,
		ObservedAt:        now.UTC(),
	}
	if rep.contextUsagePercent != nil {
		rec.ContextUsagePercent = *rep.contextUsagePercent
	} else if rec.ContextTokens > 0 && rec.ContextWindowSize > 0 {
		rec.ContextUsagePercent = float64(rec.ContextTokens) * 100 / float64(rec.ContextWindowSize)
	}
	if rep.isFirstCompaction != nil {
		rec.IsFirstCompaction = *rep.isFirstCompaction
	} else {
		rec.IsFirstCompaction = rec.Compactions == 1
	}
	if rec.ContextWindowSize <= 0 && prev.ContextWindowSize > 0 {
		rec.ContextWindowSize = prev.ContextWindowSize
	}
	s.byConv[conv] = rec
	all := s.snapshotListLocked()
	s.mu.Unlock()
	s.persist(path, all)
	snap := rec.toSnapshot()
	if bridge != nil {
		if ratio := bridge.HandlePreCompact(conv, snap); ratio > 0 {
			s.SetCalibration(path, conv, ratio)
			rec.CalibrationRatio = ratio
			snap = rec.toSnapshot()
		}
	}
	return snap
}

// SetCalibration persists a bounded calibration ratio for conv.
func (s *PreCompactStore) SetCalibration(path, conv string, ratio float64) {
	if ratio < CalibrationMinRatio || ratio > CalibrationMaxRatio || math.IsNaN(ratio) || math.IsInf(ratio, 0) {
		return
	}
	conv = strings.ToLower(strings.TrimSpace(conv))
	s.mu.Lock()
	s.ensureLoadedLocked(path)
	rec, ok := s.byConv[conv]
	if !ok {
		s.mu.Unlock()
		return
	}
	rec.CalibrationRatio = ratio
	s.byConv[conv] = rec
	all := s.snapshotListLocked()
	s.mu.Unlock()
	s.persist(path, all)
}

func (s *PreCompactStore) snapshotListLocked() []preCompactDiskRecord {
	out := make([]preCompactDiskRecord, 0, len(s.byConv))
	for _, snap := range s.byConv {
		out = append(out, snap)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].ObservedAt.Equal(out[j].ObservedAt) {
			return out[i].ObservedAt.After(out[j].ObservedAt)
		}
		return out[i].ConversationID < out[j].ConversationID
	})
	if len(out) > preCompactSnapshotsMax {
		trimmed := out[preCompactSnapshotsMax:]
		for _, old := range trimmed {
			delete(s.byConv, old.ConversationID)
		}
		out = out[:preCompactSnapshotsMax]
	}
	return out
}

func (s *PreCompactStore) persist(path string, snaps []preCompactDiskRecord) {
	if path == "" {
		return
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	raw, err := json.Marshal(preCompactDiskFile{
		Version:   preCompactSnapshotsVersion,
		Snapshots: snaps,
	})
	if err != nil {
		return
	}
	tmp := fmt.Sprintf("%s.tmp.%d.%d", path, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
	}
}

// ApplyPreCompactSessionInfo augments a Cursor runtime session.info map with estimated
// context tokens and the latest observed PreCompact ground truth when available.
func ApplyPreCompactSessionInfo(info map[string]any, row *proto.Session, path string, store *PreCompactStore) {
	if row == nil || info == nil {
		return
	}
	if row.ContextTokens > 0 {
		info["context_tokens"] = int(row.ContextTokens)
		delete(info, "usage_unknown")
	}
	if store == nil {
		return
	}
	native, ok := cursorNativeID(row.SessionID)
	if !ok {
		return
	}
	snap, has := store.Get(path, native)
	if !has {
		return
	}
	if snap.compactions > 0 {
		info["compactions"] = snap.compactions
		delete(info, "usage_unknown")
	}
	info["last_compaction"] = map[string]any{
		"trigger":               snap.trigger,
		"context_usage_percent": snap.contextUsagePercent,
		"context_tokens":        snap.contextTokens,
		"context_window_size":   snap.contextWindowSize,
		"is_first_compaction":   snap.isFirstCompaction,
		"observed_at":           snap.observedAt,
	}
}
