package dr

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/secretkey"
)

func generateTestECDSACert(t *testing.T, commonName string) (certPEM, keyPEM []byte, pin string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 64))
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM, link.Pin(leaf)
}

func TestDRPromoteAndUnquarantineFlagValidation(t *testing.T) {
	var out, errOut bytes.Buffer

	// 1. unquarantine refuses without --confirm.
	err := Run(t.Context(), []string{"unquarantine"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Fatalf("expected --confirm refusal, got %v", err)
	}

	// 2. promote rejects conflicting TLS flags.
	keyPath := filepath.Join(t.TempDir(), "dr.key")
	if _, err := generateKeyFile(keyPath, false); err != nil {
		t.Fatal(err)
	}
	err = Run(t.Context(), []string{"promote", "--archive", "/nonexistent", "--key-file", keyPath, "--promote-next-tls", "--tls-cert", "a", "--tls-key", "b"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--promote-next-tls") {
		t.Fatalf("expected TLS flag mutual-exclusion error, got %v", err)
	}

	// 3. uncertain resolve validates --seq and --state.
	err = Run(t.Context(), []string{"uncertain", "resolve", "--seq", "0", "--state", "discarded"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--seq") {
		t.Fatalf("expected --seq validation error, got %v", err)
	}
	err = Run(t.Context(), []string{"uncertain", "resolve", "--seq", "1", "--state", "bogus"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--state") {
		t.Fatalf("expected --state validation error, got %v", err)
	}

	// 4. Usage lists promote, uncertain, and unquarantine.
	out.Reset()
	if err := Run(t.Context(), []string{"--help"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"personad dr promote", "personad dr uncertain list", "personad dr uncertain resolve", "personad dr unquarantine"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("help missing %q: %s", want, out.String())
		}
	}

	// 5. `dr uncertain --help` prints usage and exits 0 (not UsageError).
	out.Reset()
	if err := Run(t.Context(), []string{"uncertain", "--help"}, &out, &errOut); err != nil {
		t.Fatalf("uncertain --help should succeed, got %v", err)
	}
	if !strings.Contains(out.String(), "personad dr uncertain list") {
		t.Fatalf("uncertain --help output missing list: %s", out.String())
	}

	// 6. --hub-url without --token (and invalid scheme / userinfo) rejected with secret redaction.
	err = Run(t.Context(), []string{"unquarantine", "--confirm", "--hub-url", "http://127.0.0.1:18660"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--hub-url and --token") {
		t.Fatalf("expected paired --hub-url/--token error, got %v", err)
	}
	const secretTok = "top-secret-hub-token-xyz"
	err = Run(t.Context(), []string{"unquarantine", "--confirm", "--hub-url", "http://admin:pass@127.0.0.1:18660", "--token", secretTok}, &out, &errOut)
	if err == nil || strings.Contains(err.Error(), secretTok) || strings.Contains(err.Error(), "admin:pass") {
		t.Fatalf("expected sanitized userinfo error, got %v", err)
	}

	// 7. TLS security checks: symlink refusal, 0644 private key refusal, atomic installTLSPair rollback on cert rename failure.
	tlsTestDir := t.TempDir()
	certPEM, keyPEM, _ := generateTestECDSACert(t, "tls-sec")
	certPath := filepath.Join(tlsTestDir, "c.crt")
	keyPermPath := filepath.Join(tlsTestDir, "k.key")
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPermPath, keyPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := loadAndVerifyTLSPair(certPath, keyPermPath); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("expected 0600 private key permission refusal, got %v", err)
	}
	symKey := filepath.Join(tlsTestDir, "sym.key")
	if err := os.Symlink(keyPermPath, symKey); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := loadAndVerifyTLSPair(certPath, symKey); err == nil || !strings.Contains(err.Error(), "non-regular") {
		t.Fatalf("expected symlink refusal in loadAndVerifyTLSPair, got %v", err)
	}

	// Atomic rollback test for installTLSPair: if hub.crt is a directory, rename fails and prior hub.key is restored.
	rbHome := t.TempDir()
	rbTLS := filepath.Join(rbHome, "tls")
	if err := os.MkdirAll(filepath.Join(rbTLS, "hub.crt"), 0o700); err != nil {
		t.Fatal(err)
	}
	priorKeyBytes := []byte("ORIGINAL-PRIOR-KEY-CONTENT")
	if err := os.WriteFile(filepath.Join(rbTLS, "hub.key"), priorKeyBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := installTLSPair(rbHome, certPEM, keyPEM); err == nil {
		t.Fatal("expected installTLSPair error when hub.crt destination is a directory")
	}
	gotKey, err := os.ReadFile(filepath.Join(rbTLS, "hub.key"))
	if err != nil || !bytes.Equal(gotKey, priorKeyBytes) {
		t.Fatalf("installTLSPair did not roll back hub.key on hub.crt rename failure: got=%q err=%v", string(gotKey), err)
	}
}

func TestDRPromoteUncertainAndUnquarantineRealPG(t *testing.T) {
	baseURL := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if baseURL == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	if _, err := exec.LookPath("pg_dump"); err != nil {
		t.Skip("pg_dump not on PATH")
	}
	if _, err := exec.LookPath("pg_restore"); err != nil {
		t.Skip("pg_restore not on PATH")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	var rb [6]byte
	if _, err := rand.Read(rb[:]); err != nil {
		t.Fatal(err)
	}
	sfx := hex.EncodeToString(rb[:])
	srcHubName := "pdr_pr_shub_" + sfx
	srcMgrName := "pdr_pr_smgr_" + sfx
	dstHubName := "pdr_pr_dhub_" + sfx
	dstMgrName := "pdr_pr_dmgr_" + sfx

	srcHubURL := replaceDBName(t, baseURL, srcHubName)
	srcMgrURL := replaceDBName(t, baseURL, srcMgrName)
	dstHubURL := replaceDBName(t, baseURL, dstHubName)
	dstMgrURL := replaceDBName(t, baseURL, dstMgrName)

	srcHubT, err := backup.MakeTarget("hub", srcHubURL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	srcMgrT, err := backup.MakeTarget("manager", srcMgrURL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	dstHubT, err := backup.MakeTarget("hub", dstHubURL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	dstMgrT, err := backup.MakeTarget("manager", dstMgrURL, "", "")
	if err != nil {
		t.Fatal(err)
	}

	for _, pair := range []struct {
		t    backup.Target
		name string
	}{{srcHubT, srcHubName}, {srcMgrT, srcMgrName}} {
		if err := backup.CreateDatabase(ctx, pair.t, pair.name); err != nil {
			t.Fatal(err)
		}
	}
	var parkedHub, parkedMgr string
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer ccancel()
		for _, pair := range []struct {
			t    backup.Target
			name string
		}{
			{srcHubT, srcHubName}, {srcMgrT, srcMgrName},
			{dstHubT, dstHubName}, {dstMgrT, dstMgrName},
			{dstHubT, parkedHub}, {dstMgrT, parkedMgr},
		} {
			if pair.name != "" {
				_ = backup.DropDatabase(cctx, pair.t, pair.name)
			}
		}
	})

	// 1. Seed pre-disaster source Hub and Manager DBs with active in-flight state.
	srcHubDB, err := db.Open(ctx, srcHubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	srcMgrDB, err := db.Open(ctx, srcMgrURL, db.ManagerSet)
	if err != nil {
		srcHubDB.Close()
		t.Fatal(err)
	}
	if err := srcHubDB.SaveMeshGroup(ctx, "hub-primary-1", "hub-primary-1", 5); err != nil {
		t.Fatal(err)
	}
	if err := srcHubDB.SaveBusIdentity(ctx, db.BusIdentity{ID: "assistant", Role: "manager", Name: "Assistant"}, "hash-test-1"); err != nil {
		t.Fatal(err)
	}
	if err := srcHubDB.PutSetting(ctx, "hub.event_log", map[string]any{"seq": 42}); err != nil {
		t.Fatal(err)
	}
	hubConn, err := backup.Connect(ctx, srcHubT, srcHubName, "dr-promote-test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hubConn.Exec(ctx, `UPDATE bus_identities SET bus_epoch = 3, writer_epoch = 2 WHERE id = 'assistant'`); err != nil {
		_ = hubConn.Close(ctx)
		t.Fatal(err)
	}
	_ = hubConn.Close(ctx)

	mgrConn, err := backup.Connect(ctx, srcMgrT, srcMgrName, "dr-promote-test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgrConn.Exec(ctx, `INSERT INTO manager_writer_leases (lease_key, epoch, holder, token, acquired_at, expires_at, released, updated_at)
		VALUES ('assistant.writer_lease', 4, 'old-mgr', 'tok-old', now(), now() + interval '1 hour', false, now())
		ON CONFLICT (lease_key) DO UPDATE SET epoch = 4, released = false`); err != nil {
		_ = mgrConn.Close(ctx)
		t.Fatal(err)
	}
	if err := srcMgrDB.OutboxAdd(ctx, db.OutboxItem{
		ID: "pre-disaster-push-1", Kind: "push", Body: []byte(`{"id":"pre-disaster-push-1","title":"old"}`), CreatedAt: time.Now().UTC(),
	}, 100, time.Now().UTC().Add(-time.Hour)); err != nil {
		_ = mgrConn.Close(ctx)
		t.Fatal(err)
	}
	if err := srcMgrDB.OutboxAdd(ctx, db.OutboxItem{
		ID: "pre-disaster-bc-1", Kind: "broadcast", Body: []byte(`{"type":"delta","conversation":"c1"}`), CreatedAt: time.Now().UTC(),
	}, 100, time.Now().UTC().Add(-time.Hour)); err != nil {
		_ = mgrConn.Close(ctx)
		t.Fatal(err)
	}
	if _, err := srcMgrDB.ClaimSend(ctx, "pre-disaster-send-1", "m1", "s1"); err != nil {
		_ = mgrConn.Close(ctx)
		t.Fatal(err)
	}
	if _, err := mgrConn.Exec(ctx, `INSERT INTO extension_schedules (extension, contribution, installed_at, trigger, next_due, paused_at, run_id, run_due, attempt, lease_token, lease_until, started_at)
		VALUES ('ext1', 'job1', now(), '0 * * * *', now(), NULL, 'run-1', now(), 1, 'lease-tok-1', now() + interval '5 minutes', now())`); err != nil {
		_ = mgrConn.Close(ctx)
		t.Fatal(err)
	}

	// Runtime artifacts including tls/hub.{crt,key} AND tls/hub.next.{crt,key}.
	srcHome := t.TempDir()
	hubKey, err := secretkey.Fresh()
	if err != nil {
		t.Fatal(err)
	}
	mgrKey, err := secretkey.Fresh()
	if err != nil {
		t.Fatal(err)
	}
	if err := secretkey.WriteKeys(filepath.Join(srcHome, "secret.key"), hubKey); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(srcHome, "managers", "assistant"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := secretkey.WriteKeys(filepath.Join(srcHome, "managers", "assistant", "secret.key"), mgrKey); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcHome, "hub.json"), []byte(`{"database_url":"`+srcHubURL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcHome, "managers", "assistant", "manager.json"), []byte(`{"database_url":"`+srcMgrURL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mgrConn.Exec(ctx, `INSERT INTO sealing_key (one, fingerprint) VALUES (true, $1) ON CONFLICT (one) DO UPDATE SET fingerprint = EXCLUDED.fingerprint`, secretkey.Fingerprint(mgrKey)); err != nil {
		_ = mgrConn.Close(ctx)
		t.Fatal(err)
	}
	_ = mgrConn.Close(ctx)

	curCert, curKey, _ := generateTestECDSACert(t, "current-hub")
	nextCert, nextKey, nextPin := generateTestECDSACert(t, "next-dr-hub")
	tlsDir := filepath.Join(srcHome, "tls")
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "hub.crt"), curCert, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "hub.key"), curKey, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "hub.next.crt"), nextCert, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "hub.next.key"), nextKey, 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Take encrypted online backup via CLI.
	workDir := t.TempDir()
	drKeyPath := filepath.Join(workDir, "dr.key")
	if _, err := generateKeyFile(drKeyPath, false); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(workDir, "dr.psdr")
	var out, errOut bytes.Buffer
	if err := Run(ctx, []string{
		"backup", "--output", archivePath, "--key-file", drKeyPath,
		"--home", srcHome, "--database-url", srcHubURL, "--manager-database-url", srcMgrURL, "--json",
	}, &out, &errOut); err != nil {
		t.Fatalf("dr backup failed: %v stderr=%s", err, errOut.String())
	}
	srcHubDB.Close()
	srcMgrDB.Close()

	// 3. Run `personad dr promote --promote-next-tls` onto fresh DR target databases + fresh DR home.
	drHome := t.TempDir()
	out.Reset()
	errOut.Reset()
	if err := Run(ctx, []string{
		"promote", "--archive", archivePath, "--key-file", drKeyPath,
		"--home", drHome, "--database-url", dstHubURL, "--manager-database-url", dstMgrURL,
		"--self-hub-id", "hub-primary-1", "--operator", "ops-1", "--promote-next-tls", "--json",
	}, &out, &errOut); err != nil {
		t.Fatalf("dr promote failed: %v stderr=%s", err, errOut.String())
	}
	var pRes promoteResult
	if err := json.Unmarshal(out.Bytes(), &pRes); err != nil {
		t.Fatalf("decode promote output: %v raw=%s", err, out.String())
	}
	parkedHub, parkedMgr = pRes.PreviousHubDB, pRes.PreviousManagerDB
	if !pRes.QuarantineActive || pRes.Hub.MeshTerm != 105 || pRes.Hub.MaxBusEpoch != 103 || pRes.Hub.MaxWriterEpoch != 102 {
		t.Fatalf("unexpected hub promote result: %+v", pRes.Hub)
	}
	if pRes.Manager == nil || pRes.Manager.LeaseEpoch != 104 || pRes.Manager.OutboxMoved != 2 || pRes.UnresolvedUncertain < 4 {
		t.Fatalf("unexpected manager promote result: %+v unresolved=%d", pRes.Manager, pRes.UnresolvedUncertain)
	}
	if !pRes.TLSPromotedFromNext || pRes.TLSPin != nextPin {
		t.Fatalf("expected TLS promoted from hub.next with pin %s, got promoted=%t pin=%s", nextPin, pRes.TLSPromotedFromNext, pRes.TLSPin)
	}
	if _, err := os.Stat(filepath.Join(drHome, "tls", "hub.next.crt")); !os.IsNotExist(err) {
		t.Fatal("consumed hub.next.crt should have been removed after promotion")
	}
	_, _, livePin, err := loadAndVerifyTLSPair(filepath.Join(drHome, "tls", "hub.crt"), filepath.Join(drHome, "tls", "hub.key"))
	if err != nil || livePin != nextPin {
		t.Fatalf("promoted tls/hub.{crt,key} pin mismatch: pin=%s want=%s err=%v", livePin, nextPin, err)
	}

	// Verify manager_outbox has ZERO pre-disaster items left to replay.
	dstMgrDB, err := db.Open(ctx, dstMgrURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	outboxCount, err := dstMgrDB.OutboxCount(ctx)
	if err != nil || outboxCount != 0 {
		dstMgrDB.Close()
		t.Fatalf("promoted manager_outbox must have 0 items, got %d (err=%v)", outboxCount, err)
	}
	dstMgrDB.Close()

	// 4. Read-only `dr status` works while quarantined.
	out.Reset()
	if err := Run(ctx, []string{"status", "--database-url", dstHubURL, "--manager-database-url", dstMgrURL, "--json"}, &out, &errOut); err != nil {
		t.Fatalf("dr status while quarantined failed: %v", err)
	}
	var stRep drStatusReport
	if err := json.Unmarshal(out.Bytes(), &stRep); err != nil {
		t.Fatal(err)
	}
	if !stRep.Hub.Quarantine.Active || stRep.Manager == nil || !stRep.Manager.Quarantine.Active || stRep.Manager.UnresolvedUncertain != pRes.UnresolvedUncertain {
		t.Fatalf("unexpected dr status while quarantined: %+v", stRep)
	}

	// 5. `dr unquarantine --confirm` refuses while unresolved uncertain side effects remain.
	out.Reset()
	err = Run(ctx, []string{"unquarantine", "--confirm", "--database-url", dstHubURL, "--manager-database-url", dstMgrURL}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "unresolved uncertain") {
		t.Fatalf("expected unresolved uncertain refusal, got %v", err)
	}

	// 6. List and resolve all uncertain side effects via CLI.
	out.Reset()
	if err := Run(ctx, []string{"uncertain", "list", "--state", "uncertain", "--manager-database-url", dstMgrURL, "--json"}, &out, &errOut); err != nil {
		t.Fatalf("dr uncertain list failed: %v", err)
	}
	var listRes uncertainListResult
	if err := json.Unmarshal(out.Bytes(), &listRes); err != nil || len(listRes.Items) == 0 {
		t.Fatalf("unexpected uncertain list: %+v err=%v", listRes, err)
	}
	for _, it := range listRes.Items {
		out.Reset()
		if err := Run(ctx, []string{
			"uncertain", "resolve", "--seq", formatInt64(it.Seq), "--state", "discarded",
			"--operator", "ops-1", "--note", "verified not sent", "--manager-database-url", dstMgrURL, "--json",
		}, &out, &errOut); err != nil {
			t.Fatalf("resolve seq=%d failed: %v", it.Seq, err)
		}
	}

	// 7. Unquarantine with --confirm + --hub-url hot-notification succeeds cleanly.
	const hubToken = "dr-test-secret-master-token"
	var hubNotified atomic.Int64
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/admin/cli/dr/unquarantine" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+hubToken {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		hubNotified.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer hubSrv.Close()

	out.Reset()
	if err := Run(ctx, []string{
		"unquarantine", "--confirm", "--operator", "ops-1",
		"--database-url", dstHubURL, "--manager-database-url", dstMgrURL,
		"--hub-url", hubSrv.URL, "--token", hubToken, "--json",
	}, &out, &errOut); err != nil {
		t.Fatalf("dr unquarantine failed: %v", err)
	}
	var uRes unquarantineResult
	if err := json.Unmarshal(out.Bytes(), &uRes); err != nil {
		t.Fatal(err)
	}
	if !uRes.HubCleared || !uRes.ManagerCleared || !uRes.HubNotified || hubNotified.Load() != 1 {
		t.Fatalf("unexpected unquarantine result: %+v notified=%d", uRes, hubNotified.Load())
	}

	// Verify both DBs are unquarantined and post-recovery writes work with 0 pre-disaster outbox replays.
	dstHubDB, err := db.Open(ctx, dstHubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer dstHubDB.Close()
	hubQ, err := dstHubDB.GetDRQuarantineFor(ctx, "hub")
	if err != nil || hubQ.Active {
		t.Fatalf("hub quarantine still active after unquarantine: %+v err=%v", hubQ, err)
	}

	// 8. Verify self_fenced guard: unquarantine refuses without --force-self-fenced and succeeds with it.
	if err := dstHubDB.SetDRQuarantineFor(ctx, "hub", db.DRQuarantine{
		Active: true, Cause: db.DRQuarantineCauseSelfFenced, LocalTerm: 105, ObservedTerm: 205, ObservedFrom: "hub-peer", Reason: "observed_higher_term_same_hub_id",
	}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	err = Run(ctx, []string{"unquarantine", "--confirm", "--database-url", dstHubURL, "--manager-database-url", dstMgrURL}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--force-self-fenced") {
		t.Fatalf("expected --force-self-fenced refusal, got %v", err)
	}
	out.Reset()
	if err := Run(ctx, []string{"unquarantine", "--confirm", "--force-self-fenced", "--database-url", dstHubURL, "--manager-database-url", dstMgrURL, "--json"}, &out, &errOut); err != nil {
		t.Fatalf("unquarantine --force-self-fenced failed: %v", err)
	}
	hubQ, err = dstHubDB.GetDRQuarantineFor(ctx, "hub")
	if err != nil || hubQ.Active {
		t.Fatalf("hub quarantine still active after --force-self-fenced: %+v err=%v", hubQ, err)
	}

	// 9. Target isolation & ?dbname= URL regression:
	// Point default PERSONA_HOME to a sentinel home with a live hub.json; running promote & unquarantine
	// with explicit --database-url (and ?dbname= query param) WITHOUT --home must neither overwrite
	// sentinel home files nor notify the sentinel home's hub!
	sentinelHome := t.TempDir()
	var sentinelHubHits atomic.Int64
	sentinelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sentinelHubHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer sentinelSrv.Close()
	sentinelAddr := strings.TrimPrefix(sentinelSrv.URL, "http://")
	if err := os.WriteFile(filepath.Join(sentinelHome, "hub.json"), []byte(`{"listen":"`+sentinelAddr+`","token":"sentinel-tok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sentinelSecret := []byte("DO-NOT-TOUCH-DEFAULT-HOME-SECRET")
	if err := os.WriteFile(filepath.Join(sentinelHome, "secret.key"), sentinelSecret, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_HOME", sentinelHome)

	// Create a combined single-DB target and promote using a ?dbname= query URL without --home.
	qHubName := "dr_qparam_hub_" + sfx
	qMgrName := "dr_qparam_mgr_" + sfx
	for _, name := range []string{qHubName, qMgrName} {
		if err := backup.CreateDatabase(ctx, srcHubT, name); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		dbName := name
		t.Cleanup(func() { _ = backup.DropDatabase(context.Background(), srcHubT, dbName) })
	}
	qHubBase, err := backup.WithDatabase(baseURL, "other_ignored_path")
	if err != nil {
		t.Fatal(err)
	}
	qu, err := url.Parse(qHubBase)
	if err != nil {
		t.Fatal(err)
	}
	qq := qu.Query()
	qq.Set("dbname", qHubName)
	qu.RawQuery = qq.Encode()
	qHubURL := qu.String()
	qMgrURL, err := backup.WithDatabase(baseURL, qMgrName)
	if err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if err := Run(ctx, []string{
		"promote", "--archive", archivePath, "--key-file", drKeyPath,
		"--database-url", qHubURL, "--manager-database-url", qMgrURL,
		"--self-hub-id", "hub-qparam-1", "--operator", "ops-q", "--json",
	}, &out, &errOut); err != nil {
		t.Fatalf("promote with ?dbname= URL failed: %v stderr=%s", err, errOut.String())
	}
	// Verify sentinel PERSONA_HOME secret.key was NOT overwritten.
	gotSentinel, err := os.ReadFile(filepath.Join(sentinelHome, "secret.key"))
	if err != nil || !bytes.Equal(gotSentinel, sentinelSecret) {
		t.Fatalf("promote without --home overwrote default PERSONA_HOME secret.key: got=%q err=%v", string(gotSentinel), err)
	}
	// Run unquarantine with --database-url WITHOUT --home and verify sentinel Hub was NOT notified.
	out.Reset()
	if err := Run(ctx, []string{
		"unquarantine", "--confirm", "--force-unresolved",
		"--database-url", qHubURL, "--manager-database-url", qMgrURL, "--json",
	}, &out, &errOut); err != nil {
		t.Fatalf("unquarantine with ?dbname= URL failed: %v stderr=%s", err, errOut.String())
	}
	if sentinelHubHits.Load() != 0 {
		t.Fatalf("unquarantine without --home must NOT notify default PERSONA_HOME hub; hits=%d", sentinelHubHits.Load())
	}

	// 10. Combined single-DB `dr status --database-url <combined_db>` reports both Hub and Manager parts.
	combName := "dr_combined_" + sfx
	if err := backup.CreateDatabase(ctx, srcHubT, combName); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backup.DropDatabase(context.Background(), srcHubT, combName) })
	combURL, err := backup.WithDatabase(baseURL, combName)
	if err != nil {
		t.Fatal(err)
	}
	combDB, err := db.Open(ctx, combURL, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := combDB.PromoteManagerDBTx(ctx, "dr-comb-1", "ops", "dr_promote", time.Now().UTC()); err != nil {
		combDB.Close()
		t.Fatal(err)
	}
	if _, err := combDB.PromoteHubDBTx(ctx, "dr-comb-1", "hub-comb-1", "ops", "dr_promote", ""); err != nil {
		combDB.Close()
		t.Fatal(err)
	}
	combDB.Close()

	out.Reset()
	if err := Run(ctx, []string{"status", "--database-url", combURL, "--json"}, &out, &errOut); err != nil {
		t.Fatalf("dr status on combined DB failed: %v stderr=%s", err, errOut.String())
	}
	var combStatus drStatusReport
	if err := json.Unmarshal(out.Bytes(), &combStatus); err != nil {
		t.Fatal(err)
	}
	if !combStatus.Hub.Quarantine.Active || combStatus.Manager == nil || !combStatus.Manager.Quarantine.Active {
		t.Fatalf("combined DB status must report both Hub and Manager quarantine: %+v", combStatus)
	}
}

func formatInt64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestDRPromoteInPlaceFlagValidationAndSecurity(t *testing.T) {
	var out, errOut bytes.Buffer

	keyPath := filepath.Join(t.TempDir(), "dr.key")
	if _, err := generateKeyFile(keyPath, false); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_DR_INPLACE_TEST_PASS", "test-passphrase")

	// 1. Neither --archive nor --in-place.
	err := Run(t.Context(), []string{"promote"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--archive or --in-place") {
		t.Fatalf("expected missing mode error, got %v", err)
	}

	// 2. --promote-pg without --in-place.
	err = Run(t.Context(), []string{"promote", "--archive", "/nonexistent", "--key-file", keyPath, "--promote-pg"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--promote-pg requires --in-place") {
		t.Fatalf("expected --promote-pg requires --in-place error, got %v", err)
	}

	// 3. --in-place mutually exclusive with --archive, --key-file, --passphrase-env.
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{
			name: "in-place with archive",
			args: []string{"promote", "--in-place", "--archive", "/tmp/a.psdr"},
			want: "--in-place cannot be combined with --archive",
		},
		{
			name: "in-place with key-file",
			args: []string{"promote", "--in-place", "--key-file", keyPath},
			want: "--in-place cannot be combined with --key-file or --passphrase-env",
		},
		{
			name: "in-place with passphrase-env",
			args: []string{"promote", "--in-place", "--passphrase-env", "PERSONA_DR_INPLACE_TEST_PASS"},
			want: "--in-place cannot be combined with --key-file or --passphrase-env",
		},
		{
			name: "in-place conflicting TLS flags",
			args: []string{"promote", "--in-place", "--promote-next-tls", "--tls-cert", "a", "--tls-key", "b"},
			want: "--promote-next-tls",
		},
		{
			name: "in-place unpaired tls-cert",
			args: []string{"promote", "--in-place", "--tls-cert", "a"},
			want: "--tls-cert and --tls-key",
		},
		{
			name: "in-place promote-next-tls without home when database-url given",
			args: []string{"promote", "--in-place", "--database-url", "postgres://127.0.0.1:5432/hub", "--promote-next-tls"},
			want: "--home is required",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out.Reset()
			errOut.Reset()
			err := Run(t.Context(), tc.args, &out, &errOut)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("args=%v: got %v, want substring %q", tc.args, err, tc.want)
			}
		})
	}

	// 4. Symlink refusal under --home (root symlink and nested symlink under tls/).
	realHome := t.TempDir()
	symHome := filepath.Join(t.TempDir(), "sym-home")
	if err := os.Symlink(realHome, symHome); err != nil {
		t.Fatal(err)
	}
	err = Run(t.Context(), []string{"promote", "--in-place", "--home", symHome, "--database-url", "postgres://127.0.0.1:5432/hub"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected root symlink refusal, got %v", err)
	}

	nestedHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(nestedHome, "tls"), 0o700); err != nil {
		t.Fatal(err)
	}
	otherFile := filepath.Join(t.TempDir(), "outside.key")
	if err := os.WriteFile(otherFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(otherFile, filepath.Join(nestedHome, "tls", "hub.key")); err != nil {
		t.Fatal(err)
	}
	err = Run(t.Context(), []string{"promote", "--in-place", "--home", nestedHome, "--database-url", "postgres://127.0.0.1:5432/hub"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected nested tls/hub.key symlink refusal, got %v", err)
	}

	// 5. Corrupt existing TLS keypair in --home is rejected before touching any database.
	badTLSHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(badTLSHome, "tls"), 0o700); err != nil {
		t.Fatal(err)
	}
	certA, _, _ := generateTestECDSACert(t, "cert-a")
	_, keyB, _ := generateTestECDSACert(t, "key-b")
	if err := os.WriteFile(filepath.Join(badTLSHome, "tls", "hub.crt"), certA, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badTLSHome, "tls", "hub.key"), keyB, 0o600); err != nil {
		t.Fatal(err)
	}
	err = Run(t.Context(), []string{"promote", "--in-place", "--home", badTLSHome, "--database-url", "postgres://127.0.0.1:5432/hub"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "verify runtime TLS keypair") {
		t.Fatalf("expected mismatched runtime TLS keypair refusal, got %v", err)
	}

	// 6. Running local hub configured in --home/hub.json is rejected before touching any database,
	// even if it returns a non-200 HTTP status (e.g. 401 with a stale/mismatched token).
	const tok = "local-running-hub-secret-tok"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" && r.Header.Get("Authorization") == "Bearer "+tok {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	liveHome := t.TempDir()
	addr := strings.TrimPrefix(srv.URL, "http://")
	if err := os.WriteFile(filepath.Join(liveHome, "hub.json"), []byte(`{"listen":"`+addr+`","token":"`+tok+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err = Run(t.Context(), []string{"promote", "--in-place", "--home", liveHome, "--database-url", "postgres://127.0.0.1:5432/hub"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "still running") || strings.Contains(err.Error(), tok) {
		t.Fatalf("expected running local hub refusal without leaking token, got %v", err)
	}

	staleTokHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(staleTokHome, "hub.json"), []byte(`{"listen":"`+addr+`","token":"wrong-stale-token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err = Run(t.Context(), []string{"promote", "--in-place", "--home", staleTokHome, "--database-url", "postgres://127.0.0.1:5432/hub"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "still running") || strings.Contains(err.Error(), "wrong-stale-token") {
		t.Fatalf("expected fail-closed refusal on 401 HTTP response from configured hub port, got %v", err)
	}

	// 6b. Ambiguous local hub probe failures (connection reset/EOF or timeout) must fail closed,
	// whereas a definitive ECONNREFUSED on a closed port confirms the local hub is stopped.
	resetLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	resetAddr := resetLn.Addr().String()
	go func() {
		for {
			c, aErr := resetLn.Accept()
			if aErr != nil {
				return
			}
			_ = c.Close()
		}
	}()
	t.Cleanup(func() { _ = resetLn.Close() })
	resetHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(resetHome, "hub.json"), []byte(`{"listen":"`+resetAddr+`","token":"`+tok+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err = Run(t.Context(), []string{"promote", "--in-place", "--home", resetHome, "--database-url", "postgres://127.0.0.1:5432/hub"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "cannot verify that local hub") || strings.Contains(err.Error(), tok) {
		t.Fatalf("expected fail-closed refusal on ambiguous EOF/reset hub probe, got %v", err)
	}

	// Timeout case: listener accepts TCP connections but never writes an HTTP response.
	hangLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hangAddr := hangLn.Addr().String()
	hangStop := make(chan struct{})
	hangExited := make(chan struct{})
	go func() {
		defer close(hangExited)
		c, aErr := hangLn.Accept()
		if aErr != nil {
			return
		}
		defer func() { _ = c.Close() }()
		<-hangStop
	}()
	t.Cleanup(func() {
		close(hangStop)
		_ = hangLn.Close()
		<-hangExited
	})
	hangHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(hangHome, "hub.json"), []byte(`{"listen":"`+hangAddr+`","token":"`+tok+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	hangCtx, hangCancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer hangCancel()
	err = Run(hangCtx, []string{"promote", "--in-place", "--home", hangHome, "--database-url", "postgres://127.0.0.1:5432/hub"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "cannot verify that local hub") || strings.Contains(err.Error(), tok) {
		t.Fatalf("expected fail-closed refusal on timed-out hub probe, got %v", err)
	}

	// Definitive ECONNREFUSED on a closed ephemeral port reports stopped (running=false, err=nil).
	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := closedLn.Addr().String()
	_ = closedLn.Close()
	stoppedHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(stoppedHome, "hub.json"), []byte(`{"listen":"`+closedAddr+`","token":"`+tok+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if running, _, pErr := isLocalHubRunning(t.Context(), stoppedHome); running || pErr != nil {
		t.Fatalf("expected closed local hub port to report stopped without error, got running=%t err=%v", running, pErr)
	}

	// 6c. Malformed/unreadable hub.json under --home must fail closed rather than skipping the probe,
	// even when --database-url is also supplied.
	malformedHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(malformedHome, "hub.json"), []byte(`{not-valid-json`), 0o600); err != nil {
		t.Fatal(err)
	}
	err = Run(t.Context(), []string{"promote", "--in-place", "--home", malformedHome, "--database-url", "postgres://127.0.0.1:5432/hub"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "cannot verify that local hub") || !strings.Contains(err.Error(), "parse") {
		t.Fatalf("expected fail-closed refusal on malformed hub.json, got %v", err)
	}

	// 7. Usage documents --in-place and --promote-pg.
	out.Reset()
	if err := Run(t.Context(), []string{"--help"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "personad dr promote --in-place") {
		t.Fatalf("help missing in-place promote usage: %s", out.String())
	}
}

func TestDRPromoteInPlaceSplitAndCombinedRealPG(t *testing.T) {
	baseURL := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if baseURL == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	var rb [6]byte
	if _, err := rand.Read(rb[:]); err != nil {
		t.Fatal(err)
	}
	sfx := hex.EncodeToString(rb[:])

	hubName := "pdr_ip_hub_" + sfx
	mgrName := "pdr_ip_mgr_" + sfx
	combName := "pdr_ip_comb_" + sfx
	hubURL := replaceDBName(t, baseURL, hubName)
	mgrURL := replaceDBName(t, baseURL, mgrName)
	combURL := replaceDBName(t, baseURL, combName)

	hubT, err := backup.MakeTarget("hub", hubURL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	mgrT, err := backup.MakeTarget("manager", mgrURL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	combT, err := backup.MakeTarget("hub", combURL, "", "")
	if err != nil {
		t.Fatal(err)
	}

	for _, pair := range []struct {
		t    backup.Target
		name string
	}{{hubT, hubName}, {mgrT, mgrName}, {combT, combName}} {
		if err := backup.CreateDatabase(ctx, pair.t, pair.name); err != nil {
			t.Fatal(err)
		}
		target, name := pair.t, pair.name
		t.Cleanup(func() {
			cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer ccancel()
			_ = backup.DropDatabase(cctx, target, name)
		})
	}

	// Seed split Hub + Manager DBs representing a warm standby replica.
	hubDB, err := db.Open(ctx, hubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	mgrDB, err := db.Open(ctx, mgrURL, db.ManagerSet)
	if err != nil {
		hubDB.Close()
		t.Fatal(err)
	}
	if err := hubDB.SaveMeshGroup(ctx, "hub-ha-1", "hub-ha-1", 7); err != nil {
		t.Fatal(err)
	}
	if err := hubDB.SaveBusIdentity(ctx, db.BusIdentity{ID: "assistant", Role: "manager", Name: "Assistant"}, "hash-ip-1"); err != nil {
		t.Fatal(err)
	}
	if err := hubDB.PutSetting(ctx, db.DRInstanceSettingKey, "orig-instance-id"); err != nil {
		t.Fatal(err)
	}
	if err := hubDB.PutSetting(ctx, "hub.event_log", map[string]any{"seq": 99}); err != nil {
		t.Fatal(err)
	}
	hubKey, err := secretkey.Fresh()
	if err != nil {
		t.Fatal(err)
	}
	hubConn, err := backup.Connect(ctx, hubT, hubName, "dr-inplace-seed")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hubConn.Exec(ctx, `UPDATE bus_identities SET bus_epoch = 6, writer_epoch = 4 WHERE id = 'assistant'`); err != nil {
		_ = hubConn.Close(ctx)
		t.Fatal(err)
	}
	sealedPeerTok, err := secretkey.SealWith(hubKey, "peer-secret-token")
	if err != nil {
		_ = hubConn.Close(ctx)
		t.Fatal(err)
	}
	if _, err := hubConn.Exec(ctx, `INSERT INTO peers (hub_id, name, fp, token, credential_id) VALUES ('peer-1', 'Peer 1', 'fp-1', $1, 'cred-1')`, sealedPeerTok); err != nil {
		_ = hubConn.Close(ctx)
		t.Fatal(err)
	}
	_ = hubConn.Close(ctx)

	mgrConn, err := backup.Connect(ctx, mgrT, mgrName, "dr-inplace-seed")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgrConn.Exec(ctx, `INSERT INTO manager_writer_leases (lease_key, epoch, holder, token, acquired_at, expires_at, released, updated_at)
		VALUES ('assistant.writer_lease', 8, 'primary-mgr', 'tok-primary', now(), now() + interval '1 hour', false, now())
		ON CONFLICT (lease_key) DO UPDATE SET epoch = 8, released = false`); err != nil {
		_ = mgrConn.Close(ctx)
		t.Fatal(err)
	}
	if err := mgrDB.OutboxAdd(ctx, db.OutboxItem{
		ID: "ip-push-1", Kind: "push", Body: []byte(`{"id":"ip-push-1"}`), CreatedAt: time.Now().UTC(),
	}, 100, time.Now().UTC().Add(-time.Hour)); err != nil {
		_ = mgrConn.Close(ctx)
		t.Fatal(err)
	}
	if _, err := mgrDB.ClaimSend(ctx, "ip-send-1", "m1", "s1"); err != nil {
		_ = mgrConn.Close(ctx)
		t.Fatal(err)
	}

	home := t.TempDir()
	mgrKey, err := secretkey.Fresh()
	if err != nil {
		t.Fatal(err)
	}
	wrongMgrKey, err := secretkey.Fresh()
	if err != nil {
		t.Fatal(err)
	}
	if err := secretkey.WriteKeys(filepath.Join(home, "secret.key"), hubKey); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "managers", "assistant"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := secretkey.WriteKeys(filepath.Join(home, "managers", "assistant", "secret.key"), mgrKey); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "hub.json"), []byte(`{"database_url":"`+hubURL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "managers", "assistant", "manager.json"), []byte(`{"database_url":"`+mgrURL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sealedVal, err := secretkey.SealWithAAD(mgrKey, "standby-sealed-secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgrConn.Exec(ctx, `INSERT INTO sealing_key (one, fingerprint) VALUES (true, $1) ON CONFLICT (one) DO UPDATE SET fingerprint = EXCLUDED.fingerprint`, secretkey.Fingerprint(mgrKey)); err != nil {
		_ = mgrConn.Close(ctx)
		t.Fatal(err)
	}
	if _, err := mgrConn.Exec(ctx, `INSERT INTO connector_secrets (connector, sealed) VALUES ('ip-test-conn', $1)`, sealedVal); err != nil {
		_ = mgrConn.Close(ctx)
		t.Fatal(err)
	}
	_ = mgrConn.Close(ctx)

	curCert, curKey, _ := generateTestECDSACert(t, "standby-cur")
	nextCert, nextKey, nextPin := generateTestECDSACert(t, "standby-next")
	tlsDir := filepath.Join(home, "tls")
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "hub.crt"), curCert, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "hub.key"), curKey, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "hub.next.crt"), nextCert, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "hub.next.key"), nextKey, 0o600); err != nil {
		t.Fatal(err)
	}
	hubDB.Close()
	mgrDB.Close()

	assertNoDBMutations := func(t *testing.T, label string) {
		t.Helper()
		hDB, err := db.AttachReadOnly(ctx, hubURL, db.HubSet)
		if err != nil {
			t.Fatalf("%s: attach hub: %v", label, err)
		}
		defer hDB.Close()
		hq, err := hDB.GetDRQuarantineFor(ctx, "hub")
		if err != nil || hq.Active {
			t.Fatalf("%s: hub quarantine mutated unexpectedly: %+v err=%v", label, hq, err)
		}
		wmH, err := hDB.ReadDRWatermark(ctx, "hub")
		if err != nil || wmH.MeshTerm != 7 || wmH.MaxBusEpoch != 6 {
			t.Fatalf("%s: hub watermark mutated unexpectedly: %+v err=%v", label, wmH, err)
		}
		mDB, err := db.AttachReadOnly(ctx, mgrURL, db.ManagerSet)
		if err != nil {
			t.Fatalf("%s: attach manager: %v", label, err)
		}
		defer mDB.Close()
		mq, err := mDB.GetDRQuarantineFor(ctx, "manager")
		if err != nil || mq.Active {
			t.Fatalf("%s: manager quarantine mutated unexpectedly: %+v err=%v", label, mq, err)
		}
		wmM, err := mDB.ReadDRWatermark(ctx, "manager")
		if err != nil || wmM.LeaseEpoch != 8 {
			t.Fatalf("%s: manager watermark mutated unexpectedly: %+v err=%v", label, wmM, err)
		}
	}

	var out, errOut bytes.Buffer

	// Case A: Sealing key mismatch fails closed with zero DB mutations.
	if err := secretkey.WriteKeys(filepath.Join(home, "managers", "assistant", "secret.key"), wrongMgrKey); err != nil {
		t.Fatal(err)
	}
	err = Run(ctx, []string{"promote", "--in-place", "--home", home, "--json"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "sealing_key") {
		t.Fatalf("expected sealing_key mismatch failure, got %v", err)
	}
	assertNoDBMutations(t, "wrong-sealing-key")

	// Explicit --database-url/--manager-database-url WITHOUT --home must also fail closed when hub or manager DB has sealed credentials.
	err = Run(ctx, []string{"promote", "--in-place", "--database-url", hubURL, "--manager-database-url", mgrURL, "--json"}, &out, &errOut)
	if err == nil || (!strings.Contains(err.Error(), "secret.key") && !strings.Contains(err.Error(), "sealing_key")) {
		t.Fatalf("expected sealing key failure when --home is omitted for sealed DBs, got %v", err)
	}
	assertNoDBMutations(t, "no-home-sealed-dbs")

	// Missing hub secret.key under --home when hub DB contains sealed peer/connector credentials must fail closed with zero DB mutations.
	hubKeyFile := filepath.Join(home, "secret.key")
	if err := secretkey.WriteKeys(filepath.Join(home, "managers", "assistant", "secret.key"), mgrKey); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(hubKeyFile); err != nil {
		t.Fatal(err)
	}
	err = Run(ctx, []string{"promote", "--in-place", "--home", home, "--json"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "hub secret.key is missing") {
		t.Fatalf("expected missing hub secret.key failure, got %v", err)
	}
	assertNoDBMutations(t, "missing-hub-sealing-key")

	// Wrong hub secret.key under --home must also fail closed with zero DB mutations.
	if err := secretkey.WriteKeys(hubKeyFile, wrongMgrKey); err != nil {
		t.Fatal(err)
	}
	err = Run(ctx, []string{"promote", "--in-place", "--home", home, "--json"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "cannot decrypt peers.token") {
		t.Fatalf("expected mismatched hub secret.key decrypt failure, got %v", err)
	}
	assertNoDBMutations(t, "wrong-hub-sealing-key")
	if err := secretkey.WriteKeys(hubKeyFile, hubKey); err != nil {
		t.Fatal(err)
	}

	// Corrupt secret.key.prev also fails closed with zero DB mutations even when primary secret.key matches.
	if err := secretkey.WriteKeys(filepath.Join(home, "managers", "assistant", "secret.key"), mgrKey); err != nil {
		t.Fatal(err)
	}
	prevKeyPath := secretkey.PrevPath(filepath.Join(home, "managers", "assistant", "secret.key"))
	if err := os.WriteFile(prevKeyPath, []byte("corrupt-prev"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = Run(ctx, []string{"promote", "--in-place", "--home", home, "--json"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "secret.key.prev") {
		t.Fatalf("expected corrupt secret.key.prev failure, got %v", err)
	}
	assertNoDBMutations(t, "corrupt-prev-sealing-key")
	_ = os.Remove(prevKeyPath)

	// Case B: Replacement TLS keypair mismatch fails closed with zero DB mutations.
	badCertPath := filepath.Join(t.TempDir(), "bad.crt")
	badKeyPath := filepath.Join(t.TempDir(), "bad.key")
	if err := os.WriteFile(badCertPath, curCert, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badKeyPath, nextKey, 0o600); err != nil {
		t.Fatal(err)
	}
	err = Run(ctx, []string{"promote", "--in-place", "--home", home, "--tls-cert", badCertPath, "--tls-key", badKeyPath}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "verify replacement TLS keypair") {
		t.Fatalf("expected replacement TLS keypair failure, got %v", err)
	}
	assertNoDBMutations(t, "bad-replacement-tls")

	// Case C: pg_is_in_recovery() = true without --promote-pg fails closed with zero DB mutations.
	origQueryRecovery := queryPGInRecovery
	origExecPromote := execPGPromote
	t.Cleanup(func() {
		queryPGInRecovery = origQueryRecovery
		execPGPromote = origExecPromote
	})

	var promoteCalls atomic.Int64
	queryPGInRecovery = func(context.Context, *pgx.Conn) (bool, error) { return true, nil }
	execPGPromote = func(context.Context, *pgx.Conn, int) (bool, error) {
		promoteCalls.Add(1)
		return true, nil
	}
	err = Run(ctx, []string{"promote", "--in-place", "--home", home}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "still in recovery") {
		t.Fatalf("expected pg_is_in_recovery refusal without --promote-pg, got %v", err)
	}
	if promoteCalls.Load() != 0 {
		t.Fatalf("pg_promote must not be invoked without --promote-pg; calls=%d", promoteCalls.Load())
	}
	assertNoDBMutations(t, "in-recovery-without-promote-pg")

	// Case C2: pg_promote returns false (timeout) fails closed with zero DB mutations.
	execPGPromote = func(context.Context, *pgx.Conn, int) (bool, error) {
		promoteCalls.Add(1)
		return false, nil
	}
	err = Run(ctx, []string{"promote", "--in-place", "--promote-pg", "--home", home}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "did not complete before timeout") {
		t.Fatalf("expected pg_promote timeout refusal, got %v", err)
	}
	assertNoDBMutations(t, "pg-promote-timeout")
	promoteCalls.Store(0)

	// Case D: pg_is_in_recovery() = true WITH --promote-pg invokes pg_promote, confirms recovery exit,
	// and completes split-DB promotion + --promote-next-tls + uncertain/unquarantine end-to-end.
	var simulatedInRecovery atomic.Bool
	simulatedInRecovery.Store(true)
	queryPGInRecovery = func(context.Context, *pgx.Conn) (bool, error) {
		return simulatedInRecovery.Load(), nil
	}
	execPGPromote = func(_ context.Context, _ *pgx.Conn, waitSec int) (bool, error) {
		if waitSec <= 0 {
			t.Errorf("expected positive pg_promote wait seconds, got %d", waitSec)
		}
		promoteCalls.Add(1)
		simulatedInRecovery.Store(false)
		return true, nil
	}

	out.Reset()
	errOut.Reset()
	if err := Run(ctx, []string{
		"promote", "--in-place", "--promote-pg", "--home", home,
		"--self-hub-id", "hub-ha-1", "--operator", "ops-ha", "--promote-next-tls", "--json",
	}, &out, &errOut); err != nil {
		t.Fatalf("in-place promote with --promote-pg failed: %v stderr=%s", err, errOut.String())
	}
	if promoteCalls.Load() != 1 {
		t.Fatalf("expected pg_promote to be called once on shared PG cluster, got %d", promoteCalls.Load())
	}
	var pRes promoteResult
	if err := json.Unmarshal(out.Bytes(), &pRes); err != nil {
		t.Fatalf("decode in-place promote result: %v raw=%s", err, out.String())
	}
	if pRes.Mode != promoteModeInPlace || pRes.Archive != "" || !pRes.PGPromoted || !pRes.QuarantineActive {
		t.Fatalf("unexpected in-place promote envelope: %+v", pRes)
	}
	if pRes.Hub.MeshTerm != 7+db.DRPromoteEpochBump || pRes.Hub.MaxBusEpoch != 6+db.DRPromoteEpochBump || pRes.Hub.MaxWriterEpoch != 4+db.DRPromoteEpochBump {
		t.Fatalf("unexpected hub epochs: %+v", pRes.Hub)
	}
	if pRes.Hub.Instance == "" || pRes.Hub.Instance == "orig-instance-id" {
		t.Fatalf("expected dr.instance_id rotation, got %q", pRes.Hub.Instance)
	}
	if pRes.Manager == nil || pRes.Manager.LeaseEpoch != 8+db.DRPromoteEpochBump || pRes.Manager.OutboxMoved != 1 || pRes.UnresolvedUncertain < 2 {
		t.Fatalf("unexpected manager promote result: %+v unresolved=%d", pRes.Manager, pRes.UnresolvedUncertain)
	}
	if !pRes.TLSPromotedFromNext || pRes.TLSPin != nextPin {
		t.Fatalf("expected TLS promoted from next (%s), got promoted=%t pin=%s", nextPin, pRes.TLSPromotedFromNext, pRes.TLSPin)
	}

	// Verify hub.event_log cleared, dr.instance_id rotated, and promote event detail carries mode="in_place".
	hCheck, err := db.AttachReadOnly(ctx, hubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	var evLog any
	if found, err := hCheck.Setting(ctx, "hub.event_log", &evLog); err != nil || found {
		hCheck.Close()
		t.Fatalf("expected hub.event_log deleted after in-place promote: found=%t err=%v", found, err)
	}
	var newInst string
	if found, err := hCheck.Setting(ctx, db.DRInstanceSettingKey, &newInst); err != nil || !found || newInst != pRes.Hub.Instance {
		hCheck.Close()
		t.Fatalf("dr.instance_id mismatch: found=%t got=%q want=%q err=%v", found, newInst, pRes.Hub.Instance, err)
	}
	hEvents, err := hCheck.ListHubDREvents(ctx, db.DREventKindPromote, 5)
	if err != nil || len(hEvents) == 0 {
		hCheck.Close()
		t.Fatalf("expected hub promote event, got %+v err=%v", hEvents, err)
	}
	var hDetail map[string]any
	if err := json.Unmarshal(hEvents[0].Detail, &hDetail); err != nil || hDetail["mode"] != promoteModeInPlace {
		hCheck.Close()
		t.Fatalf("expected hub promote event detail mode=%q, got %s err=%v", promoteModeInPlace, string(hEvents[0].Detail), err)
	}
	hCheck.Close()

	// Verify manager promote event also carries mode="in_place".
	mCheck, err := db.AttachReadOnly(ctx, mgrURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	mEvents, err := mCheck.ListManagerDREvents(ctx, db.DREventKindPromote, 5)
	if err != nil || len(mEvents) == 0 {
		mCheck.Close()
		t.Fatalf("expected manager promote event, got %+v err=%v", mEvents, err)
	}
	var mDetail map[string]any
	if err := json.Unmarshal(mEvents[0].Detail, &mDetail); err != nil || mDetail["mode"] != promoteModeInPlace {
		mCheck.Close()
		t.Fatalf("expected manager promote event detail mode=%q, got %s err=%v", promoteModeInPlace, string(mEvents[0].Detail), err)
	}
	mCheck.Close()

	// Verify uncertain list/resolve + unquarantine --confirm flow works seamlessly after in-place promote.
	out.Reset()
	if err := Run(ctx, []string{"uncertain", "list", "--state", "uncertain", "--home", home, "--json"}, &out, &errOut); err != nil {
		t.Fatalf("dr uncertain list after in-place promote failed: %v", err)
	}
	var listRes uncertainListResult
	if err := json.Unmarshal(out.Bytes(), &listRes); err != nil || len(listRes.Items) < 2 {
		t.Fatalf("unexpected uncertain list: %+v err=%v", listRes, err)
	}
	for _, it := range listRes.Items {
		out.Reset()
		if err := Run(ctx, []string{
			"uncertain", "resolve", "--seq", formatInt64(it.Seq), "--state", "discarded",
			"--operator", "ops-ha", "--note", "standby cutover verified", "--home", home, "--json",
		}, &out, &errOut); err != nil {
			t.Fatalf("resolve seq=%d failed: %v", it.Seq, err)
		}
	}
	out.Reset()
	if err := Run(ctx, []string{"unquarantine", "--confirm", "--operator", "ops-ha", "--home", home, "--json"}, &out, &errOut); err != nil {
		t.Fatalf("dr unquarantine after in-place promote failed: %v", err)
	}
	var uRes unquarantineResult
	if err := json.Unmarshal(out.Bytes(), &uRes); err != nil || !uRes.HubCleared || !uRes.ManagerCleared || uRes.UnresolvedUncertain != 0 {
		t.Fatalf("unexpected unquarantine result: %+v err=%v", uRes, err)
	}

	// Manager-only --manager-database-url override without --database-url must retain default PERSONA_HOME
	// so `dr status` still discovers hub.json and reports both Hub and Manager parts.
	t.Setenv("PERSONA_HOME", home)
	out.Reset()
	errOut.Reset()
	if err := Run(ctx, []string{"status", "--manager-database-url", mgrURL, "--json"}, &out, &errOut); err != nil {
		t.Fatalf("dr status with --manager-database-url override and default PERSONA_HOME failed: %v stderr=%s", err, errOut.String())
	}
	var mgrOverrideSt drStatusReport
	if err := json.Unmarshal(out.Bytes(), &mgrOverrideSt); err != nil {
		t.Fatal(err)
	}
	if !mgrOverrideSt.Hub.SchemaReady || mgrOverrideSt.Hub.Database != hubName || mgrOverrideSt.Manager == nil || mgrOverrideSt.Manager.Database != mgrName {
		t.Fatalf("unexpected status for manager-only override: %+v", mgrOverrideSt)
	}

	// Restore real recovery hooks for Case E (combined single-DB layout).
	queryPGInRecovery = origQueryRecovery
	execPGPromote = origExecPromote

	combDB, err := db.Open(ctx, combURL, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	if err := combDB.SaveMeshGroup(ctx, "hub-comb-ip", "hub-comb-ip", 2); err != nil {
		t.Fatal(err)
	}
	if err := combDB.OutboxAdd(ctx, db.OutboxItem{
		ID: "comb-push-1", Kind: "push", Body: []byte(`{"id":"comb-push-1"}`), CreatedAt: time.Now().UTC(),
	}, 100, time.Now().UTC().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	combKey, err := secretkey.Fresh()
	if err != nil {
		t.Fatal(err)
	}
	combConn, err := backup.Connect(ctx, combT, combName, "dr-inplace-comb-seed")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := combConn.Exec(ctx, `INSERT INTO sealing_key (one, fingerprint) VALUES (true, $1) ON CONFLICT (one) DO UPDATE SET fingerprint = EXCLUDED.fingerprint`, secretkey.Fingerprint(combKey)); err != nil {
		_ = combConn.Close(ctx)
		t.Fatal(err)
	}
	_ = combConn.Close(ctx)
	combDB.Close()

	combHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(combHome, "hub.json"), []byte(`{"database_url":"`+combURL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := secretkey.WriteKeys(filepath.Join(combHome, "secret.key"), combKey); err != nil {
		t.Fatal(err)
	}

	// Combined single-DB in-place promote via --home discovery (no --database-url), with text output,
	// also verifying that a post-commit event-mode tagging error does NOT abort hub fencing or fail the promotion.
	origTagMode := tagDRPromoteMode
	var tagCalls atomic.Int64
	tagDRPromoteMode = func(tCtx context.Context, _ backup.Target, _ string, _ int64, _ string) error {
		if dl, ok := tCtx.Deadline(); !ok || time.Until(dl) > promoteEventTagTimeout+time.Second {
			t.Errorf("expected short bounded deadline <= %s on post-commit event tag context, got ok=%t rem=%s", promoteEventTagTimeout, ok, time.Until(dl))
		}
		tagCalls.Add(1)
		return context.DeadlineExceeded
	}
	out.Reset()
	errOut.Reset()
	combPromoteErr := Run(ctx, []string{
		"promote", "--in-place", "--home", combHome,
		"--self-hub-id", "hub-comb-ip", "--operator", "ops-comb",
	}, &out, &errOut)
	tagDRPromoteMode = origTagMode
	if combPromoteErr != nil {
		t.Fatalf("combined single-DB in-place promote via --home failed: %v stderr=%s", combPromoteErr, errOut.String())
	}
	if tagCalls.Load() != 2 {
		t.Fatalf("expected post-commit event mode tagging attempted for both manager and hub, got %d", tagCalls.Load())
	}
	if !strings.Contains(out.String(), "promoted DR databases in place") || !strings.Contains(out.String(), "databases=hub,manager") || !strings.Contains(out.String(), "quarantine=active") {
		t.Fatalf("unexpected text output for in-place promote: %s", out.String())
	}

	// Verify status, uncertain list/resolve, and unquarantine all work on combined single-DB via --home alone.
	out.Reset()
	if err := Run(ctx, []string{"status", "--home", combHome, "--json"}, &out, &errOut); err != nil {
		t.Fatalf("dr status on combined DB via --home failed: %v", err)
	}
	var combSt drStatusReport
	if err := json.Unmarshal(out.Bytes(), &combSt); err != nil {
		t.Fatal(err)
	}
	if !combSt.Hub.Quarantine.Active || combSt.Manager == nil || !combSt.Manager.Quarantine.Active || combSt.Manager.UnresolvedUncertain != 1 {
		t.Fatalf("unexpected combined DB status after in-place promote: %+v", combSt)
	}
	out.Reset()
	if err := Run(ctx, []string{"uncertain", "list", "--state", "uncertain", "--home", combHome, "--json"}, &out, &errOut); err != nil {
		t.Fatalf("dr uncertain list on combined DB via --home failed: %v", err)
	}
	var combList uncertainListResult
	if err := json.Unmarshal(out.Bytes(), &combList); err != nil || len(combList.Items) != 1 {
		t.Fatalf("unexpected combined DB uncertain list: %+v err=%v", combList, err)
	}
	out.Reset()
	if err := Run(ctx, []string{
		"uncertain", "resolve", "--seq", formatInt64(combList.Items[0].Seq), "--state", "discarded",
		"--operator", "ops-comb", "--note", "combined verified", "--home", combHome, "--json",
	}, &out, &errOut); err != nil {
		t.Fatalf("dr uncertain resolve on combined DB via --home failed: %v", err)
	}
	out.Reset()
	if err := Run(ctx, []string{"unquarantine", "--confirm", "--operator", "ops-comb", "--home", combHome, "--json"}, &out, &errOut); err != nil {
		t.Fatalf("dr unquarantine on combined DB via --home failed: %v", err)
	}
	var combUnq unquarantineResult
	if err := json.Unmarshal(out.Bytes(), &combUnq); err != nil || !combUnq.HubCleared || !combUnq.ManagerCleared || combUnq.UnresolvedUncertain != 0 {
		t.Fatalf("unexpected combined DB unquarantine result: %+v err=%v", combUnq, err)
	}

	// Case F: Manager-migration states around manager_moved ('in'/'out') and moved_to_own_database:
	// F1. Pre-move provisioned empty separate DB (manager.json names it without moved_to_own_database,
	//     and it has no manager_moved='in' row): live manager is still in combURL, NOT the empty DB.
	preMoveName := "pdr_ip_premove_" + sfx
	preMoveURL := replaceDBName(t, baseURL, preMoveName)
	preMoveT, err := backup.MakeTarget("manager", preMoveURL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := backup.CreateDatabase(ctx, preMoveT, preMoveName); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer ccancel()
		_ = backup.DropDatabase(cctx, preMoveT, preMoveName)
	})
	// Migrate the empty provisioned DB (so it has tables, just no manager_moved='in').
	emptyProvDB, err := db.Open(ctx, preMoveURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	emptyProvDB.Close()

	preMoveHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(preMoveHome, "hub.json"), []byte(`{"database_url":"`+combURL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(preMoveHome, "managers", "assistant"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(preMoveHome, "managers", "assistant", "manager.json"), []byte(`{"database_name":"`+preMoveName+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := secretkey.WriteKeys(filepath.Join(preMoveHome, "secret.key"), combKey); err != nil {
		t.Fatal(err)
	}

	// Seed a new outbox item on the live shared hub DB to verify promotion fences combURL, not preMoveName.
	combLiveDB, err := db.Open(ctx, combURL, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	if err := combLiveDB.OutboxAdd(ctx, db.OutboxItem{
		ID: "premove-shared-push", Kind: "push", Body: []byte(`{"id":"premove-shared-push"}`), CreatedAt: time.Now().UTC(),
	}, 100, time.Now().UTC().Add(-time.Hour)); err != nil {
		combLiveDB.Close()
		t.Fatal(err)
	}
	combLiveDB.Close()

	out.Reset()
	errOut.Reset()
	if err := Run(ctx, []string{"promote", "--in-place", "--home", preMoveHome, "--operator", "ops-premove", "--json"}, &out, &errOut); err != nil {
		t.Fatalf("pre-move in-place promote failed: %v stderr=%s", err, errOut.String())
	}
	var preMoveRes promoteResult
	if err := json.Unmarshal(out.Bytes(), &preMoveRes); err != nil {
		t.Fatal(err)
	}
	if preMoveRes.Manager == nil || preMoveRes.Manager.OutboxMoved != 1 {
		t.Fatalf("pre-move promote must fence the live shared manager (expected OutboxMoved=1), got %+v", preMoveRes.Manager)
	}
	// Verify the unmoved provisioned DB was NOT touched or quarantined.
	provCheck, err := db.AttachReadOnly(ctx, preMoveURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	provQ, err := provCheck.GetDRQuarantineFor(ctx, "manager")
	provCheck.Close()
	if err != nil || provQ.Active {
		t.Fatalf("unmoved provisioned DB must remain untouched, got quarantine=%+v err=%v", provQ, err)
	}

	// F2. Post-move hub DB (manager_moved direction='out' present, stale manager tables still retained):
	//     passing --database-url WITHOUT --manager-database-url must fail closed instead of promoting stale shared tables.
	combMovedConn, err := backup.Connect(ctx, combT, combName, "dr-inplace-moved-out")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := combMovedConn.Exec(ctx, `INSERT INTO manager_moved (direction, peer) VALUES ('out', 'separate-mgr') ON CONFLICT (direction) DO NOTHING`); err != nil {
		_ = combMovedConn.Close(ctx)
		t.Fatal(err)
	}
	_ = combMovedConn.Close(ctx)

	out.Reset()
	errOut.Reset()
	err = Run(ctx, []string{"promote", "--in-place", "--home", combHome, "--database-url", combURL, "--json"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "manager_moved") {
		t.Fatalf("expected refusal when hub DB has manager_moved='out' and no --manager-database-url, got %v", err)
	}
	// Also via --home when the derived separate manager DB is missing: must refuse rather than falling back to stale shared tables.
	out.Reset()
	errOut.Reset()
	err = Run(ctx, []string{"promote", "--in-place", "--home", combHome, "--json"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "moved out") {
		t.Fatalf("expected refusal via --home when hub DB has manager_moved='out' and separate manager DB is missing, got %v", err)
	}

	// F3. Post-move hub DB (manager_moved='out') with an existing inferred separate DB that lacks
	//     manager_moved='in' (e.g., stale/unrelated DB under the derived name) must fail closed.
	out.Reset()
	errOut.Reset()
	err = Run(ctx, []string{"promote", "--in-place", "--home", preMoveHome, "--json"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "manager_moved='in'") {
		t.Fatalf("expected refusal when inferred manager DB lacks manager_moved='in', got %v", err)
	}

	// F4. Explicit --manager-database-url (with --home and no --database-url) must be honored rather
	//     than silently discarded even when the explicit target has no manager_moved='in' row.
	out.Reset()
	errOut.Reset()
	if err := Run(ctx, []string{"promote", "--in-place", "--home", preMoveHome, "--manager-database-url", preMoveURL, "--operator", "ops-explicit-mgr", "--json"}, &out, &errOut); err != nil {
		t.Fatalf("in-place promote with explicit --manager-database-url failed: %v stderr=%s", err, errOut.String())
	}
	provCheck2, err := db.AttachReadOnly(ctx, preMoveURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	provQ2, err := provCheck2.GetDRQuarantineFor(ctx, "manager")
	provCheck2.Close()
	if err != nil || !provQ2.Active {
		t.Fatalf("explicit --manager-database-url target must be quarantined, got %+v err=%v", provQ2, err)
	}

	// F5. manager.json with moved_to_own_database pointing to a recreated/empty migrated DB (no manager_moved='in')
	//     must fail closed (aligning with owndb.BuiltinDatabase), rather than fencing the empty DB.
	recreatedName := "pdr_ip_recreated_" + sfx
	recreatedURL := replaceDBName(t, baseURL, recreatedName)
	recreatedT, err := backup.MakeTarget("manager", recreatedURL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := backup.CreateDatabase(ctx, recreatedT, recreatedName); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer ccancel()
		_ = backup.DropDatabase(cctx, recreatedT, recreatedName)
	})
	recreatedDB, err := db.Open(ctx, recreatedURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	recreatedDB.Close()

	movedMarkerHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(movedMarkerHome, "hub.json"), []byte(`{"database_url":"`+combURL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(movedMarkerHome, "managers", "assistant"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(movedMarkerHome, "managers", "assistant", "manager.json"),
		[]byte(`{"database_name":"`+recreatedName+`","moved_to_own_database":{"at":"2027-01-01T00:00:00Z"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := secretkey.WriteKeys(filepath.Join(movedMarkerHome, "secret.key"), combKey); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	errOut.Reset()
	err = Run(ctx, []string{"promote", "--in-place", "--home", movedMarkerHome, "--json"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "manager_moved='in'") {
		t.Fatalf("expected fail-closed refusal when moved_to_own_database target lacks manager_moved='in', got %v", err)
	}
	// Verify recreated empty DB was NOT quarantined.
	recCheck, err := db.AttachReadOnly(ctx, recreatedURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	recQ, err := recCheck.GetDRQuarantineFor(ctx, "manager")
	recCheck.Close()
	if err != nil || recQ.Active {
		t.Fatalf("recreated empty DB without manager_moved='in' must not be quarantined, got %+v err=%v", recQ, err)
	}

	// F6. Partial move state (owndb.moveData: CopyTables committed manager_moved='in' and/or
	//     manager.json recorded moved_to_own_database, while MarkMovedOut failed so hub DB has NO
	//     manager_moved='out' row): explicit --database-url WITHOUT --manager-database-url must fail
	//     closed instead of treating stale shared manager tables as combined.
	partialHubName := "pdr_ip_pmove_" + sfx
	partialMgrName := partialHubName + "_manager"
	partialHubURL := replaceDBName(t, baseURL, partialHubName)
	partialMgrURL := replaceDBName(t, baseURL, partialMgrName)
	partialHubT, err := backup.MakeTarget("hub", partialHubURL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	partialMgrT, err := backup.MakeTarget("manager", partialMgrURL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range []struct {
		t    backup.Target
		name string
	}{{partialHubT, partialHubName}, {partialMgrT, partialMgrName}} {
		if err := backup.CreateDatabase(ctx, pair.t, pair.name); err != nil {
			t.Fatal(err)
		}
		target, name := pair.t, pair.name
		t.Cleanup(func() {
			cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer ccancel()
			_ = backup.DropDatabase(cctx, target, name)
		})
	}
	partialHubDB, err := db.Open(ctx, partialHubURL, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	partialHubDB.Close()

	// Subcase F6a: manager.json under --home records moved_to_own_database while hub lacks manager_moved='out'
	// and derived DB lacks manager_moved='in' yet.
	partialMgrDB, err := db.Open(ctx, partialMgrURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	partialMgrDB.Close()

	partialHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(partialHome, "hub.json"), []byte(`{"database_url":"`+partialHubURL+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(partialHome, "managers", "assistant"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partialHome, "managers", "assistant", "manager.json"),
		[]byte(`{"database_name":"`+partialMgrName+`","moved_to_own_database":{"at":"2027-01-01T00:00:00Z"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	err = Run(ctx, []string{"promote", "--in-place", "--home", partialHome, "--database-url", partialHubURL, "--json"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "moved_to_own_database") {
		t.Fatalf("expected refusal when --database-url is paired with --home moved_to_own_database, got %v", err)
	}

	// Subcase F6b: Even WITHOUT --home, if the derived <hub>_manager DB has manager_moved='in'
	// while hub DB lacks manager_moved='out', explicit --database-url alone must refuse stale shared tables.
	partialMgrConn, err := backup.Connect(ctx, partialMgrT, partialMgrName, "dr-inplace-partial-in")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := partialMgrConn.Exec(ctx, `INSERT INTO manager_moved (direction, peer) VALUES ('in', 'hub-shared') ON CONFLICT (direction) DO NOTHING`); err != nil {
		_ = partialMgrConn.Close(ctx)
		t.Fatal(err)
	}
	_ = partialMgrConn.Close(ctx)

	out.Reset()
	errOut.Reset()
	err = Run(ctx, []string{"promote", "--in-place", "--database-url", partialHubURL, "--json"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "manager_moved='in'") {
		t.Fatalf("expected refusal when derived manager DB has manager_moved='in' and hub lacks manager_moved='out', got %v", err)
	}
	// Verify partialHubDB was NOT mutated/quarantined on either refusal.
	pHubCheck, err := db.AttachReadOnly(ctx, partialHubURL, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	pHubQ, err := pHubCheck.GetDRQuarantineFor(ctx, "hub")
	pMgrQ, mErr := pHubCheck.GetDRQuarantineFor(ctx, "manager")
	pHubCheck.Close()
	if err != nil || mErr != nil || pHubQ.Active || pMgrQ.Active {
		t.Fatalf("partial-move hub DB must remain untouched after refusal, got hubQ=%+v mgrQ=%+v err=%v/%v", pHubQ, pMgrQ, err, mErr)
	}

	// Once both --home moved_to_own_database and manager_moved='in' match on the separate DB,
	// --home discovery succeeds and quarantines the real separate manager DB (leaving stale shared tables alone).
	out.Reset()
	errOut.Reset()
	if err := Run(ctx, []string{"promote", "--in-place", "--home", partialHome, "--operator", "ops-partial-ok", "--json"}, &out, &errOut); err != nil {
		t.Fatalf("expected --home promote to succeed once separate manager DB has manager_moved='in', got %v stderr=%s", err, errOut.String())
	}
	pMgrLiveCheck, err := db.AttachReadOnly(ctx, partialMgrURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	pMgrLiveQ, err := pMgrLiveCheck.GetDRQuarantineFor(ctx, "manager")
	pMgrLiveCheck.Close()
	if err != nil || !pMgrLiveQ.Active {
		t.Fatalf("expected real moved-in separate manager DB to be quarantined, got %+v err=%v", pMgrLiveQ, err)
	}
}
