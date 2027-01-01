package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// updateInventoryWait bounds one complete update read.
const updateInventoryWait = 15 * time.Second

// InventoryAssistant is one assistant process the update read accounts for.
type InventoryAssistant interface {
	// Identity is the process's pid and whether it runs; ok is false for one its owner no longer knows.
	Identity() (pid int, alive, ok bool)
	// Owned says this node owns the process now.
	Owned() bool
	// Observe reads the process's activity and the revision of that read.
	Observe(ctx context.Context) ([]nodeclient.UpdateActivity, string, error)
}

// InventoryCodexServer is the connection to one configured app-server.
type InventoryCodexServer interface {
	// Serves says the connection was made for spec.
	Serves(spec proto.CodexServer) bool
	CodexThreadObserver
}

// RetainedRecords holds every stored session record as it is.
type RetainedRecords interface {
	Retained() (states map[string]json.RawMessage, loading bool, err error)
}

// InventoryOwners is what the owners on a node answer for its update inventory. An answer is a fact as its owner holds
// it; whether the facts together prove that every piece of work was seen is decided here (CollectUpdateInventory).
type InventoryOwners interface {
	// Identity is the connection's machine id, the computer's own id, the node's version and the pane view's epoch.
	Identity() (machine, machineUID, version string, epoch uint64)
	// State is the stored session records, whether the node answers for the whole computer with them, and whether they
	// came from the manager.
	State() (records RetainedRecords, complete, loaded bool)
	// SubagentDir is where a stored session's subagents write, "" when unknown. byCodex: the session is Codex's, whose
	// children its app-server reports.
	SubagentDir(id, launcher string) (dir string, byCodex bool)
	// Assistants are the assistant processes and a digest of who holds them.
	Assistants() (processes []InventoryAssistant, structure string)
	// Starting says a session start is under way or unresolved.
	Starting() bool
	// Runtimes tells add each runtime connection, and each runtime a closed one left known as ready. hostRead: a
	// terminal host's own update read covers it. daemons counts the configured ones; ok is false without a registry.
	Runtimes(add func(ready, updateOnly, hostRead bool)) (daemons int, ok bool)
	// CodexServers is the app-server configuration and the connections by server id, read together; ok is false
	// without a registry.
	CodexServers() (config proto.CodexConfig, servers map[string]InventoryCodexServer, ok bool)
	// Hosts are the configured terminal hosts, whether their configuration has settled and whether there is any.
	Hosts() (hosts []host.Host, settled, configured bool)
}

