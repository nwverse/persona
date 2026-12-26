package devices

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

// errAutoDeployBootstrapSizeCliff pauses automatic retries against a stranded pre-#35419 node
// until the node upgrades past the 256 MiB RPC limit or a smaller package becomes available.
var errAutoDeployBootstrapSizeCliff = errors.New("automatic node update paused after bootstrap size cliff")

// bootstrapSizeCliffError carries a detected node.update.begin size-cliff rejection from
// uploadNodeUpdateBinary up to performRPCDeploymentWith so it can either fall back over a
// configured SSH channel or surface actionable recovery guidance.
type bootstrapSizeCliffError struct {
	sizeBytes  int64
	limitBytes int64
	target     string
	from       string
	cause      error
}

func (e *bootstrapSizeCliffError) Error() string {
	if e.cause != nil {
		return e.cause.Error()
	}
	return nodeupdate.CodeBootstrapSizeCliff
}

func (e *bootstrapSizeCliffError) Unwrap() error { return e.cause }

// bootstrapSizeCliffState mirrors a node's active bootstrap size-cliff block in memory so
// automatic updates do not loop even when no persistent Store is attached. Guarded by Machine.mu.
type bootstrapSizeCliffState struct {
	active       bool
	from         string
	prevInstance proto.NodeInstanceID
	limitBytes   int64
}

func effectiveSizeCliffLimit(limit int64) int64 {
	if limit > 0 {
		return limit
	}
	return nodeupdate.LegacyMaxSize
}

func formatSizeMiB(bytes int64) string {
	return fmt.Sprintf("%.2f", float64(bytes)/(1<<20))
}

func formatLimitMiB(limit int64) string {
	limit = effectiveSizeCliffLimit(limit)
	if limit%(1<<20) == 0 {
		return strconv.FormatInt(limit>>20, 10)
	}
	return formatSizeMiB(limit)
}

func fileSize(path string) int64 {
	if path == "" {
		return 0
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return 0
	}
	return st.Size()
}

func (d *Devices) knownLocalPackageSize(info proto.NodeInfo) int64 {
	if info.OS == "" || info.Arch == "" {
		return 0
	}
	r, _, ok := d.rememberedPackage(d.infoKey(info), false)
	if !ok || r.err != nil {
		return 0
	}
	return fileSize(r.pkg.path)
}

func matchesStrandedSizeCliffNode(info proto.NodeInfo, from string, prevInstance proto.NodeInstanceID, limitBytes, pkgSize int64) bool {
	// A node announcing gzip updates is well past #35419 (512 MiB cap).
	if nodeHas(info, nodeproto.NodeUpdateGzip) {
		return false
	}
	limit := effectiveSizeCliffLimit(limitBytes)
	if pkgSize > 0 && pkgSize <= limit {
		return false
	}
	if from != "" && info.Version != "" {
		return info.Version == from
	}
	if prevInstance != "" && info.Instance.Valid() {
		return info.Instance.ID == prevInstance
	}
	// If the current node identity is unknown (for example an offline machine after a
	// manager restart) or omits the recorded version/instance dimension, keep the cliff
	// active until the node reconnects with proof that it moved off the stranded build.
	if info.Version == "" && !info.Instance.Valid() {
		return true
	}
	if from != "" && info.Version == "" {
		return true
	}
	if prevInstance != "" && !info.Instance.Valid() {
		return true
	}
	return false
}

// isBlockedByBootstrapSizeCliff reports whether a persisted failed record shows that info
// is still stranded on the same pre-#35419 build that rejected >limitBytes over RPC.
func isBlockedByBootstrapSizeCliff(info proto.NodeInfo, record nodeDeployRecord, pkgSize int64) bool {
	if record.State != "failed" || !record.BootstrapSizeCliff {
		return false
	}
	return matchesStrandedSizeCliffNode(info, record.From, record.PreviousInstance, record.BootstrapSizeCliffLimit, pkgSize)
}

func (m *Machine) recordBootstrapSizeCliffLocked(from string, prevInstance proto.NodeInstanceID, limitBytes int64) {
	m.deploySizeCliff = bootstrapSizeCliffState{
		active:       true,
		from:         from,
		prevInstance: prevInstance,
		limitBytes:   effectiveSizeCliffLimit(limitBytes),
	}
}

func (m *Machine) clearBootstrapSizeCliffLocked() {
	m.deploySizeCliff = bootstrapSizeCliffState{}
}

