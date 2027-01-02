package dr

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/secretkey"
)

const (
	promoteModeArchive = "archive"
	promoteModeInPlace = "in_place"

	defaultPGPromoteWaitSec = 60
	maxPGPromoteWaitSec     = 300
	promoteEventTagTimeout  = 5 * time.Second
)

type promoteOpts struct {
	targetOpts
	archive        string
	inPlace        bool
	promotePG      bool
	key            keySpec
	selfHubID      string
	promoteRef     string
	operator       string
	reason         string
	tlsCert        string
	tlsKey         string
	promoteNextTLS bool
	timeout        time.Duration
}

type promoteResult struct {
	Mode                string                     `json:"mode,omitempty"`
	Archive             string                     `json:"archive,omitempty"`
	ArchiveSHA256       string                     `json:"archive_sha256,omitempty"`
	PromoteRef          string                     `json:"promote_ref"`
	Databases           []string                   `json:"databases"`
	PreviousHubDB       string                     `json:"previous_hub_db,omitempty"`
	PreviousManagerDB   string                     `json:"previous_manager_db,omitempty"`
	Hub                 db.DRPromoteHubResult      `json:"hub"`
	Manager             *db.DRPromoteManagerResult `json:"manager,omitempty"`
	UnresolvedUncertain int64                      `json:"unresolved_uncertain"`
	TLSPin              string                     `json:"tls_pin,omitempty"`
	TLSPromotedFromNext bool                       `json:"tls_promoted_from_next,omitempty"`
	PGPromoted          bool                       `json:"pg_promoted,omitempty"`
	QuarantineActive    bool                       `json:"quarantine_active"`
}

