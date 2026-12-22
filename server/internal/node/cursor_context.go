package node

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

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
)

const (
	cursorPreCompactSnapshotsVersion = 1
	cursorPreCompactSnapshotsFile    = "cursor-precompact-snapshots.json"
	cursorPreCompactSnapshotsMax     = 128
	cursorPreCompactSnapshotsMaxSize = 256 << 10
)

// cursorPreCompactReport is the parsed wire payload of a preCompact cursor.hook request.
type cursorPreCompactReport struct {
	Trigger             string
	ContextUsagePercent *float64
	ContextTokens       int
	ContextWindowSize   int
	MessageCount        int
	MessagesToCompact   int
	IsFirstCompaction   *bool
}

// cursorPreCompactSnapshot is the latest observed PreCompact ground truth for one Cursor conversation UUID.
type cursorPreCompactSnapshot struct {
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

func (s cursorPreCompactSnapshot) toCursor() cursor.PreCompactSnapshot {
	return cursor.NewPreCompactSnapshot(
		s.ConversationID,
		s.Trigger,
		s.ContextUsagePercent,
		s.ContextTokens,
		s.ContextWindowSize,
		s.MessageCount,
		s.MessagesToCompact,
		s.IsFirstCompaction,
		s.Compactions,
		s.CalibrationRatio,
		s.ObservedAt,
	)
}

type cursorPreCompactDiskFile struct {
	Version   int                        `json:"version"`
	Snapshots []cursorPreCompactSnapshot `json:"snapshots"`
}

// cursorPreCompactStore holds node-level PreCompact snapshots keyed by lowercase conversation UUID,
// backed by a lightweight JSON file under <node-dir>/run/cursor-precompact-snapshots.json.
type cursorPreCompactStore struct {
	mu        sync.Mutex
	loaded    bool
	loadedFor string
	byConv    map[string]cursorPreCompactSnapshot
	persistMu sync.Mutex
}

func (s *cursorPreCompactStore) ensureLoadedLocked(path string) {
	if s.loaded && s.loadedFor == path {
		return
	}
	s.loaded = true
	s.loadedFor = path
	if s.byConv == nil {
		s.byConv = make(map[string]cursorPreCompactSnapshot)
	}
	if path == "" {
		return
	}
	st, err := os.Stat(path)
	if err != nil || st.IsDir() || st.Size() == 0 || st.Size() > cursorPreCompactSnapshotsMaxSize {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var file cursorPreCompactDiskFile
	if json.Unmarshal(raw, &file) != nil || file.Version != cursorPreCompactSnapshotsVersion {
		return
	}
	for _, snap := range file.Snapshots {
		conv := strings.ToLower(strings.TrimSpace(snap.ConversationID))
		if !cursor.ECursorUUID.MatchString(conv) {
			continue
		}
		snap.ConversationID = conv
		if _, exists := s.byConv[conv]; !exists {
			s.byConv[conv] = snap
		}
	}
}

func (s *cursorPreCompactStore) get(path, conv string) (cursorPreCompactSnapshot, bool) {
	conv = strings.ToLower(strings.TrimSpace(conv))
	if !cursor.ECursorUUID.MatchString(conv) {
		return cursorPreCompactSnapshot{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked(path)
	snap, ok := s.byConv[conv]
	return snap, ok
}

func (s *cursorPreCompactStore) record(path, conv string, rep cursorPreCompactReport, now time.Time) cursorPreCompactSnapshot {
	conv = strings.ToLower(strings.TrimSpace(conv))
	s.mu.Lock()
	s.ensureLoadedLocked(path)
	prev := s.byConv[conv]
	snap := cursorPreCompactSnapshot{
		ConversationID:    conv,
		Trigger:           rep.Trigger,
		ContextTokens:     rep.ContextTokens,
		ContextWindowSize: rep.ContextWindowSize,
		MessageCount:      rep.MessageCount,
		MessagesToCompact: rep.MessagesToCompact,
		Compactions:       prev.Compactions + 1,
		CalibrationRatio:  prev.CalibrationRatio,
		ObservedAt:        now.UTC(),
	}
	if rep.ContextUsagePercent != nil {
		snap.ContextUsagePercent = *rep.ContextUsagePercent
	} else if snap.ContextTokens > 0 && snap.ContextWindowSize > 0 {
		snap.ContextUsagePercent = float64(snap.ContextTokens) * 100 / float64(snap.ContextWindowSize)
	}
	if rep.IsFirstCompaction != nil {
		snap.IsFirstCompaction = *rep.IsFirstCompaction
	} else {
		snap.IsFirstCompaction = snap.Compactions == 1
	}
	if snap.ContextWindowSize <= 0 && prev.ContextWindowSize > 0 {
		snap.ContextWindowSize = prev.ContextWindowSize
	}
	s.byConv[conv] = snap
	all := s.snapshotListLocked()
	s.mu.Unlock()
	s.persist(path, all)
	return snap
}

func (s *cursorPreCompactStore) setCalibration(path, conv string, ratio float64) {
	if ratio < cursor.CalibrationMinRatio || ratio > cursor.CalibrationMaxRatio || math.IsNaN(ratio) || math.IsInf(ratio, 0) {
		return
	}
	conv = strings.ToLower(strings.TrimSpace(conv))
	s.mu.Lock()
	s.ensureLoadedLocked(path)
	snap, ok := s.byConv[conv]
	if !ok {
		s.mu.Unlock()
		return
	}
	snap.CalibrationRatio = ratio
	s.byConv[conv] = snap
	all := s.snapshotListLocked()
	s.mu.Unlock()
	s.persist(path, all)
}

func (s *cursorPreCompactStore) snapshotListLocked() []cursorPreCompactSnapshot {
	out := make([]cursorPreCompactSnapshot, 0, len(s.byConv))
	for _, snap := range s.byConv {
		out = append(out, snap)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].ObservedAt.Equal(out[j].ObservedAt) {
			return out[i].ObservedAt.After(out[j].ObservedAt)
		}
		return out[i].ConversationID < out[j].ConversationID
	})
	if len(out) > cursorPreCompactSnapshotsMax {
		trimmed := out[cursorPreCompactSnapshotsMax:]
		for _, old := range trimmed {
			delete(s.byConv, old.ConversationID)
		}
		out = out[:cursorPreCompactSnapshotsMax]
	}
	return out
}

func (s *cursorPreCompactStore) persist(path string, snaps []cursorPreCompactSnapshot) {
	if path == "" {
		return
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	raw, err := json.Marshal(cursorPreCompactDiskFile{
		Version:   cursorPreCompactSnapshotsVersion,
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

func (n *Node) cursorPreCompactPath() string {
	if n == nil || strings.TrimSpace(n.dir) == "" {
		return ""
	}
	return filepath.Join(n.dir, "run", cursorPreCompactSnapshotsFile)
}

func (n *Node) activeCursorACPBridge() *cursor.ACPBridge {
	if n == nil || n.runtimeHost == nil {
		return nil
	}
	state := n.runtimeHost.cursorACP()
	state.mu.Lock()
	b := state.active
	state.mu.Unlock()
	return b
}

func (n *Node) cursorPreCompactSnapshot(conv string) (cursorPreCompactSnapshot, bool) {
	if n == nil {
		return cursorPreCompactSnapshot{}, false
	}
	return n.cursor.preCompact.get(n.cursorPreCompactPath(), conv)
}

// recordCursorPreCompact stores a PreCompact observation by conversation UUID and forwards it to
// the live Cursor ACP session when one is loaded on this node.
func (n *Node) recordCursorPreCompact(conv string, rep cursorPreCompactReport, now time.Time) cursorPreCompactSnapshot {
	path := n.cursorPreCompactPath()
	snap := n.cursor.preCompact.record(path, conv, rep, now)
	if b := n.activeCursorACPBridge(); b != nil {
		if ratio := b.HandlePreCompact(conv, snap.toCursor()); ratio > 0 {
			n.cursor.preCompact.setCalibration(path, conv, ratio)
			snap.CalibrationRatio = ratio
		}
	}
	return snap
}
