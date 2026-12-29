package doctor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

var updateInventoryInstanceOnce = sync.OnceValue(uuid.NewString)

// UpdateInventoryInstance returns this process's stable update-inventory instance UUID.
func UpdateInventoryInstance() string { return updateInventoryInstanceOnce() }

// UpdateDigest returns the lowercase hex SHA-256 of the JSON encoding of value,
// or "" if marshaling fails (fail closed).
func UpdateDigest(value any) string {
	// Only concrete JSON contract types reach here; none contains a channel,
	// function or float. Still fail closed if that changes.
	data, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// ValidUpdateRevision reports whether value is a 64-character hex SHA-256 digest.
func ValidUpdateRevision(value string) bool {
	data, err := hex.DecodeString(value)
	return err == nil && len(data) == sha256.Size
}

// updateCodexObservation is raw, freshly read evidence. It includes ephemeral
// background threads and subagents that a conversation display intentionally omits.
// It does not assert completeness for the machine or any other app-server.
// Exported through an alias to avoid adding an app-exported-record.
type updateCodexObservation struct {
	Instance   string              `json:"instance"`
	Generation string              `json:"generation"`
	Revision   string              `json:"revision"`
	Threads    []UpdateCodexThread `json:"threads"`
}

type updateCodexThread struct {
	ID                  string `json:"id"`
	Status              string `json:"status"`
	PendingInteractions int    `json:"pending_interactions"`
	Ephemeral           bool   `json:"ephemeral"`
	ParentThreadID      string `json:"parent_thread_id"`
	BackgroundTerminals int    `json:"background_terminals"`
	BackgroundRevision  string `json:"background_revision"`
}

// UpdateCodexObservation and UpdateCodexThread are exported aliases for the
// node-root Codex inventory readers.
type (
	UpdateCodexObservation = updateCodexObservation
	UpdateCodexThread      = updateCodexThread
)

// ClassifyCodexThreadStatus maps a Codex thread's raw status, active flags and
// turn statuses to the fail-closed update-inventory status.
func ClassifyCodexThreadStatus(statusType string, activeFlags, turnStatuses []string) string {
	status := proto.StatusUnknown
	switch statusType {
	case "idle":
		status = proto.StatusIdle
	case "active":
		status = proto.StatusWorking
	}
	for _, ts := range turnStatuses {
		if ts == "inProgress" {
			status = proto.StatusWorking
		}
	}
	// Unknown active flags cannot be interpreted as idleness.
	if len(activeFlags) != 0 {
		status = proto.StatusBlocked
	}
	return status
}

// UpdateCodexActivity projects one freshly read Codex thread row into an
// UpdateActivity record.
func UpdateCodexActivity(source string, row UpdateCodexThread, revision string) nodeclient.UpdateActivity {
	return nodeclient.UpdateActivity{
		Source:              source,
		Session:             row.ID,
		Live:                true,
		Status:              row.Status,
		Background:          row.BackgroundTerminals,
		PendingInteractions: row.PendingInteractions,
		Revision:            revision,
	}
}

// UpdateSnapshotSource is implemented by terminal hosts that provide an audited
// direct snapshot for update inventory rather than reusing a display cache.
type UpdateSnapshotSource interface {
	SnapshotForUpdate(context.Context) (*host.Layout, error)
}

type updateTerminalSource struct {
	Endpoint string
	Activity UpdateCodexObservation
}

// UpdateTerminalSource binds a configured Codex app-server endpoint to its
// freshly read observation for terminal-host matching.
type UpdateTerminalSource = updateTerminalSource

// UpdateRemoteResume extracts an explicit remote app-server endpoint and valid
// thread ID from a Codex resume command line.
func UpdateRemoteResume(args []string) (endpoint, thread string) {
	return codexstart.InventoryResume(args, nodeclient.ValidSessionID)
}

// ObserveUpdateHosts verifies every configured terminal host against its fresh
// snapshot, foreground pane processes and configured Codex app-server
// authorities, recording per-host revisions into sources and returning the
// covered terminal PIDs.
func ObserveUpdateHosts(ctx context.Context, hosts []host.Host, census []UpdateProcess, authorities map[string]UpdateTerminalSource, sources map[string]string) (map[int]bool, error) {
	covered := map[int]bool{}
	for _, h := range hosts {
		fresh, ok := h.(UpdateSnapshotSource)
		if !ok {
			return nil, errors.New("configured host lacks a fresh update inventory contract")
		}
		snapshot, err := fresh.SnapshotForUpdate(ctx)
		if errors.Is(err, host.ErrNotRunning) {
			sources["host:"+h.Kind()] = "not-running"
			continue
		}
		if err != nil || snapshot == nil {
			return nil, errors.New("complete host snapshot unavailable")
		}
		bindings := map[int]string{}
		for _, a := range snapshot.Agents {
			if a.Agent != "codex" || a.PaneID == "" || a.AgentSession == nil || a.AgentSession.Kind != "id" || !nodeclient.ValidSessionID(a.AgentSession.Value) {
				return nil, errors.New("terminal agent lacks authoritative background inventory")
			}
			pane := host.ParsePane(a.PaneID)
			if pane.Kind != h.Kind() {
				return nil, errors.New("terminal host identity conflicts")
			}
			pids, err := h.PaneProcesses(ctx, pane)
			if err != nil {
				return nil, errors.New("terminal foreground identity unavailable")
			}
			matches := 0
			for _, p := range census {
				if !slices.Contains(pids, p.PID) || p.RemoteEndpoint == "" || p.RemoteThread != a.AgentSession.Value {
					continue
				}
				if p.PID <= 0 || !ValidUpdateRevision(p.Signature) {
					return nil, errors.New("terminal process identity unavailable")
				}
				source, ok := authorities[p.RemoteEndpoint]
				if !ok || source.Endpoint != p.RemoteEndpoint || source.Activity.Generation == "" || !ValidUpdateRevision(source.Activity.Revision) {
					return nil, errors.New("terminal remote activity authority unavailable")
				}
				found := false
				for _, row := range source.Activity.Threads {
					found = found || row.ID == p.RemoteThread
				}
				if !found || covered[p.PID] {
					return nil, errors.New("terminal runtime binding is missing or conflicting")
				}
				matches++
				covered[p.PID] = true
				bindings[p.PID] = UpdateDigest([]string{a.PaneID, p.Signature, p.RemoteThread, source.Activity.Generation, source.Activity.Revision})
			}
			if matches != 1 {
				return nil, errors.New("terminal lacks a unique explicit runtime binding")
			}
		}
		sources["host:"+h.Kind()] = UpdateDigest(struct {
			Layout   *host.Layout
			Bindings map[int]string
		}{snapshot, bindings})
	}
	return covered, ctx.Err()
}

// CheckUnobservedAgentProcesses fails closed if any live agent process from
// census is not owned by the assistant pool, bound in a verified terminal host
// or covered by a configured app-server endpoint.
func CheckUnobservedAgentProcesses(census []UpdateProcess, ownedPIDs, terminalPIDs map[int]bool, coveredEndpoints map[string]bool) error {
	for _, p := range census {
		if !ownedPIDs[p.PID] && !terminalPIDs[p.PID] && (p.Endpoint == "" || p.Endpoint == "stdio://" || !coveredEndpoints[p.Endpoint]) {
			return fmt.Errorf("unobserved live agent process %d", p.PID)
		}
	}
	return nil
}

// FinalizeUpdateInventory records ownership digests, adds an offline not-loaded
// row when targetMain has no live runtime row, canonically sorts rows, computes
// the inventory revision and marks the inventory complete.
func FinalizeUpdateInventory(out *nodeclient.UpdateInventory, targetMain, structure, afterDigest, configDigest string) error {
	out.Sources["owner-processes"] = afterDigest
	out.Sources["assistant-ownership"] = structure
	out.Sources["codex-config"] = configDigest
	// The persisted main is covered even when it has no live runtime. This is
	// derived only after every live source answered; no historical status is used.
	mainFound := false
	for _, row := range out.Rows {
		mainFound = mainFound || row.Session == targetMain
	}
	if !mainFound {
		out.Rows = append(out.Rows, nodeclient.UpdateActivity{
			Source:   "not-loaded",
			Session:  targetMain,
			Status:   proto.StatusOffline,
			Revision: structure,
		})
	}
	sort.Slice(out.Rows, func(i, j int) bool {
		a, b := out.Rows[i], out.Rows[j]
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		return a.Session < b.Session
	})
	rev, err := nodeclient.InventoryRevision(*out)
	if err != nil {
		return err
	}
	out.Revision = rev
	out.Complete = true
	out.CompletedAt = time.Now().UTC()
	return nil
}