func promoteArchive(ctx context.Context, opts promoteOpts) (promoteResult, error) {
	if opts.promotePG {
		return promoteResult{}, errors.New("--promote-pg requires --in-place")
	}
	if opts.archive == "" {
		return promoteResult{}, errors.New("--archive or --in-place is required")
	}
	if err := opts.key.verifyReadable(); err != nil {
		return promoteResult{}, err
	}
	if opts.promoteNextTLS && (opts.tlsCert != "" || opts.tlsKey != "") {
		return promoteResult{}, errors.New("--promote-next-tls cannot be combined with --tls-cert or --tls-key")
	}
	if (opts.tlsCert != "") != (opts.tlsKey != "") {
		return promoteResult{}, errors.New("--tls-cert and --tls-key must be provided together")
	}
	if opts.databaseURL != "" && !opts.homeExplicit && opts.home == identity.HomeDir() {
		opts.home = ""
	}
	if opts.home == "" && (opts.tlsCert != "" || opts.promoteNextTLS) {
		return promoteResult{}, errors.New("--home is required with --tls-cert, --tls-key, or --promote-next-tls")
	}
	var replacementCertBytes, replacementKeyBytes []byte
	defer func() { clear(replacementKeyBytes) }()
	var replacementPin string
	if opts.tlsCert != "" {
		var err error
		replacementCertBytes, replacementKeyBytes, replacementPin, err = loadAndVerifyTLSPair(opts.tlsCert, opts.tlsKey)
		if err != nil {
			return promoteResult{}, fmt.Errorf("verify replacement TLS keypair: %w", err)
		}
	}
	if opts.timeout <= 0 {
		opts.timeout = defaultDRTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, opts.timeout)
	defer cancel()

	// Phase 1: Decrypt and verify archive + manifest + bundled keys BEFORE touching live databases or runtime home.
	archiveFile, err := openArchive0600(opts.archive)
	if err != nil {
		return promoteResult{}, err
	}
	defer archiveFile.Close()

	tmpDir, err := os.MkdirTemp("", "persona-dr-promote-*")
	if err != nil {
		return promoteResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	tarPath := filepath.Join(tmpDir, "archive.tar")
	archiveHash := sha256.New()
	if err := writeFile0600(tarPath, func(w io.Writer) error {
		_, dErr := decryptStream(w, io.TeeReader(archiveFile, archiveHash), opts.key)
		return dErr
	}); err != nil {
		return promoteResult{}, err
	}
	archiveSHA := hex.EncodeToString(archiveHash.Sum(nil))

	extracted := filepath.Join(tmpDir, "extracted")
	manifest, err := extractAndVerifyTar(tarPath, extracted)
	if err != nil {
		return promoteResult{}, err
	}
	_ = os.Remove(tarPath)
	if err := verifyBundledKeyFingerprints(extracted, manifest); err != nil {
		return promoteResult{}, err
	}
	if err := verifyBundledTLSCerts(extracted, manifest); err != nil {
		return promoteResult{}, err
	}

	// Pre-validate --promote-next-tls source pair BEFORE touching any live database.
	var nextCertBytes, nextKeyBytes []byte
	defer func() { clear(nextKeyBytes) }()
	var nextPin string
	if opts.promoteNextTLS {
		nextCertPath, nextKeyPath, err := locateNextTLSPair(extracted, opts.home)
		if err != nil {
			return promoteResult{}, err
		}
		nextCertBytes, nextKeyBytes, nextPin, err = loadAndVerifyTLSPair(nextCertPath, nextKeyPath)
		if err != nil {
			return promoteResult{}, fmt.Errorf("verify next TLS keypair: %w", err)
		}
	}

	tOpts := opts.targetOpts
	if tOpts.databaseURL == "" {
		tOpts.bundleHome = extracted
	}
	hubTarget, mgrTarget, hasMgr, err := resolveTargets(tOpts)
	if err != nil {
		return promoteResult{}, err
	}
	if manifest.Manager != nil && !hasMgr {
		return promoteResult{}, errors.New("archive includes manager database; pass --manager-database-url")
	}
	if err := backup.CheckClient(hubTarget, "pg_restore"); err != nil {
		return promoteResult{}, err
	}
	if manifest.Manager != nil {
		if err := backup.CheckClient(mgrTarget, "pg_restore"); err != nil {
			return promoteResult{}, err
		}
	}

	promoteRef := strings.TrimSpace(opts.promoteRef)
	if promoteRef == "" {
		promoteRef = newPromoteRef()
	}
	operator := strings.TrimSpace(opts.operator)
	if operator == "" {
		operator = "dr-promote"
	}
	reason := strings.TrimSpace(opts.reason)
	if reason == "" {
		reason = db.DRQuarantineCausePromote
	}

	// Phase 2: Stage and verify restored databases + run atomic promote fencing on staged DBs BEFORE swapping live DBs.
	hubStage, err := uniqueStagedDBName("h")
	if err != nil {
		return promoteResult{}, err
	}
	hubStageOwned := true
	defer func() {
		if hubStageOwned {
			dCtx, dCancel := context.WithTimeout(context.Background(), 30*time.Second)
			_ = backup.DropDatabase(dCtx, hubTarget, hubStage)
			dCancel()
		}
	}()
	if err := stageAndVerifyDatabase(ctx, hubTarget, hubStage, extracted, manifest.Hub, ""); err != nil {
		return promoteResult{}, err
	}

	var mgrStage string
	mgrStageOwned := false
	defer func() {
		if mgrStageOwned && mgrStage != "" {
			dCtx, dCancel := context.WithTimeout(context.Background(), 30*time.Second)
			_ = backup.DropDatabase(dCtx, mgrTarget, mgrStage)
			dCancel()
		}
	}()
	if manifest.Manager != nil {
		mgrStage, err = uniqueStagedDBName("m")
		if err != nil {
			return promoteResult{}, err
		}
		mgrStageOwned = true
		mgrKey := ""
		if manifest.ManagerKeyFingerprint != "" {
			mgrKey = filepath.Join(extracted, filepath.FromSlash(drMgrKeyName))
		}
		if err := stageAndVerifyDatabase(ctx, mgrTarget, mgrStage, extracted, *manifest.Manager, mgrKey); err != nil {
			return promoteResult{}, err
		}
	}

	now := time.Now().UTC()
	var mgrPromoteRes *db.DRPromoteManagerResult
	if manifest.Manager != nil {
		mgrStageURL, err := backup.WithDatabase(mgrTarget.URL, mgrStage)
		if err != nil {
			return promoteResult{}, err
		}
		mgrDB, err := db.Open(ctx, mgrStageURL, db.ManagerSet)
		if err != nil {
			return promoteResult{}, fmt.Errorf("open staged manager database: %w", err)
		}
		mRes, pErr := mgrDB.PromoteManagerDBTx(ctx, promoteRef, operator, reason, now)
		mgrDB.Close()
		if pErr != nil {
			return promoteResult{}, fmt.Errorf("promote manager database: %w", pErr)
		}
		mgrPromoteRes = &mRes
	}

	hubStageURL, err := backup.WithDatabase(hubTarget.URL, hubStage)
	if err != nil {
		return promoteResult{}, err
	}
	hubSet := db.HubSet
	// Support combined single-database deployments where manager tables live in the hub DB.
	combinedMgr := false
	if manifest.Manager == nil {
		combinedMgr, err = hasManagerDRTables(ctx, hubTarget, hubStage)
		if err != nil {
			return promoteResult{}, err
		}
		if combinedMgr {
			hubSet = db.AllSets
		}
	}
	hubDB, err := db.Open(ctx, hubStageURL, hubSet)
	if err != nil {
		return promoteResult{}, fmt.Errorf("open staged hub database: %w", err)
	}
	if combinedMgr {
		mRes, pErr := hubDB.PromoteManagerDBTx(ctx, promoteRef, operator, reason, now)
		if pErr != nil {
			hubDB.Close()
			return promoteResult{}, fmt.Errorf("promote combined manager tables: %w", pErr)
		}
		mgrPromoteRes = &mRes
	}
	hubPromoteRes, pErr := hubDB.PromoteHubDBTx(ctx, promoteRef, opts.selfHubID, operator, reason, "")
	hubDB.Close()
	if pErr != nil {
		return promoteResult{}, fmt.Errorf("promote hub database: %w", pErr)
	}

	// Phase 3: Atomically swap staged, already-quarantined databases into live target names.
	// Transfer staged-DB ownership to SwapStagedDatabases BEFORE invoking it so a confused
	// rollback outcome never has its staged database blindly dropped by our defers.
	hubStageOwned = false
	mgrStageOwned = false
	prevHub, prevMgr, err := backup.SwapStagedDatabases(ctx, hubTarget, hubStage, mgrTarget, mgrStage, manifest.Manager != nil)
	if err != nil {
		return promoteResult{}, fmt.Errorf("swap staged DR databases: %w", err)
	}

	// Phase 4: Restore runtime artifacts (sealing keys, hub.json, manager.json, TLS) safely into --home.
	var tlsPin string
	if opts.home != "" {
		prevSummary := fmt.Sprintf("previous_hub_db=%q previous_manager_db=%q", prevHub, prevMgr)
		if err := restoreRuntimeArtifacts(extracted, opts.home, manifest); err != nil {
			return promoteResult{}, fmt.Errorf("databases promoted (%s, %s), but restoring runtime artifacts failed: %w", promoteRef, prevSummary, err)
		}
		switch {
		case opts.tlsCert != "":
			if err := installTLSPair(opts.home, replacementCertBytes, replacementKeyBytes); err != nil {
				return promoteResult{}, fmt.Errorf("databases promoted (%s, %s), but installing replacement TLS keypair failed: %w", promoteRef, prevSummary, err)
			}
			tlsPin = replacementPin
		case opts.promoteNextTLS:
			if err := installTLSPair(opts.home, nextCertBytes, nextKeyBytes); err != nil {
				return promoteResult{}, fmt.Errorf("databases promoted (%s, %s), but promoting next TLS keypair failed: %w", promoteRef, prevSummary, err)
			}
			_ = os.Remove(filepath.Join(opts.home, "tls", "hub.next.crt"))
			_ = os.Remove(filepath.Join(opts.home, "tls", "hub.next.key"))
			tlsPin = nextPin
		default:
			certPath := filepath.Join(opts.home, "tls", "hub.crt")
			keyPath := filepath.Join(opts.home, "tls", "hub.key")
			if fi, err := os.Lstat(certPath); err == nil && fi.Mode().IsRegular() {
				_, keyBuf, pin, err := loadAndVerifyTLSPair(certPath, keyPath)
				clear(keyBuf)
				if err == nil {
					tlsPin = pin
				}
			}
		}
	}

	dbs := []string{"hub"}
	if manifest.Manager != nil || combinedMgr {
		dbs = append(dbs, "manager")
	}
	var unresolved int64
	if mgrPromoteRes != nil {
		unresolved = mgrPromoteRes.UnresolvedUncertain
	}
	return promoteResult{
		Mode:                promoteModeArchive,
		Archive:             opts.archive,
		ArchiveSHA256:       archiveSHA,
		PromoteRef:          promoteRef,
		Databases:           dbs,
		PreviousHubDB:       prevHub,
		PreviousManagerDB:   prevMgr,
		Hub:                 hubPromoteRes,
		Manager:             mgrPromoteRes,
		UnresolvedUncertain: unresolved,
		TLSPin:              tlsPin,
		TLSPromotedFromNext: opts.promoteNextTLS,
		QuarantineActive:    true,
	}, nil
}

// Hooks for unit testing PostgreSQL recovery state and pg_promote paths without requiring a standby cluster.
var (
	queryPGInRecovery = func(ctx context.Context, conn *pgx.Conn) (bool, error) {
		var inRecovery bool
		err := conn.QueryRow(ctx, `SELECT pg_is_in_recovery()`).Scan(&inRecovery)
		return inRecovery, err
	}
	execPGPromote = func(ctx context.Context, conn *pgx.Conn, waitSeconds int) (bool, error) {
		var promoted bool
		err := conn.QueryRow(ctx, `SELECT pg_promote(true, $1)`, waitSeconds).Scan(&promoted)
		return promoted, err
	}
	probeLocalHubRunning = isLocalHubRunning
	tagDRPromoteMode     = tagPromoteEventMode
)

func promoteInPlace(ctx context.Context, opts promoteOpts) (promoteResult, error) {
	if opts.archive != "" {
		return promoteResult{}, errors.New("--in-place cannot be combined with --archive")
	}
	if opts.key.keyFile != "" || opts.key.passphraseEnv != "" {
		return promoteResult{}, errors.New("--in-place cannot be combined with --key-file or --passphrase-env")
	}
	if opts.promoteNextTLS && (opts.tlsCert != "" || opts.tlsKey != "") {
		return promoteResult{}, errors.New("--promote-next-tls cannot be combined with --tls-cert or --tls-key")
	}
	if (opts.tlsCert != "") != (opts.tlsKey != "") {
		return promoteResult{}, errors.New("--tls-cert and --tls-key must be provided together")
	}
	if opts.databaseURL != "" && !opts.homeExplicit && opts.home == identity.HomeDir() {
		opts.home = ""
	}
	if opts.home == "" && (opts.tlsCert != "" || opts.promoteNextTLS) {
		return promoteResult{}, errors.New("--home is required with --tls-cert, --tls-key, or --promote-next-tls")
	}

	var replacementCertBytes, replacementKeyBytes []byte
	defer func() { clear(replacementKeyBytes) }()
	var replacementPin string
	if opts.tlsCert != "" {
		var err error
		replacementCertBytes, replacementKeyBytes, replacementPin, err = loadAndVerifyTLSPair(opts.tlsCert, opts.tlsKey)
		if err != nil {
			return promoteResult{}, fmt.Errorf("verify replacement TLS keypair: %w", err)
		}
	}

	var nextCertBytes, nextKeyBytes []byte
	defer func() { clear(nextKeyBytes) }()
	var nextPin string
	var existingTLSPin string
	if opts.home != "" {
		if err := validateInPlaceHomePaths(opts.home); err != nil {
			return promoteResult{}, err
		}
		if opts.promoteNextTLS {
			nextCertPath, nextKeyPath, err := locateInPlaceNextTLSPair(opts.home)
			if err != nil {
				return promoteResult{}, err
			}
			nextCertBytes, nextKeyBytes, nextPin, err = loadAndVerifyTLSPair(nextCertPath, nextKeyPath)
			if err != nil {
				return promoteResult{}, fmt.Errorf("verify next TLS keypair: %w", err)
			}
		} else if opts.tlsCert == "" {
			pin, err := verifyExistingInPlaceTLSPair(opts.home)
			if err != nil {
				return promoteResult{}, err
			}
			existingTLSPin = pin
		}
	}

	if opts.timeout <= 0 {
		opts.timeout = defaultDRTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, opts.timeout)
	defer cancel()

	// Refuse if a local hub process configured for --home is currently running,
	// or if the local hub health probe cannot definitively confirm it is stopped.
	if opts.home != "" {
		running, addr, probeErr := probeLocalHubRunning(ctx, opts.home)
		if probeErr != nil {
			return promoteResult{}, fmt.Errorf("cannot verify that local hub for %s at %s is stopped: %w; stop the hub and confirm nothing is listening on that address before running 'personad dr promote --in-place'", opts.home, addr, probeErr)
		}
		if running {
			return promoteResult{}, fmt.Errorf("local hub for %s is still running at %s; stop it before running 'personad dr promote --in-place'", opts.home, addr)
		}
	}

	hubTarget, mgrTarget, hasMgr, err := resolveLiveTargets(ctx, opts.targetOpts)
	if err != nil {
		return promoteResult{}, err
	}

	// Phase 1: Read-only pre-flight checks BEFORE promoting Postgres or mutating any database.
	// Note that ReadDRWatermarkTx, hasManagerDRTables, and verifyManagerSealingKey are all read-only
	// and succeed even on a hot-standby PostgreSQL instance (pg_is_in_recovery() = true), so any
	// uninitialized schema, missing/corrupt sealing key, or mismatched fingerprint fails closed
	// with zero changes to PostgreSQL recovery state or data.
	hubConn, err := backup.Connect(ctx, hubTarget, hubTarget.Database, "personad-dr-promote")
	if err != nil {
		return promoteResult{}, err
	}
	defer func() { _ = hubConn.Close(context.WithoutCancel(ctx)) }()

	hubInRecovery, err := queryPGInRecovery(ctx, hubConn)
	if err != nil {
		return promoteResult{}, fmt.Errorf("check hub PostgreSQL recovery state: %w", err)
	}
	if hubInRecovery && !opts.promotePG {
		return promoteResult{}, errors.New("hub PostgreSQL database is still in recovery (pg_is_in_recovery() = true); promote PostgreSQL first or pass --promote-pg")
	}

	var hubWM db.DRWatermark
	if err := pgx.BeginTxFunc(ctx, hubConn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var rErr error
		hubWM, rErr = db.ReadDRWatermarkTx(ctx, tx, "hub")
		return rErr
	}); err != nil {
		return promoteResult{}, fmt.Errorf("verify hub database watermark: %w", err)
	}
	_ = hubWM

	combinedMgr := false
	if !hasMgr {
		movedOut, err := queryManagerMovedDirection(ctx, hubConn, "out")
		if err != nil {
			return promoteResult{}, fmt.Errorf("check hub manager_moved state: %w", err)
		}
		if movedOut {
			return promoteResult{}, errors.New("manager data moved out of the hub database (manager_moved direction='out'); refusing to promote stale shared manager tables — pass --manager-database-url for the live manager database")
		}
		if err := hubConn.QueryRow(ctx, `SELECT to_regclass('public.manager_dr_quarantine') IS NOT NULL AND to_regclass('public.dr_uncertain_side_effects') IS NOT NULL`).Scan(&combinedMgr); err != nil {
			return promoteResult{}, fmt.Errorf("check combined manager tables: %w", err)
		}
	}

	var mgrConn *pgx.Conn
	var mgrInRecovery bool
	var mgrWM db.DRWatermark
	if hasMgr {
		mgrConn, err = backup.Connect(ctx, mgrTarget, mgrTarget.Database, "personad-dr-promote")
		if err != nil {
			return promoteResult{}, err
		}
		defer func() { _ = mgrConn.Close(context.WithoutCancel(ctx)) }()

		mgrInRecovery, err = queryPGInRecovery(ctx, mgrConn)
		if err != nil {
			return promoteResult{}, fmt.Errorf("check manager PostgreSQL recovery state: %w", err)
		}
		if mgrInRecovery && !opts.promotePG {
			return promoteResult{}, errors.New("manager PostgreSQL database is still in recovery (pg_is_in_recovery() = true); promote PostgreSQL first or pass --promote-pg")
		}
		if err := pgx.BeginTxFunc(ctx, mgrConn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			var rErr error
			mgrWM, rErr = db.ReadDRWatermarkTx(ctx, tx, "manager")
			return rErr
		}); err != nil {
			return promoteResult{}, fmt.Errorf("verify manager database watermark: %w", err)
		}
	} else if combinedMgr {
		if err := pgx.BeginTxFunc(ctx, hubConn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			var rErr error
			mgrWM, rErr = db.ReadDRWatermarkTx(ctx, tx, "manager")
			return rErr
		}); err != nil {
			return promoteResult{}, fmt.Errorf("verify combined manager watermark: %w", err)
		}
	}

	if err := verifyInPlaceHomeKeys(ctx, opts.home, hasMgr || combinedMgr, mgrConn, hubConn, mgrWM.SealingKey); err != nil {
		return promoteResult{}, err
	}

	// Phase 2: Optionally promote standby PostgreSQL instance(s) out of recovery.
	pgPromoted := false
	waitSec := pgPromoteWaitSeconds(ctx)
	if hubInRecovery {
		if err := promotePGOutOfRecovery(ctx, hubConn, "hub", waitSec); err != nil {
			return promoteResult{}, err
		}
		pgPromoted = true
	}
	if mgrConn != nil {
		// Re-check manager recovery state after hub promotion (they often share the same PG cluster).
		stillInRec, err := queryPGInRecovery(ctx, mgrConn)
		if err != nil {
			return promoteResult{}, fmt.Errorf("re-check manager PostgreSQL recovery state: %w", err)
		}
		if stillInRec {
			if err := promotePGOutOfRecovery(ctx, mgrConn, "manager", waitSec); err != nil {
				return promoteResult{}, err
			}
			pgPromoted = true
		}
	}
	// Close pre-flight connections before opening pooled db.DB handles for transactional promotion.
	_ = hubConn.Close(context.WithoutCancel(ctx))
	if mgrConn != nil {
		_ = mgrConn.Close(context.WithoutCancel(ctx))
	}

	promoteRef := strings.TrimSpace(opts.promoteRef)
	if promoteRef == "" {
		promoteRef = newPromoteRef()
	}
	operator := strings.TrimSpace(opts.operator)
	if operator == "" {
		operator = "dr-promote"
	}
	reason := strings.TrimSpace(opts.reason)
	if reason == "" {
		reason = db.DRQuarantineCausePromote
	}

	// Phase 3: Run atomic DR promotion transactions directly on the writable databases.
	now := time.Now().UTC()
	var mgrPromoteRes *db.DRPromoteManagerResult
	if hasMgr {
		mgrDB, err := db.Open(ctx, mgrTarget.URL, db.ManagerSet)
		if err != nil {
			return promoteResult{}, fmt.Errorf("open manager database: %w", err)
		}
		mRes, pErr := mgrDB.PromoteManagerDBTx(ctx, promoteRef, operator, reason, now)
		mgrDB.Close()
		if pErr != nil {
			return promoteResult{}, fmt.Errorf("promote manager database: %w", pErr)
		}
		// Best-effort post-commit audit tagging with a short bounded timeout so a
		// stalled update cannot consume the command context needed for hub fencing.
		tagPromoteEventModeBestEffort(ctx, mgrTarget, "manager", mRes.EventSeq, promoteModeInPlace)
		mgrPromoteRes = &mRes
	}

	hubSet := db.HubSet
	if combinedMgr {
		hubSet = db.AllSets
	}
	hubDB, err := db.Open(ctx, hubTarget.URL, hubSet)
	if err != nil {
		return promoteResult{}, fmt.Errorf("open hub database: %w", err)
	}
	if combinedMgr {
		mRes, pErr := hubDB.PromoteManagerDBTx(ctx, promoteRef, operator, reason, now)
		if pErr != nil {
			hubDB.Close()
			return promoteResult{}, fmt.Errorf("promote combined manager tables: %w", pErr)
		}
		tagPromoteEventModeBestEffort(ctx, hubTarget, "manager", mRes.EventSeq, promoteModeInPlace)
		mgrPromoteRes = &mRes
	}
	hubPromoteRes, pErr := hubDB.PromoteHubDBTx(ctx, promoteRef, opts.selfHubID, operator, reason, "")
	hubDB.Close()
	if pErr != nil {
		return promoteResult{}, fmt.Errorf("promote hub database: %w", pErr)
	}
	tagPromoteEventModeBestEffort(ctx, hubTarget, "hub", hubPromoteRes.EventSeq, promoteModeInPlace)

	// Phase 4: Apply optional TLS changes in --home.
	tlsPin := existingTLSPin
	if opts.home != "" {
		switch {
		case opts.tlsCert != "":
			if err := installTLSPair(opts.home, replacementCertBytes, replacementKeyBytes); err != nil {
				return promoteResult{}, fmt.Errorf("databases promoted in place (%s), but installing replacement TLS keypair failed: %w", promoteRef, err)
			}
			tlsPin = replacementPin
		case opts.promoteNextTLS:
			if err := installTLSPair(opts.home, nextCertBytes, nextKeyBytes); err != nil {
				return promoteResult{}, fmt.Errorf("databases promoted in place (%s), but promoting next TLS keypair failed: %w", promoteRef, err)
			}
			_ = os.Remove(filepath.Join(opts.home, "tls", "hub.next.crt"))
			_ = os.Remove(filepath.Join(opts.home, "tls", "hub.next.key"))
			tlsPin = nextPin
		}
	}

	dbs := []string{"hub"}
	if hasMgr || combinedMgr {
		dbs = append(dbs, "manager")
	}
	var unresolved int64
	if mgrPromoteRes != nil {
		unresolved = mgrPromoteRes.UnresolvedUncertain
	}
	return promoteResult{
		Mode:                promoteModeInPlace,
		PromoteRef:          promoteRef,
		Databases:           dbs,
		Hub:                 hubPromoteRes,
		Manager:             mgrPromoteRes,
		UnresolvedUncertain: unresolved,
		TLSPin:              tlsPin,
		TLSPromotedFromNext: opts.promoteNextTLS,
		PGPromoted:          pgPromoted,
		QuarantineActive:    true,
	}, nil
}

