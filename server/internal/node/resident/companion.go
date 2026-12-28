package resident

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/update"
)

// companionRecord is what a node process leaves about a companion it supervises for the next one, should it be killed
// outright with no hot exit to write a generation (a crash, SIGKILL): the exact runner, the output it applied and the
// adapter state a hot exit would have written. It holds no message text and no credentials. The next node makes a
// companion entry of it (importLegacyRunnerRecords) instead of reclaiming a runner that kept the companion alive.
type CompanionRecord = companionRecord
type companionRecord struct {
	Slot        *SlotReceipt    `json:"slot,omitempty"`
	Conv        string          `json:"conv"`
	Runtime     string          `json:"runtime"`
	RunnerPID   int             `json:"runner_pid"`
	RunnerStart string          `json:"runner_start"`
	LastSeq     uint64          `json:"last_seq"`
	State       json.RawMessage `json:"state"`
}

// ReadCompanionRecords reads every companion record under dir, removing the unreadable ones and temporary files.
func ReadCompanionRecords(dir string, companionRuntime func(string) bool, logf func(string, ...any)) map[string]companionRecord {
	out := map[string]companionRecord{}

	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		conv, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || strings.HasPrefix(e.Name(), ".") {
			if strings.HasPrefix(e.Name(), ".tmp-") {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
			continue
		}
		path := filepath.Join(dir, e.Name())
		var rec companionRecord
		b, err := os.ReadFile(path)
		if err == nil {
			err = json.Unmarshal(b, &rec)
		}
		if err == nil && rec.Conv != conv {
			err = errors.New("record names another companion")
		}
		if err == nil && !companionRuntime(rec.Runtime) {
			err = fmt.Errorf("no companion runtime %q", rec.Runtime)
		}
		if err != nil {
			logf("companion %s: unreadable handover record dropped: %v", conv, err)
			_ = os.Remove(path)
			continue
		}
		out[conv] = rec
	}
	return out
}

// Only a completed local detach carries this receipt. A periodic crash
// record alone must never turn an explicit stop into a transfer.
type SlotReceipt = slotReceipt
type slotReceipt struct {
	Version int
	At      time.Time
	Binary  string
}

func BinaryStamp(info os.FileInfo) string {
	dev, ino, ok := update.FileDevIno(info)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%d:%d:%d:%d", dev, ino, info.Size(), info.ModTime().UnixNano())
}

// CompanionTransfer coordinates one runtime under exclusive socket ownership.
type CompanionTransfer = companionTransfer
type companionTransfer struct {
	DataDir, RecordDir, Runtime, Prefix string
	Records                             *RecordStore
	Logf                                func(string, ...any)
}

type AttachCompanion func(sessionhost.Hosted, CompanionRecord, *noderunner.Client, runnerproto.Metadata) error

func (t companionTransfer) Publish(meta runnerproto.Metadata, state []byte, cursor uint64, bin os.FileInfo, timeout time.Duration) bool {
	rec := companionRecord{Conv: meta.Conv, Runtime: meta.Runtime, RunnerPID: meta.PID, RunnerStart: meta.StartTime, LastSeq: cursor, State: state, Slot: &SlotReceipt{Version: 1, At: time.Now(), Binary: BinaryStamp(bin)}}
	data, err := json.Marshal(rec)
	if err == nil {
		err = t.Records.Write("companion:"+rec.Conv, filepath.Join(t.RecordDir, rec.Conv+".json"), data, nil)
	}
	if err == nil {
		return true
	}
	t.Logf("companion: handover record: %v", err)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if _, err := noderunner.Reclaim(ctx, t.DataDir, rec.Conv); err != nil {
		t.Logf("companion: reclaim after failed handover: %v", err)
	}
	return false
}

// The standalone socket lock is held before the first runtime hello.
// Reconcile even unreadable records against the live inventory. Never
// launch alongside a runner whose cleanup has not been confirmed.
func (t companionTransfer) Recover(ctx context.Context, possible bool, retire func(string, string), attach AttachCompanion) error {
	records := ReadCompanionRecords(t.RecordDir, func(id string) bool { return id == t.Runtime }, t.Logf)
	live, err := noderunner.RuntimeInventory(t.DataDir, t.Prefix, t.Runtime)
	if err != nil {
		return err
	}
	for _, e := range live {
		conv := string(e.Conv)
		if len(live) == 1 && possible {
			if err := t.adopt(ctx, e, records[conv], attach); err == nil {
				return nil
			} else {
				t.Logf("companion: cannot take over %s: %v", conv, err)
			}
		}
		if _, err := noderunner.Reclaim(ctx, t.DataDir, conv); err != nil {
			return err
		}
		// Reclaim may have signalled a child whose runner had already
		// died. Keep this identity even after its metadata disappears.
		for (osproc.ProcIdentity{Start: e.ChildStart}).StillIs(e.ChildPID) || (osproc.ProcIdentity{Start: e.HostStart}).StillIs(e.HostPID) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
		retire(t.DataDir, conv)
	}
	return nil
}

func (t companionTransfer) adopt(ctx context.Context, e sessionhost.Hosted, rec companionRecord, attach AttachCompanion) error {
	slot := rec.Slot
	if slot == nil || slot.Version != 1 || time.Since(slot.At) < 0 || time.Since(slot.At) >= time.Minute ||
		rec.Runtime != e.Runtime || rec.RunnerPID != e.HostPID || rec.RunnerStart != e.HostStart || e.ChildPID <= 1 || !(osproc.ProcIdentity{Start: e.ChildStart}).StillIs(e.ChildPID) {
		return errors.New("missing, stale or incompatible transfer")
	}
	client, meta, err := noderunner.Adopt(ctx, t.DataDir, rec.Conv, rec.RunnerPID, rec.RunnerStart, rec.LastSeq)
	if err != nil {
		return err
	}
	e.Companion, e.AdapterBlob, e.OutSeq = true, rec.State, rec.LastSeq
	if meta.Runtime != e.Runtime || meta.ChildPID != e.ChildPID || meta.ChildStartTime != e.ChildStart {
		_ = client.Close()
		return errors.New("companion identity changed during attach")
	}
	if err := attach(e, rec, client, meta); err != nil {
		_ = client.Close()
		return err
	}
	t.Logf("companion: took over %s (pid %d, seq %d)", rec.Conv, e.ChildPID, rec.LastSeq)
	return nil
}