// CollectUpdateInventory reads all activity on the node that an update would end. It returns a complete inventory or
// an error, never a partial one as complete: every source has to answer, and the owners, the processes (census) and
// the sources have to be the same after the read as before it.
func CollectUpdateInventory(ctx context.Context, owners InventoryOwners, target nodeclient.UpdateInventoryTarget,
	census func(context.Context) ([]UpdateProcess, error)) (nodeclient.UpdateInventory, error) {
	machine, machineUID, version, epoch := owners.Identity()
	out := nodeclient.UpdateInventory{Schema: 1, Capability: nodeproto.ManagerUpdateInventory, Target: target,
		Instance: UpdateInventoryInstance(), Version: version, Sources: map[string]string{}, Rows: []nodeclient.UpdateActivity{}}
	ctx, cancel := context.WithTimeout(ctx, updateInventoryWait)
	defer cancel()
	if target.Manager == "" || target.Manager == "assistant" || !nodeclient.ValidSessionID(target.Main) ||
		target.Machine == "" || machine != target.Machine || machineUID == "" || target.MachineUID != machineUID || !ValidUpdateRevision(target.AuthorityRevision) {
		return out, errors.New("explicit update inventory identity conflicts or is unavailable")
	}
	records, complete, loaded := owners.State()
	if !complete {
		return out, errors.New("complete node scope/state authority unavailable")
	}
	if !loaded {
		return out, errors.New("node state has not finished loading")
	}
	before, err := census(ctx)
	if err != nil {
		return out, err
	}
	retained, err := observeRetained(ctx, owners, records, target)
	if err != nil {
		return out, err
	}
	out.Sources["retained-state"] = retained
	assistants, structure := owners.Assistants()
	if err := checkSourceCoverage(owners, assistants); err != nil {
		return out, err
	}
	for _, assistant := range assistants {
		rows, revision, err := assistant.Observe(ctx)
		if err != nil {
			return out, err
		}
		out.Rows = append(out.Rows, rows...)
		observed := 0
		if pid, _, ok := assistant.Identity(); ok {
			observed = pid
		}
		out.Sources["assistant:"+strconv.Itoa(observed)] = revision
	}
	config, servers, ok := owners.CodexServers()
	if !ok {
		return out, errors.New("Codex source registry unavailable")
	}
	coveredEndpoints := map[string]bool{}
	authorities := map[string]UpdateTerminalSource{}
	for _, spec := range config.Servers {
		server := servers[spec.ID]
		if server == nil || !server.Serves(spec) {
			return out, errors.New("configured app-server inventory is unavailable")
		}
		observation, err := server.ObserveUpdateThreads(ctx)
		if err != nil {
			return out, err
		}
		if _, duplicate := authorities[spec.Endpoint]; duplicate {
			return out, errors.New("app-server endpoint has conflicting source identities")
		}
		authorities[spec.Endpoint] = UpdateTerminalSource{Endpoint: spec.Endpoint, Activity: observation}
		out.Sources["app-server:"+spec.ID] = observation.Revision
		for _, row := range observation.Threads {
			row.ID = codexhome.SourceID(spec.Home, row.ID, config.LegacyHome)
			out.Rows = append(out.Rows, UpdateCodexActivity("app-server:"+spec.ID, row, observation.Revision))
		}
		coveredEndpoints[spec.Endpoint] = true
	}
	if len(servers) != len(config.Servers) {
		return out, errors.New("app-server source set changed or is incomplete")
	}
	hostSources := map[string]string{}
	terminalPIDs, err := observeHosts(ctx, owners, before, authorities, hostSources)
	if err != nil {
		return out, err
	}
	for key, revision := range hostSources {
		out.Sources[key] = revision
	}
	owned := map[int]bool{}
	for _, assistant := range assistants {
		if pid, _, ok := assistant.Identity(); ok && pid > 0 {
			owned[pid] = true
		}
	}
	if err := CheckUnobservedAgentProcesses(before, owned, terminalPIDs, coveredEndpoints); err != nil {
		return out, err
	}
	finalRetained, err := observeRetained(ctx, owners, records, target)
	if err != nil {
		return out, err
	}
	if finalRetained != retained {
		return out, errors.New("retained session authority changed during read")
	}
	if err := checkSourceCoverage(owners, assistants); err != nil {
		return out, err
	}
	for _, spec := range config.Servers {
		observation, err := servers[spec.ID].ObserveUpdateThreads(ctx)
		if err != nil {
			return out, err
		}
		if observation.Revision != authorities[spec.Endpoint].Activity.Revision {
			return out, errors.New("app-server activity changed during complete read")
		}
	}
	finalSources := map[string]string{}
	if _, err := observeHosts(ctx, owners, before, authorities, finalSources); err != nil {
		return out, err
	}
	if len(finalSources) != len(hostSources) {
		return out, errors.New("host source membership is incomplete")
	}
	for key, revision := range finalSources {
		if out.Sources[key] != revision {
			return out, errors.New("host coverage changed during read")
		}
	}
	for key, revision := range out.Sources {
		if revision == "" {
			return out, errors.New("source revision unavailable: " + key)
		}
	}
	after, err := census(ctx)
	if err != nil {
		return out, err
	}
	_, finalStructure := owners.Assistants()
	finalMachine, _, _, finalEpoch := owners.Identity()
	finalConfig, finalServers, _ := owners.CodexServers()
	sameServers := len(servers) == len(finalServers)
	for id, server := range servers {
		sameServers = sameServers && finalServers[id] == server
	}
	if finalMachine != machine || finalEpoch != epoch || structure != finalStructure || UpdateDigest(before) != UpdateDigest(after) ||
		UpdateDigest(config) != UpdateDigest(finalConfig) || !sameServers {
		return out, errors.New("node identity or source ownership changed during complete read")
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if err := FinalizeUpdateInventory(&out, target.Main, structure, UpdateDigest(after), UpdateDigest(config)); err != nil {
		return out, err
	}
	return out, nil
}

func observeRetained(ctx context.Context, owners InventoryOwners, records RetainedRecords, target nodeclient.UpdateInventoryTarget) (string, error) {
	states, loading, err := records.Retained()
	if err != nil {
		return "", err
	}
	if loading {
		return "", errors.New("retained session state is loading")
	}
	return ObserveRetainedInventory(ctx, target, states, owners.SubagentDir)
}

func observeHosts(ctx context.Context, owners InventoryOwners, census []UpdateProcess,
	authorities map[string]UpdateTerminalSource, sources map[string]string) (map[int]bool, error) {
	hosts, _, _ := owners.Hosts()
	return ObserveUpdateHosts(ctx, hosts, census, authorities, sources)
}

// checkSourceCoverage checks the source owners before and after collecting their activity. Fresh host snapshots are
// read separately, after their runtime authorities answer.
func checkSourceCoverage(owners InventoryOwners, assistants []InventoryAssistant) error {
	for _, assistant := range assistants {
		if pid, alive, ok := assistant.Identity(); !ok || pid == 0 || !alive {
			return errors.New("assistant process identity is incomplete")
		}
		if !assistant.Owned() {
			return errors.New("resident assistant owner is changing")
		}
	}
	if owners.Starting() {
		return errors.New("session launch is pending or unresolved")
	}
	// A runtime a host's own update read covers is no source of its own here. Update-only external connections never
	// register, own no sessions, and can only fetch their package.
	uncovered := 0
	daemons, ok := owners.Runtimes(func(ready, updateOnly, hostRead bool) {
		if ready && hostRead || !ready && updateOnly {
			return
		}
		uncovered++
	})
	switch {
	case !ok:
		return errors.New("runtime registry unavailable")
	case uncovered > 0:
		return errors.New("connected runtime lacks authoritative update inventory")
	case daemons > 0:
		return errors.New("configured runtime daemon lacks authoritative update inventory")
	}
	_, settled, configured := owners.Hosts()
	switch {
	case !settled:
		return errors.New("host configuration has not settled")
	case !configured:
		return errors.New("host configuration unavailable")
	}
	return nil
}