func tagPromoteEventModeBestEffort(ctx context.Context, target backup.Target, part string, seq int64, mode string) {
	tCtx, cancel := context.WithTimeout(ctx, promoteEventTagTimeout)
	defer cancel()
	_ = tagDRPromoteMode(tCtx, target, part, seq, mode)
}

func tagPromoteEventMode(ctx context.Context, target backup.Target, part string, seq int64, mode string) error {
	if seq <= 0 || mode == "" {
		return nil
	}
	eTable, err := db.DREventsTable(part)
	if err != nil {
		return err
	}
	conn, err := backup.Connect(ctx, target, target.Database, "personad-dr-promote")
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	_, err = conn.Exec(ctx, `UPDATE `+eTable+` SET detail = detail || jsonb_build_object('mode', $1::text) WHERE seq = $2`, mode, seq)
	return err
}

func pgPromoteWaitSeconds(ctx context.Context) int {
	if deadline, ok := ctx.Deadline(); ok {
		rem := int(time.Until(deadline).Seconds())
		if rem > 0 {
			return min(rem, maxPGPromoteWaitSec)
		}
		return 1
	}
	return defaultPGPromoteWaitSec
}

func promotePGOutOfRecovery(ctx context.Context, conn *pgx.Conn, part string, waitSeconds int) error {
	if waitSeconds <= 0 {
		waitSeconds = defaultPGPromoteWaitSec
	}
	promoted, err := execPGPromote(ctx, conn, waitSeconds)
	if err != nil {
		return fmt.Errorf("promote %s PostgreSQL out of recovery: %w", part, err)
	}
	if !promoted {
		return fmt.Errorf("pg_promote(true, %d) on %s PostgreSQL did not complete before timeout", waitSeconds, part)
	}
	stillInRec, err := queryPGInRecovery(ctx, conn)
	if err != nil {
		return fmt.Errorf("verify %s PostgreSQL exited recovery: %w", part, err)
	}
	if stillInRec {
		return fmt.Errorf("%s PostgreSQL is still in recovery after pg_promote", part)
	}
	return nil
}

