package devices

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/update"
)

// nodeUpdatePullCallTimeout bounds a single node.update.pull RPC call (overridden in tests).
// It exceeds nodeupdate.PullMaxTimeout (30m) so the node's own ceiling normally fires first
// and releases its pulling state cleanly before the hub cancels the RPC and falls back.
var nodeUpdatePullCallTimeout = nodeupdate.PullMaxTimeout() + time.Minute

func nodeUpdatePullTimeout() time.Duration {
	if nodeUpdatePullCallTimeout > 0 {
		return nodeUpdatePullCallTimeout
	}
	return nodeupdate.PullMaxTimeout() + time.Minute
}

func isHexSHA256(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != sha256.Size*2 {
		return false
	}
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size
}

func normalizeHexCommit40(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != 40 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ""
		}
	}
	return s
}

func hashLocalBinaryFile(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0, "", err
	}
	if !st.Mode().IsRegular() {
		return 0, "", errors.New("local package is not a regular file")
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// nodeUpdateLocalMirrorPullParams builds node.update.pull parameters (with empty URLs)
// for a local Hub-side package (pkg.path != "") targeting a node advertising
// node_update_local_mirror_v1. The Hub remains the sole source of truth for exact
// BinarySize and BinarySHA256, preferring a matching package-manifest.json entry when
// its size agrees with the on-disk binary and computing the SHA-256 directly otherwise.
func nodeUpdateLocalMirrorPullParams(pkg nodePackage) (proto.NodeUpdatePullParams, bool) {
	if pkg.development != nil || pkg.path == "" {
		return proto.NodeUpdatePullParams{}, false
	}
	version := strings.TrimSpace(pkg.Version)
	if version == "" {
		return proto.NodeUpdatePullParams{}, false
	}
	st, err := os.Stat(pkg.path)
	if err != nil || !st.Mode().IsRegular() {
		return proto.NodeUpdatePullParams{}, false
	}
	diskSize := st.Size()
	if diskSize <= 0 || diskSize > nodeupdate.MaxSize {
		return proto.NodeUpdatePullParams{}, false
	}

	var binSHA string
	var commit string
	if m := publishedPackageManifest(filepath.Dir(pkg.path)); m != nil && strings.TrimSpace(m.Version) == version {
		commit = normalizeHexCommit40(m.Commit)
		plat := ""
		if pkg.goos != "" && pkg.arch != "" {
			plat = pkg.goos + "-" + pkg.arch
		}
		if plat != "" {
			if f, ok := m.NodeFile(pkg.Program, plat); ok {
				candSHA := strings.ToLower(strings.TrimSpace(f.BinarySHA256))
				if candSHA == "" {
					candSHA = strings.ToLower(strings.TrimSpace(f.SHA256))
				}
				if f.Size == diskSize && isHexSHA256(candSHA) {
					binSHA = candSHA
				}
			}
		}
	}
	size := diskSize
	if binSHA == "" {
		hashedSize, computed, hashErr := hashLocalBinaryFile(pkg.path)
		if hashErr != nil || hashedSize <= 0 || hashedSize > nodeupdate.MaxSize {
			return proto.NodeUpdatePullParams{}, false
		}
		size = hashedSize
		binSHA = computed
	}
	if commit == "" {
		commit = normalizeHexCommit40(binaryVCSRevision(pkg.path))
	}

	return proto.NodeUpdatePullParams{
		Version:      version,
		BinarySize:   size,
		BinarySHA256: binSHA,
		Commit:       commit,
		Program:      pkg.Program,
		OS:           pkg.goos,
		Arch:         pkg.arch,
	}, true
}

// nodeUpdatePullParams builds node.update.pull parameters when pkg is a remote gzipped
// release artifact served from public HTTPS URLs with complete archive and binary hashes.
// Returns (params, skipReason, ok); skipReason is non-empty when a remote package was
// ineligible due to an unsafe/non-HTTPS URL so callers can log why direct pull was skipped.
func nodeUpdatePullParams(pkg nodePackage, pullURL *string) (proto.NodeUpdatePullParams, string, bool) {
	if pkg.development != nil || pkg.path != "" {
		return proto.NodeUpdatePullParams{}, "", false
	}
	base := strings.TrimRight(strings.TrimSpace(pkg.base), "/")
	if base == "" {
		return proto.NodeUpdatePullParams{}, "", false
	}
	version := strings.TrimSpace(pkg.Version)
	if version == "" || !strings.HasSuffix(pkg.file.Name, ".gz") {
		return proto.NodeUpdatePullParams{}, "", false
	}
	if pkg.file.Size <= 0 || pkg.file.Size > nodeupdate.MaxSize {
		return proto.NodeUpdatePullParams{}, "", false
	}
	if !isHexSHA256(pkg.file.SHA256) || !isHexSHA256(pkg.file.BinarySHA256) {
		return proto.NodeUpdatePullParams{}, "", false
	}
	remote := pkg.file.Remote()
	if remote == "" {
		return proto.NodeUpdatePullParams{}, "", false
	}
	if pullURL != nil {
		base = strings.TrimRight(strings.TrimSpace(*pullURL), "/")
		if _, err := nodeupdate.ValidatePullURL(base); err != nil || strings.ContainsAny(base, "?#") {
			return proto.NodeUpdatePullParams{}, "node_packages.pull_url requires a public HTTPS base URL", false
		}
		if !safeVersion.MatchString(version) {
			return proto.NodeUpdatePullParams{}, "invalid release version for direct pull", false
		}
	}
	var candidates []string
	filename := "/" + url.PathEscape(remote)
	allowFlat := pkg.flat || pullURL != nil
	pinned := update.ReleaseBase(base, version)
	if allowFlat && pinned != "" {
		candidates = append(candidates, pinned+filename)
	} else if safeVersion.MatchString(pkg.dir) {
		candidates = append(candidates, base+"/"+url.PathEscape(pkg.dir)+filename)
	} else if !allowFlat {
		return proto.NodeUpdatePullParams{}, "", false
	}
	if allowFlat && (pullURL == nil || pinned == "") {
		candidates = append(candidates, base+filename)
	}
	for _, raw := range candidates {
		if _, err := nodeupdate.ValidatePullURL(raw); err != nil {
			return proto.NodeUpdatePullParams{}, err.Error(), false
		}
	}
	return proto.NodeUpdatePullParams{
		Version:      version,
		URLs:         candidates,
		Size:         pkg.file.Size,
		SHA256:       strings.ToLower(strings.TrimSpace(pkg.file.SHA256)),
		BinarySHA256: strings.ToLower(strings.TrimSpace(pkg.file.BinarySHA256)),
	}, "", true
}

func (machine *Machine) directPullParams(pkg nodePackage, preflight bool) (proto.NodeUpdatePullParams, bool) {
	pullURL := machine.d.config().NodePackagesPullURL
	params, reason, ok := nodeUpdatePullParams(pkg, pullURL)
	if reason != "" && (pullURL != nil || !preflight) {
		machine.d.logf("[%s] node update direct pull %s skipped (%s); using hub RPC transfer", machine.cfg.ID, pkg.Version, reason)
	}
	return params, ok
}

func (m *Machine) canPullDeployment(pkg nodePackage, record nodeDeployRecord) bool {
	if record.Target == "" || pkg.Version == "" || pkg.Version != record.Target {
		return false
	}
	m.mu.Lock()
	canPublicPull := nodeHas(m.info, nodeproto.NodeUpdatePull)
	canLocalMirror := nodeHas(m.info, nodeproto.NodeUpdateLocalMirror)
	m.mu.Unlock()
	if canPublicPull {
		if _, ok := m.directPullParams(pkg, true); ok {
			return true
		}
	}
	if canLocalMirror && pkg.path != "" && pkg.development == nil {
		return true
	}
	return false
}

// uploadOrPullNodeUpdate attempts a direct pull first when eligible:
//  1. public HTTPS pull when bin == "" and the node advertises node_update_pull_v1;
//  2. node-local artifact mirror pull when pkg.path != "" (local Hub build),
//     pkg.development == nil, and the node advertises node_update_local_mirror_v1.
//
// On any pull failure (except context cancellation or already-running target), it logs
// the reason and falls back transparently to fetchDeployment + node.update.begin/chunk
// (using gzip when negotiated).
func (m *Machine) uploadOrPullNodeUpdate(
	ctx context.Context,
	pkg nodePackage,
	bin string,
	record *nodeDeployRecord,
	pullAttempted *bool,
	prepareLocked func(),
) (*rpc.Peer, string, string, func(), error) {
	if pullAttempted == nil || !*pullAttempted {
		m.mu.Lock()
		canPublicPull := nodeHas(m.info, nodeproto.NodeUpdatePull)
		canLocalMirror := nodeHas(m.info, nodeproto.NodeUpdateLocalMirror)
		m.mu.Unlock()

		var (
			params      proto.NodeUpdatePullParams
			ok          bool
			localMirror bool
		)
		if bin == "" && canPublicPull {
			params, ok = m.directPullParams(pkg, false)
		}
		if !ok && canLocalMirror && pkg.path != "" && pkg.development == nil {
			params, ok = nodeUpdateLocalMirrorPullParams(pkg)
			localMirror = ok
		}
		if ok {
			if pullAttempted != nil {
				*pullAttempted = true
			}
			peer, preVersion, txID, abort, pullErr := m.pullNodeUpdate(ctx, params, record, prepareLocked)
			if pullErr == nil {
				return peer, preVersion, txID, abort, nil
			}
			var alreadyTarget *alreadyRunsTargetError
			if ctx.Err() != nil || errors.As(pullErr, &alreadyTarget) {
				return nil, "", "", nil, pullErr
			}
			if localMirror {
				m.d.logf("[%s] node update local mirror pull %s failed (%v); falling back to hub RPC transfer", m.cfg.ID, record.Target, pullErr)
			} else {
				m.d.logf("[%s] node update direct pull %s failed (%v); falling back to hub RPC transfer", m.cfg.ID, record.Target, pullErr)
			}
		}
	}
	if bin == "" {
		if err := m.deploymentPhase(ctx, record, "transferring"); err != nil {
			return nil, "", "", nil, err
		}
		fetched, err := m.fetchDeployment(ctx, pkg)
		if err != nil {
			return nil, "", "", nil, err
		}
		m.mu.Lock()
		record.Source = m.deploySource
		curInfo := m.info
		curOnline := m.online
		curPeer := m.peer
		m.mu.Unlock()
		if canAutoConvergeWithoutInstall(curOnline, curPeer, curInfo, *record, false) {
			return nil, "", "", nil, &alreadyRunsTargetError{
				peer:  curPeer,
				cause: errors.New(nodeupdate.AlreadyRunsTargetMessage),
			}
		}
		if fetched != "" && record.Auto {
			if realSize := fileSize(fetched); realSize > 0 {
				if cliff, blocked := m.queuedRecordBlockedBySizeCliffState(curInfo, *record, realSize); blocked {
					return nil, "", "", nil, m.failAutoBootstrapSizeCliff(record, cliff, realSize)
				} else if record.BootstrapSizeCliff {
					record.clearBootstrapSizeCliff()
				}
			}
		}
		bin = fetched
	}
	return m.uploadNodeUpdateBinary(ctx, bin, record, prepareLocked)
}

func (m *Machine) pullNodeUpdate(
	ctx context.Context,
	params proto.NodeUpdatePullParams,
	record *nodeDeployRecord,
	prepareLocked func(),
) (*rpc.Peer, string, string, func(), error) {
	m.mu.Lock()
	peer := m.peer
	online := m.online
	curInfo := m.info
	preVersion := curInfo.Version
	var preInstance proto.NodeInstanceID
	if curInfo.Instance.Valid() {
		preInstance = curInfo.Instance.ID
	}
	if record.baselineInstance == "" {
		record.baselineInstance = record.PreviousInstance
	}
	autoAlreadyOnTarget := canAutoConvergeWithoutInstall(online, peer, curInfo, *record, false)
	if !autoAlreadyOnTarget {
		record.PreviousInstance = preInstance
		if prepareLocked != nil {
			prepareLocked()
		}
	}
	m.mu.Unlock()
	if autoAlreadyOnTarget {
		return nil, "", "", nil, &alreadyRunsTargetError{
			peer:  peer,
			cause: errors.New(nodeupdate.AlreadyRunsTargetMessage),
		}
	}
	if err := m.deploymentPhase(ctx, record, "transferring"); err != nil {
		return nil, "", "", nil, err
	}
	if peer == nil {
		return nil, "", "", nil, errOffline
	}
	if len(params.URLs) == 0 {
		m.d.logf("[%s] node update local mirror pull %s: binary_size=%d program=%s %s/%s",
			m.cfg.ID, record.Target, params.BinarySize, params.Program, params.OS, params.Arch)
	} else {
		m.d.logf("[%s] node update direct pull %s: compressed=%d urls=%d",
			m.cfg.ID, record.Target, params.Size, len(params.URLs))
	}
	pullCtx, cancelPull := context.WithTimeout(ctx, nodeUpdatePullTimeout())
	res, err := buswire.Call(pullCtx, peer, devicewire.NodeUpdatePullMethod, params)
	cancelPull()
	if err != nil {
		if record.Auto && nodeupdate.IsAlreadyRunsTarget(err) {
			return nil, "", "", nil, &alreadyRunsTargetError{
				peer:  peer,
				cause: err,
			}
		}
		return nil, "", "", nil, err
	}
	id := string(res.ID)
	if id == "" {
		return nil, "", "", nil, i18n.Err("devices-deploy.bad_transaction")
	}
	abort := func() {
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = buswire.Call(actx, peer, devicewire.NodeUpdateAbortMethod, proto.NodeUpdateAbortParams{ID: id})
	}
	if res.Offset <= 0 || res.Offset > nodeupdate.MaxSize {
		abort()
		return nil, "", "", nil, i18n.Err("devices-deploy.bad_offset")
	}
	if err := m.d.CheckDevelopmentTarget(ctx, record.Development); err != nil {
		abort()
		return nil, "", "", nil, err
	}
	record.beginSent = true
	record.TransactionID = id
	if record.BootstrapSizeCliff {
		record.clearBootstrapSizeCliff()
	}
	return peer, preVersion, id, abort, nil
}