// currentBootstrapSizeCliff returns active cliff state for info from memory or persisted store,
// ignoring package size so manual Redeploy attempts preserve prior cliff knowledge across
// unrelated pre-Begin failures until the node or package is proven to fit.
func (m *Machine) currentBootstrapSizeCliff(ctx context.Context, info proto.NodeInfo) bootstrapSizeCliffState {
	m.mu.Lock()
	mem := m.deploySizeCliff
	m.mu.Unlock()
	if mem.active && matchesStrandedSizeCliffNode(info, mem.from, mem.prevInstance, mem.limitBytes, 0) {
		mem.limitBytes = effectiveSizeCliffLimit(mem.limitBytes)
		return mem
	}
	if m.d == nil || m.d.opts.Store == nil {
		return bootstrapSizeCliffState{}
	}
	var record nodeDeployRecord
	found, err := m.d.opts.Store.Setting(ctx, m.deployRecordKey(), &record)
	if err != nil || !found {
		return bootstrapSizeCliffState{}
	}
	if (record.State == "failed" || record.State == "queued") && record.BootstrapSizeCliff &&
		matchesStrandedSizeCliffNode(info, record.From, record.PreviousInstance, record.BootstrapSizeCliffLimit, 0) {
		return bootstrapSizeCliffState{
			active:       true,
			from:         record.From,
			prevInstance: record.PreviousInstance,
			limitBytes:   effectiveSizeCliffLimit(record.BootstrapSizeCliffLimit),
		}
	}
	return bootstrapSizeCliffState{}
}

func (m *Machine) autoUpdateBlockedBySizeCliff(ctx context.Context, info proto.NodeInfo, pkgSize int64) (int64, bool) {
	m.mu.Lock()
	mem := m.deploySizeCliff
	m.mu.Unlock()
	if mem.active && matchesStrandedSizeCliffNode(info, mem.from, mem.prevInstance, mem.limitBytes, pkgSize) {
		return effectiveSizeCliffLimit(mem.limitBytes), true
	}
	if m.d == nil || m.d.opts.Store == nil {
		return 0, false
	}
	var record nodeDeployRecord
	found, err := m.d.opts.Store.Setting(ctx, m.deployRecordKey(), &record)
	if err != nil || !found {
		return 0, false
	}
	if (record.State == "failed" || record.State == "queued") && record.BootstrapSizeCliff &&
		matchesStrandedSizeCliffNode(info, record.From, record.PreviousInstance, record.BootstrapSizeCliffLimit, pkgSize) {
		return effectiveSizeCliffLimit(record.BootstrapSizeCliffLimit), true
	}
	return 0, false
}

// queuedRecordBlockedBySizeCliff reports whether resuming a queued (not yet installed)
// deployment record for info with pkgSize would hit a known bootstrap size cliff.
func (m *Machine) queuedRecordBlockedBySizeCliff(info proto.NodeInfo, record nodeDeployRecord, pkgSize int64) (int64, bool) {
	m.mu.Lock()
	mem := m.deploySizeCliff
	m.mu.Unlock()
	if mem.active && matchesStrandedSizeCliffNode(info, mem.from, mem.prevInstance, mem.limitBytes, pkgSize) {
		return effectiveSizeCliffLimit(mem.limitBytes), true
	}
	if record.BootstrapSizeCliff && matchesStrandedSizeCliffNode(info, record.From, record.PreviousInstance, record.BootstrapSizeCliffLimit, pkgSize) {
		return effectiveSizeCliffLimit(record.BootstrapSizeCliffLimit), true
	}
	return 0, false
}

func (m *Machine) pauseQueuedSizeCliffRecord(ctx context.Context, info proto.NodeInfo, record nodeDeployRecord, limit, pkgSize int64) {
	limit = effectiveSizeCliffLimit(limit)
	m.d.logf("[%s] queued node update to %s paused: node %s stays blocked by the %s MiB RPC bootstrap size cliff",
		m.cfg.ID, record.Target, info.Version, formatLimitMiB(limit))
	errText := record.Error
	if errText == "" {
		sizeBytes := pkgSize
		if sizeBytes <= 0 {
			sizeBytes = limit + 1
		}
		errText = i18n.Err("devices-deploy.bootstrap_size_cliff", i18n.Args{
			"limit": formatLimitMiB(limit),
			"size":  formatSizeMiB(sizeBytes),
		}).Error()
	}
	if record.From == "" && info.Version != "" {
		record.From = info.Version
	}
	failedInstance := record.PreviousInstance
	if info.Instance.Valid() {
		failedInstance = info.Instance.ID
		record.PreviousInstance = failedInstance
	}
	record.State = "failed"
	record.Phase = ""
	record.TransactionID = ""
	record.Error = errText
	record.At = time.Now().UTC()
	record.BootstrapSizeCliff = true
	record.BootstrapSizeCliffLimit = limit
	if saveErr := m.saveDeployRecord(ctx, record); saveErr != nil {
		m.d.logf("[%s] save paused size-cliff deployment: %v", m.cfg.ID, saveErr)
	}
	m.mu.Lock()
	m.deployErr = errText
	m.deployFailedInstance = failedInstance
	m.recordBootstrapSizeCliffLocked(record.From, failedInstance, limit)
	m.mu.Unlock()
	m.d.changed()
}