func validateInPlaceHomePaths(home string) error {
	homeAbs, err := filepath.Abs(home)
	if err != nil {
		return err
	}
	fi, err := os.Lstat(homeAbs)
	if err != nil {
		return fmt.Errorf("inspect --home %s: %w", homeAbs, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("refusing symlink or non-directory home path %s", homeAbs)
	}
	for _, rel := range []string{
		"hub.json",
		managerconf.SecretKey,
		managerconf.SecretKey + ".prev",
		"managers/assistant/manager.json",
		"managers/assistant/" + managerconf.SecretKey,
		"managers/assistant/" + managerconf.SecretKey + ".prev",
		"tls",
		"tls/hub.crt",
		"tls/hub.key",
		"tls/hub.next.crt",
		"tls/hub.next.key",
	} {
		if err := ensureNoSymlinkPath(homeAbs, rel); err != nil {
			return err
		}
	}
	return nil
}

func locateInPlaceNextTLSPair(home string) (certPath, keyPath string, err error) {
	if err := ensureNoSymlinkPath(home, "tls/hub.next.crt"); err != nil {
		return "", "", err
	}
	if err := ensureNoSymlinkPath(home, "tls/hub.next.key"); err != nil {
		return "", "", err
	}
	certPath = filepath.Join(home, "tls", "hub.next.crt")
	keyPath = filepath.Join(home, "tls", "hub.next.key")
	ci, cErr := os.Lstat(certPath)
	ki, kErr := os.Lstat(keyPath)
	if cErr != nil || kErr != nil {
		return "", "", errors.New("--promote-next-tls requires both tls/hub.next.crt and tls/hub.next.key in the home directory")
	}
	if !ci.Mode().IsRegular() || !ki.Mode().IsRegular() {
		return "", "", fmt.Errorf("refusing non-regular next TLS keypair (%s, %s)", certPath, keyPath)
	}
	return certPath, keyPath, nil
}

func verifyExistingInPlaceTLSPair(home string) (string, error) {
	certPath := filepath.Join(home, "tls", "hub.crt")
	keyPath := filepath.Join(home, "tls", "hub.key")
	_, cErr := os.Lstat(certPath)
	_, kErr := os.Lstat(keyPath)
	if errors.Is(cErr, os.ErrNotExist) && errors.Is(kErr, os.ErrNotExist) {
		return "", nil
	}
	if cErr != nil {
		return "", fmt.Errorf("verify runtime TLS certificate: %w", cErr)
	}
	if kErr != nil {
		return "", fmt.Errorf("verify runtime TLS private key: %w", kErr)
	}
	_, keyBuf, pin, err := loadAndVerifyTLSPair(certPath, keyPath)
	clear(keyBuf)
	if err != nil {
		return "", fmt.Errorf("verify runtime TLS keypair: %w", err)
	}
	return pin, nil
}

const artifactLinkSealInfo = "persona/artifacts/link-seal/v1"

func verifyHubSealingKey(ctx context.Context, conn *pgx.Conn, keyPath string) error {
	var rawKey []byte
	if keyPath != "" {
		var err error
		rawKey, err = secretkey.ReadKey(keyPath)
		if err != nil {
			return fmt.Errorf("verify runtime hub secret.key: %w", err)
		}
		defer clear(rawKey)
	}

	var directSealed []struct {
		source string
		value  string
	}
	for _, spec := range []struct {
		table, col string
	}{
		{"peers", "token"},
		{"connector_credentials", "token"},
	} {
		var hasCol bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass($1) AND attname = $2 AND attnum > 0 AND NOT attisdropped)`, "public."+spec.table, spec.col).Scan(&hasCol); err != nil {
			return err
		}
		if !hasCol {
			continue
		}
		rows, err := conn.Query(ctx, `SELECT `+spec.col+` FROM `+spec.table+` WHERE `+spec.col+` <> ''`)
		if err != nil {
			return err
		}
		vals, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, v := range vals {
			directSealed = append(directSealed, struct {
				source string
				value  string
			}{spec.table + "." + spec.col, v})
		}
	}

	var artifactSealed []string
	var hasArtifactsCol bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('public.published_artifacts') AND attname = 'token_sealed' AND attnum > 0 AND NOT attisdropped)`).Scan(&hasArtifactsCol); err != nil {
		return err
	}
	if hasArtifactsCol {
		rows, err := conn.Query(ctx, `SELECT token_sealed FROM published_artifacts WHERE token_sealed <> ''`)
		if err != nil {
			return err
		}
		var errCollect error
		artifactSealed, errCollect = pgx.CollectRows(rows, pgx.RowTo[string])
		if errCollect != nil {
			return errCollect
		}
	}

	totalSealed := len(directSealed) + len(artifactSealed)
	if totalSealed == 0 {
		return nil
	}
	if len(rawKey) == 0 {
		return fmt.Errorf("hub database contains %d sealed credential(s), but runtime hub secret.key is missing (provide --home with the synced secret.key)", totalSealed)
	}
	for i, item := range directSealed {
		if _, err := secretkey.OpenWith(rawKey, item.value); err != nil {
			return fmt.Errorf("runtime hub secret.key cannot decrypt %s value #%d", item.source, i+1)
		}
	}
	if len(artifactSealed) > 0 {
		derived, err := hkdf.Key(sha256.New, rawKey, nil, artifactLinkSealInfo, secretkey.Size)
		if err != nil {
			return fmt.Errorf("derive hub artifact sealing key: %w", err)
		}
		defer clear(derived)
		for i, sealed := range artifactSealed {
			if _, err := secretkey.OpenWith(derived, sealed); err != nil {
				return fmt.Errorf("runtime hub secret.key cannot decrypt published_artifacts.token_sealed value #%d", i+1)
			}
		}
	}
	return nil
}

func verifyInPlaceHomeKeys(ctx context.Context, home string, hasMgr bool, mgrConn, hubConn *pgx.Conn, mgrSealingKeyFP string) error {
	var homeAbs, hubKeyPath string
	if home != "" {
		var err error
		homeAbs, err = filepath.Abs(home)
		if err != nil {
			return err
		}
		candidate := filepath.Join(homeAbs, managerconf.SecretKey)
		if fi, err := os.Lstat(candidate); err == nil {
			if !fi.Mode().IsRegular() {
				return fmt.Errorf("runtime hub %s is not a regular file", managerconf.SecretKey)
			}
			hubKeyPath = candidate
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect runtime hub secret.key: %w", err)
		}
	}
	if err := verifyHubSealingKey(ctx, hubConn, hubKeyPath); err != nil {
		return err
	}

	if !hasMgr {
		return nil
	}
	targetConn := mgrConn
	if targetConn == nil {
		targetConn = hubConn
	}
	var mgrKeyPath string
	if homeAbs != "" {
		mgrKeyPath = managerconf.OwnFile(homeAbs, managerconf.SecretKey)
		if fi, err := os.Lstat(mgrKeyPath); errors.Is(err, os.ErrNotExist) {
			mgrKeyPath = ""
		} else if err != nil {
			return fmt.Errorf("inspect runtime manager secret.key: %w", err)
		} else if !fi.Mode().IsRegular() {
			return fmt.Errorf("runtime manager %s is not a regular file", managerconf.SecretKey)
		}
		if mgrKeyPath != "" {
			if prevInfo, err := os.Lstat(secretkey.PrevPath(mgrKeyPath)); err == nil && !prevInfo.Mode().IsRegular() {
				return fmt.Errorf("runtime manager %s is not a regular file", managerconf.SecretKey+".prev")
			} else if err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("inspect runtime manager secret.key.prev: %w", err)
			}
		}
	}
	return verifyManagerSealingKey(ctx, targetConn, mgrKeyPath, mgrSealingKeyFP)
}

func isLocalHubRunning(ctx context.Context, home string) (bool, string, error) {
	hubURL, token, err := localHubProbeURL(home)
	if err != nil {
		return false, filepath.Join(home, "hub.json"), err
	}
	if hubURL == "" {
		return false, "", nil
	}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tr := &http.Transport{
		Proxy:       nil,
		DialContext: managerconf.CLIDial,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Timeout:   2 * time.Second,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, strings.TrimRight(hubURL, "/")+"/api/v1/health", nil)
	if err != nil {
		return false, hubURL, err
	}
	if token != "" {
		req.Header = managerconf.CLIHubHeaders(req.URL.Path, token)
	}
	resp, err := client.Do(req)
	if err != nil {
		if isDefinitiveLocalHubStoppedErr(err) {
			return false, "", nil
		}
		// Fail closed on ambiguous probe errors (timeout, EOF, connection reset, etc.):
		// a paused or overloaded local hub could still be alive and race DR fencing.
		return false, hubURL, err
	}
	_ = resp.Body.Close()
	// Fail closed on any HTTP response (including 401/403/404/500): something is
	// actively listening on the configured local hub port.
	return true, hubURL, nil
}

// isDefinitiveLocalHubStoppedErr reports whether a probe error proves nothing is
// accepting connections on the configured local hub socket (connection refused, or a
// missing Unix domain socket). Ambiguous errors such as timeouts or connection resets
// return false so the caller fails closed.
func isDefinitiveLocalHubStoppedErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	// Missing Unix domain socket (ENOENT) only when it comes from a dial OpError.
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" && errors.Is(opErr.Err, os.ErrNotExist) {
		return true
	}
	return false
}