func bootstrapSSHRemoteTarget(cfg MachineConfig, info proto.NodeInfo) string {
	if deviceNode(info) && info.Executable != "" {
		return info.Executable
	}
	if cfg.RemoteBin != "" {
		return cfg.RemoteBin
	}
	if info.Executable != "" {
		return info.Executable
	}
	return defaultRemoteBin
}

// canSSHBootstrapFallback reports whether m has a configured direct SSH deploy channel
// suitable for one-time unblocking of a stranded pre-#35419 personad resident node.
// It never switches a personad node to persona-node (which old nodes reject in CheckReplace
// and resident preflight) and never guesses SSH access for Link, service, local, tailcat-only,
// or member-hub machines.
func (m *Machine) canSSHBootstrapFallback() (host, remote string, ok bool) {
	m.mu.Lock()
	cfg, derived, via, info := m.cfg, m.derived, m.via, m.info
	m.mu.Unlock()
	if cfg.Kind != "ssh" || derived || via == viaHub || via == "tailcat" {
		return "", "", false
	}
	if isMacBundleManaged(info) || info.OS == "windows" {
		return "", "", false
	}
	if info.Program != "" && info.Program != nodeproto.ProgramPersonad {
		return "", "", false
	}
	host, err := m.deployHost()
	if err != nil {
		return "", "", false
	}
	remote = bootstrapSSHRemoteTarget(cfg, info)
	if err := validateRemotePath(remote); err != nil {
		return "", "", false
	}
	return host, remote, true
}

func (m *Machine) handleBootstrapSizeCliff(ctx context.Context, bin string, record *nodeDeployRecord, cliff *bootstrapSizeCliffError) error {
	if record.From == "" && cliff.from != "" {
		record.From = cliff.from
	}
	limitBytes := effectiveSizeCliffLimit(cliff.limitBytes)
	limitText := formatLimitMiB(limitBytes)
	sizeText := formatSizeMiB(cliff.sizeBytes)

	if bin != "" {
		if host, remote, ok := m.canSSHBootstrapFallback(); ok {
			m.d.logf("[%s] node %s hit the %s MiB RPC bootstrap size cliff (%d bytes > %d bytes); falling back to configured SSH deploy (%s:%s)",
				m.cfg.ID, record.From, limitText, cliff.sizeBytes, limitBytes, host, remote)
			if err := m.d.CheckDevelopmentTarget(ctx, record.Development); err != nil {
				return err
			}
			// Preserve the #24106 runtime-packages invariant on the SSH bootstrap path too.
			if err := update.CheckRuntimePackages(bin, "node executable"); err != nil {
				record.BootstrapSizeCliff = true
				record.BootstrapSizeCliffLimit = limitBytes
				return explain(i18n.Err("devices-deploy.bootstrap_size_cliff_ssh_failed", i18n.Args{
					"limit": limitText, "size": sizeText, "err": err.Error(),
				}), err)
			}
			base := m.deployBaseline()
			if err := m.deploymentPhase(ctx, record, "transferring"); err != nil {
				return err
			}
			err := m.sshInstall(ctx, host, remote, bin, false)
			if err == nil {
				err = m.waitDeployedFrom(ctx, record.Target, base)
				if err != nil && m.rollBackMissedReturn(ctx, host, remote, record.Target) {
					err = rolledBackErr(err)
				}
			}
			if err == nil {
				record.BootstrapSizeCliff = false
				record.BootstrapSizeCliffLimit = 0
				m.d.logf("[%s] SSH bootstrap fallback upgraded node past the %s MiB size cliff to %s",
					m.cfg.ID, limitText, record.Target)
				return nil
			}
			record.BootstrapSizeCliff = true
			record.BootstrapSizeCliffLimit = limitBytes
			return explain(i18n.Err("devices-deploy.bootstrap_size_cliff_ssh_failed", i18n.Args{
				"limit": limitText, "size": sizeText, "err": err.Error(),
			}), err)
		}
	}

	record.BootstrapSizeCliff = true
	record.BootstrapSizeCliffLimit = limitBytes
	m.d.logf("[%s] node %s hit the %s MiB RPC bootstrap size cliff (%d bytes > %d bytes); one-time manual upgrade required before RPC updates can resume",
		m.cfg.ID, record.From, limitText, cliff.sizeBytes, limitBytes)
	return explain(i18n.Err("devices-deploy.bootstrap_size_cliff", i18n.Args{
		"limit": limitText, "size": sizeText,
	}), cliff.cause)
}