func localHubProbeURL(home string) (hubURL, token string, err error) {
	cfgPath := filepath.Join(home, "hub.json")
	raw, err := os.ReadFile(cfgPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("read %s: %w", cfgPath, err)
	}
	var cfg struct {
		Listen string `json:"listen"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return "", "", fmt.Errorf("parse %s: %w", cfgPath, err)
	}
	if strings.TrimSpace(cfg.Listen) == "" && strings.TrimSpace(cfg.Token) == "" {
		return "", "", nil
	}
	u := managerconf.CLIHubURL(cfg.Listen)
	if u == "" {
		return "", "", fmt.Errorf("derive local hub probe URL from %s", cfgPath)
	}
	return u, strings.TrimSpace(cfg.Token), nil
}

func stageAndVerifyDatabase(ctx context.Context, target backup.Target, stagedDB, extracted string, entry drDatabaseEntry, mgrKeyPath string) error {
	if err := backup.CreateDatabase(ctx, target, stagedDB); err != nil {
		return fmt.Errorf("create staged %s database: %w", entry.Part, err)
	}
	if err := backup.RestoreFile(ctx, target, stagedDB, filepath.Join(extracted, filepath.FromSlash(entry.DumpPath))); err != nil {
		return fmt.Errorf("restore %s dump into staged database: %w", entry.Part, err)
	}
	conn, err := backup.Connect(ctx, target, stagedDB, "personad-dr-promote")
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	var restored db.DRWatermark
	if err := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var rErr error
		restored, rErr = db.ReadDRWatermarkTx(ctx, tx, entry.Part)
		return rErr
	}); err != nil {
		return err
	}
	if err := compareWatermarks(entry.Watermark, restored); err != nil {
		return fmt.Errorf("%s watermark mismatch: %w", entry.Part, err)
	}
	if entry.Part == "manager" {
		return verifyManagerSealingKey(ctx, conn, mgrKeyPath, restored.SealingKey)
	}
	return nil
}

func hasManagerDRTables(ctx context.Context, target backup.Target, database string) (bool, error) {
	conn, err := backup.Connect(ctx, target, database, "personad-dr-promote")
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	movedOut, err := queryManagerMovedDirection(ctx, conn, "out")
	if err != nil {
		return false, err
	}
	if movedOut {
		return false, nil
	}
	var ok bool
	err = conn.QueryRow(ctx, `SELECT to_regclass('public.manager_dr_quarantine') IS NOT NULL AND to_regclass('public.dr_uncertain_side_effects') IS NOT NULL`).Scan(&ok)
	return ok, err
}

func verifyBundledTLSCerts(extracted string, m *drManifest) error {
	for name, want := range m.TLSCerts {
		if strings.Contains(name, "/") || strings.Contains(name, "\\") || name == "" || name == "." || name == ".." {
			return fmt.Errorf("invalid TLS certificate name %q in manifest", name)
		}
		p := filepath.Join(extracted, "runtime", "tls", name)
		got, _, err := sha256File(p)
		if err != nil {
			return fmt.Errorf("read bundled TLS cert %s: %w", name, err)
		}
		if got != want {
			return fmt.Errorf("bundled TLS cert %s SHA-256 mismatch", name)
		}
	}
	return nil
}

const maxDRTLSFileBytes = 1 << 20

func readRegularFileBounded(filePath string, maxBytes int64, require0600 bool) ([]byte, error) {
	li, err := os.Lstat(filePath)
	if err != nil {
		return nil, err
	}
	if !li.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing non-regular file %s", filePath)
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(li, fi) || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("file %s changed or is not a regular file", filePath)
	}
	if require0600 && runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("private key file %s has overly permissive mode %04o (require 0600)", filePath, fi.Mode().Perm())
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		clear(data)
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		clear(data)
		return nil, fmt.Errorf("file %s exceeds max size of %d bytes", filePath, maxBytes)
	}
	return data, nil
}

func ensureNoSymlinkPath(root, rel string) error {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	if fi, err := os.Lstat(rootAbs); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return fmt.Errorf("refusing symlink or non-directory home path %s", rootAbs)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if rel == "" || rel == "." {
		return nil
	}
	cur := rootAbs
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for i, part := range parts {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink path %s", cur)
		}
		if i < len(parts)-1 && !fi.IsDir() {
			return fmt.Errorf("refusing non-directory parent path %s", cur)
		}
	}
	return nil
}

func locateNextTLSPair(extracted, home string) (certPath, keyPath string, err error) {
	candidates := [][2]string{
		{filepath.Join(extracted, "runtime", "tls", "hub.next.crt"), filepath.Join(extracted, "runtime", "tls", "hub.next.key")},
	}
	if home != "" {
		if err := ensureNoSymlinkPath(home, "tls"); err != nil {
			return "", "", err
		}
		candidates = append(candidates, [2]string{
			filepath.Join(home, "tls", "hub.next.crt"),
			filepath.Join(home, "tls", "hub.next.key"),
		})
	}
	for _, pair := range candidates {
		ci, cErr := os.Lstat(pair[0])
		ki, kErr := os.Lstat(pair[1])
		if cErr == nil && kErr == nil {
			if !ci.Mode().IsRegular() || !ki.Mode().IsRegular() {
				return "", "", fmt.Errorf("refusing non-regular next TLS keypair (%s, %s)", pair[0], pair[1])
			}
			return pair[0], pair[1], nil
		}
	}
	return "", "", errors.New("--promote-next-tls requires both tls/hub.next.crt and tls/hub.next.key in the archive or home directory")
}

func loadAndVerifyTLSPair(certPath, keyPath string) (certBytes, keyBytes []byte, pin string, err error) {
	certBytes, err = readRegularFileBounded(certPath, maxDRTLSFileBytes, false)
	if err != nil {
		return nil, nil, "", err
	}
	keyBytes, err = readRegularFileBounded(keyPath, maxDRTLSFileBytes, true)
	if err != nil {
		return nil, nil, "", err
	}
	cert, err := tls.X509KeyPair(certBytes, keyBytes)
	if err != nil {
		clear(keyBytes)
		return nil, nil, "", err
	}
	if cert.Leaf == nil {
		clear(keyBytes)
		return nil, nil, "", errors.New("TLS keypair has no parsed leaf certificate")
	}
	pin = link.Pin(cert.Leaf)
	if pin == "" {
		clear(keyBytes)
		return nil, nil, "", errors.New("failed to derive SPKI pin for TLS certificate")
	}
	return certBytes, keyBytes, pin, nil
}

func stageTempFile0600(dir, pattern string, data []byte) (string, error) {
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := errors.Join(tmp.Sync(), tmp.Close()); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	return tmpName, nil
}

func installTLSPair(home string, certBytes, keyBytes []byte) error {
	if err := ensureNoSymlinkPath(home, "tls/hub.key"); err != nil {
		return err
	}
	if err := ensureNoSymlinkPath(home, "tls/hub.crt"); err != nil {
		return err
	}
	tlsDir := filepath.Join(home, "tls")
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(tlsDir, 0o700); err != nil {
		return err
	}
	keyDst := filepath.Join(tlsDir, "hub.key")
	crtDst := filepath.Join(tlsDir, "hub.crt")

	var priorKey []byte
	hadPriorKey := false
	if _, err := os.Lstat(keyDst); err == nil {
		if b, rErr := readRegularFileBounded(keyDst, maxDRTLSFileBytes, false); rErr == nil {
			priorKey = b
			hadPriorKey = true
		}
	}
	defer func() { clear(priorKey) }()

	keyTmp, err := stageTempFile0600(tlsDir, ".persona-dr-key-*", keyBytes)
	if err != nil {
		return err
	}
	defer os.Remove(keyTmp)
	crtTmp, err := stageTempFile0600(tlsDir, ".persona-dr-crt-*", certBytes)
	if err != nil {
		return err
	}
	defer os.Remove(crtTmp)

	if err := os.Rename(keyTmp, keyDst); err != nil {
		return err
	}
	if err := os.Rename(crtTmp, crtDst); err != nil {
		if hadPriorKey {
			_ = atomicWrite0600(keyDst, priorKey)
		} else {
			_ = os.Remove(keyDst)
		}
		return err
	}
	return secretkey.SyncDir(tlsDir)
}

func restoreRuntimeArtifacts(extracted, home string, m *drManifest) error {
	homeAbs, err := filepath.Abs(home)
	if err != nil {
		return err
	}
	if err := ensureNoSymlinkPath(homeAbs, ""); err != nil {
		return err
	}
	if err := os.MkdirAll(homeAbs, 0o700); err != nil {
		return err
	}
	for _, f := range m.Files {
		if !strings.HasPrefix(f.Path, "runtime/") {
			continue
		}
		rel := strings.TrimPrefix(f.Path, "runtime/")
		cleanRel := path.Clean(rel)
		if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") || strings.HasPrefix(cleanRel, "/") {
			return fmt.Errorf("unsafe runtime artifact path %q", f.Path)
		}
		if err := ensureNoSymlinkPath(homeAbs, cleanRel); err != nil {
			return err
		}
		src := filepath.Join(extracted, filepath.FromSlash(f.Path))
		dst := filepath.Join(homeAbs, filepath.FromSlash(cleanRel))
		data, err := readRegularFileBounded(src, 8<<20, false)
		if err != nil {
			return err
		}
		wErr := atomicWrite0600(dst, data)
		clear(data)
		if wErr != nil {
			return wErr
		}
	}
	return nil
}

func atomicWrite0600(dst string, data []byte) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmpName, err := stageTempFile0600(dir, ".persona-dr-write-*", data)
	if err != nil {
		return err
	}
	defer os.Remove(tmpName)
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	return secretkey.SyncDir(dir)
}

func uniqueStagedDBName(role string) (string, error) {
	var rb [6]byte
	if _, err := io.ReadFull(rand.Reader, rb[:]); err != nil {
		return "", err
	}
	return "persona_dr_staged_" + role + "_" + hex.EncodeToString(rb[:]), nil
}

func newPromoteRef() string {
	var rb [4]byte
	_, _ = io.ReadFull(rand.Reader, rb[:])
	return "dr-" + time.Now().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(rb[:])
}

type uncertainListOpts struct {
	targetOpts
	state      string
	promoteRef string
	limit      int
}

type uncertainListResult struct {
	Database   string                     `json:"database"`
	Unresolved int64                      `json:"unresolved"`
	Items      []db.DRUncertainSideEffect `json:"items"`
}

func listUncertainSideEffects(ctx context.Context, opts uncertainListOpts) (uncertainListResult, error) {
	target, err := resolveManagerOrCombinedTarget(ctx, opts.targetOpts)
	if err != nil {
		return uncertainListResult{}, err
	}
	d, err := db.AttachReadOnly(ctx, target.URL, db.ManagerSet)
	if err != nil {
		return uncertainListResult{}, err
	}
	defer d.Close()
	items, err := d.ListDRUncertainSideEffects(ctx, opts.promoteRef, opts.state, opts.limit)
	if err != nil {
		return uncertainListResult{}, err
	}
	unresolved, err := d.CountUnresolvedDRUncertain(ctx, opts.promoteRef)
	if err != nil {
		return uncertainListResult{}, err
	}
	if items == nil {
		items = []db.DRUncertainSideEffect{}
	}
	return uncertainListResult{Database: target.Database, Unresolved: unresolved, Items: items}, nil
}

type uncertainResolveOpts struct {
	targetOpts
	seq      int64
	state    string
	operator string
	note     string
}

type uncertainResolveResult struct {
	Database   string `json:"database"`
	Seq        int64  `json:"seq"`
	State      string `json:"state"`
	Unresolved int64  `json:"unresolved"`
}

func resolveUncertainSideEffect(ctx context.Context, opts uncertainResolveOpts) (uncertainResolveResult, error) {
	if opts.seq <= 0 {
		return uncertainResolveResult{}, errors.New("--seq must be a positive integer")
	}
	state := strings.TrimSpace(opts.state)
	if state != db.DRUncertainStateConfirmedSent && state != db.DRUncertainStateDiscarded && state != db.DRUncertainStateReconciled {
		return uncertainResolveResult{}, errors.New("--state must be confirmed_sent, discarded, or reconciled")
	}
	target, err := resolveManagerOrCombinedTarget(ctx, opts.targetOpts)
	if err != nil {
		return uncertainResolveResult{}, err
	}
	d, err := db.Attach(ctx, target.URL, db.ManagerSet)
	if err != nil {
		return uncertainResolveResult{}, err
	}
	defer d.Close()
	note := strings.TrimSpace(opts.note)
	if op := strings.TrimSpace(opts.operator); op != "" {
		if note != "" {
			note = "[" + op + "] " + note
		} else {
			note = "[" + op + "]"
		}
	}
	updated, err := d.ResolveDRUncertainSideEffect(ctx, opts.seq, state, note)
	if err != nil {
		return uncertainResolveResult{}, err
	}
	if !updated {
		return uncertainResolveResult{}, fmt.Errorf("uncertain side effect seq=%d not found or already resolved", opts.seq)
	}
	unresolved, err := d.CountUnresolvedDRUncertain(ctx, "")
	if err != nil {
		return uncertainResolveResult{}, err
	}
	return uncertainResolveResult{Database: target.Database, Seq: opts.seq, State: state, Unresolved: unresolved}, nil
}

type unquarantineOpts struct {
	targetOpts
	confirm         bool
	operator        string
	forceUnresolved bool
	forceSelfFenced bool
	hubURL          string
	token           string
}

type unquarantineResult struct {
	HubCleared          bool  `json:"hub_cleared"`
	ManagerCleared      bool  `json:"manager_cleared"`
	UnresolvedUncertain int64 `json:"unresolved_uncertain"`
	HubNotified         bool  `json:"hub_notified"`
}

func runUnquarantineOp(ctx context.Context, opts unquarantineOpts) (unquarantineResult, error) {
	if !opts.confirm {
		return unquarantineResult{}, errors.New("refusing to lift DR quarantine without --confirm")
	}
	hubURL := strings.TrimSpace(opts.hubURL)
	token := strings.TrimSpace(opts.token)
	explicitHub := hubURL != "" || token != ""
	if (hubURL != "") != (token != "") {
		return unquarantineResult{}, errors.New("--hub-url and --token must be provided together")
	}
	if hubURL != "" {
		if err := validateDRHubURL(hubURL); err != nil {
			return unquarantineResult{}, err
		}
	}
	if opts.databaseURL != "" && !opts.homeExplicit && opts.home == identity.HomeDir() {
		opts.home = ""
	}
	operator := strings.TrimSpace(opts.operator)
	if operator == "" {
		operator = "dr-cli"
	}
	hubTarget, mgrTarget, hasMgr, err := resolveLiveTargets(ctx, opts.targetOpts)
	if err != nil {
		return unquarantineResult{}, err
	}
	combinedMgr := false
	if !hasMgr {
		combinedMgr, err = hasManagerDRTables(ctx, hubTarget, hubTarget.Database)
		if err != nil {
			return unquarantineResult{}, err
		}
	}

	hubSet := db.HubSet
	if combinedMgr {
		hubSet = db.AllSets
	}
	hubDB, err := db.Attach(ctx, hubTarget.URL, hubSet)
	if err != nil {
		return unquarantineResult{}, err
	}
	defer hubDB.Close()

	var mgrDB *db.DB
	if hasMgr {
		mgrDB, err = db.Attach(ctx, mgrTarget.URL, db.ManagerSet)
		if err != nil {
			return unquarantineResult{}, err
		}
		defer mgrDB.Close()
	} else if combinedMgr {
		mgrDB = hubDB
	}

	hubQ, err := hubDB.GetDRQuarantineFor(ctx, "hub")
	if err != nil {
		return unquarantineResult{}, err
	}
	var mgrQ db.DRQuarantine
	var unresolved int64
	if mgrDB != nil {
		mgrQ, err = mgrDB.GetDRQuarantineFor(ctx, "manager")
		if err != nil {
			return unquarantineResult{}, err
		}
		unresolved, err = mgrDB.CountUnresolvedDRUncertain(ctx, "")
		if err != nil {
			return unquarantineResult{}, err
		}
	}
	if hubQ.Active && hubQ.Cause == db.DRQuarantineCauseSelfFenced && !opts.forceSelfFenced {
		return unquarantineResult{}, fmt.Errorf(
			"hub is self-fenced (local_term=%d observed_term=%d from=%s); verify stale primary isolation and pass --force-self-fenced",
			hubQ.LocalTerm, hubQ.ObservedTerm, hubQ.ObservedFrom)
	}
	if mgrQ.Active && mgrQ.Cause == db.DRQuarantineCauseSelfFenced && !opts.forceSelfFenced {
		return unquarantineResult{}, fmt.Errorf(
			"manager is self-fenced (promote_ref=%s); verify stale primary isolation and pass --force-self-fenced",
			mgrQ.PromoteRef)
	}
	if unresolved > 0 && !opts.forceUnresolved {
		return unquarantineResult{}, fmt.Errorf(
			"%d unresolved uncertain side effect(s) remain; inspect with 'personad dr uncertain list' and resolve them, or pass --force-unresolved",
			unresolved)
	}

	now := time.Now().UTC()
	detail, _ := json.Marshal(struct {
		ForceUnresolved bool  `json:"force_unresolved,omitempty"`
		ForceSelfFenced bool  `json:"force_self_fenced,omitempty"`
		Unresolved      int64 `json:"unresolved,omitempty"`
	}{opts.forceUnresolved, opts.forceSelfFenced, unresolved})

	res := unquarantineResult{UnresolvedUncertain: unresolved}
	if mgrDB != nil && mgrQ.Active {
		cleared := db.DRQuarantine{
			Active: false, Cause: db.DRQuarantineCauseNone, PromoteRef: mgrQ.PromoteRef,
			LocalTerm: mgrQ.LocalTerm, ObservedTerm: mgrQ.ObservedTerm, ObservedFrom: mgrQ.ObservedFrom,
			Reason: "unquarantined", Operator: operator, ActivatedAt: mgrQ.ActivatedAt, LiftedAt: now, UpdatedAt: now,
		}
		if err := mgrDB.SetDRQuarantineFor(ctx, "manager", cleared); err != nil {
			return unquarantineResult{}, err
		}
		if _, err := mgrDB.RecordDREventFor(ctx, "manager", db.DREvent{
			Event: db.DREventKindUnquarantine, Outcome: db.DREventOutcomeOK,
			PromoteRef: mgrQ.PromoteRef, Operator: operator, Detail: detail,
		}); err != nil {
			return unquarantineResult{}, err
		}
		res.ManagerCleared = true
	}

	if hubQ.Active {
		cleared := db.DRQuarantine{
			Active: false, Cause: db.DRQuarantineCauseNone, PromoteRef: hubQ.PromoteRef,
			LocalTerm: hubQ.LocalTerm, ObservedTerm: hubQ.ObservedTerm, ObservedFrom: hubQ.ObservedFrom,
			Reason: "unquarantined", Operator: operator, ActivatedAt: hubQ.ActivatedAt, LiftedAt: now, UpdatedAt: now,
		}
		if err := hubDB.SetDRQuarantineFor(ctx, "hub", cleared); err != nil {
			return unquarantineResult{}, err
		}
		if _, err := hubDB.RecordDREventFor(ctx, "hub", db.DREvent{
			Event: db.DREventKindUnquarantine, Outcome: db.DREventOutcomeOK,
			PromoteRef: hubQ.PromoteRef, Operator: operator, Detail: detail,
		}); err != nil {
			return unquarantineResult{}, err
		}
		res.HubCleared = true
	}

	if !explicitHub && opts.home != "" {
		hubURL, token = localHubCLIAuth(opts.home)
	}
	if hubURL != "" && token != "" {
		if nErr := notifyHubUnquarantine(ctx, hubURL, token, operator, opts.forceUnresolved, opts.forceSelfFenced); nErr != nil {
			var statusErr *drHubStatusError
			if explicitHub || errors.As(nErr, &statusErr) {
				return res, fmt.Errorf("databases cleared, but notifying running hub failed: %w", nErr)
			}
		} else {
			res.HubNotified = true
		}
	}
	return res, nil
}

func resolveManagerOrCombinedTarget(ctx context.Context, opts targetOpts) (backup.Target, error) {
	if opts.managerDatabaseURL != "" {
		return backup.MakeTarget("manager", opts.managerDatabaseURL, opts.managerContainer, "persona-postgres")
	}
	hubTarget, mgrTarget, hasMgr, err := resolveLiveTargets(ctx, opts)
	if err != nil {
		return backup.Target{}, err
	}
	if hasMgr {
		return mgrTarget, nil
	}
	combined, err := hasManagerDRTables(ctx, hubTarget, hubTarget.Database)
	if err != nil {
		return backup.Target{}, err
	}
	if combined {
		return hubTarget, nil
	}
	return backup.Target{}, errors.New("manager database is required; pass --manager-database-url")
}

func localHubCLIAuth(home string) (hubURL, token string) {
	raw, err := os.ReadFile(filepath.Join(home, "hub.json"))
	if err != nil {
		return "", ""
	}
	var cfg struct {
		Listen string `json:"listen"`
		Token  string `json:"token"`
	}
	if json.Unmarshal(raw, &cfg) != nil || strings.TrimSpace(cfg.Token) == "" {
		return "", ""
	}
	u := managerconf.CLIHubURL(cfg.Listen)
	if u == "" {
		return "", ""
	}
	return u, strings.TrimSpace(cfg.Token)
}

type drHubStatusError struct {
	code int
	body string
}

func (e *drHubStatusError) Error() string {
	return fmt.Sprintf("hub returned HTTP %d: %s", e.code, e.body)
}

func validateDRHubURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid --hub-url: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return errors.New("--hub-url must be an http:// or https:// URL with a host and no userinfo")
	}
	return nil
}

func notifyHubUnquarantine(ctx context.Context, baseURL, token, operator string, forceUnresolved, forceSelfFenced bool) error {
	if err := validateDRHubURL(baseURL); err != nil {
		return err
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/api/v1/admin/cli/dr/unquarantine"
	body, err := json.Marshal(struct {
		Confirm         bool   `json:"confirm"`
		Operator        string `json:"operator,omitempty"`
		ForceUnresolved bool   `json:"force_unresolved,omitempty"`
		ForceSelfFenced bool   `json:"force_self_fenced,omitempty"`
	}{true, operator, forceUnresolved, forceSelfFenced})
	if err != nil {
		return err
	}
	nctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(nctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	tr := &http.Transport{
		Proxy:       nil,
		DialContext: managerconf.CLIDial,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return &drHubStatusError{code: resp.StatusCode, body: strings.TrimSpace(string(raw))}
	}
	return nil
}
