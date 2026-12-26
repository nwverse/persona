package passwordpake

import (
	"bytes"
	"crypto"
	"encoding/hex"
	"fmt"
	mrand "math/rand"
	"sync"
	"testing"

	"github.com/bytemare/ecc"
	"github.com/bytemare/ksf"
	"github.com/bytemare/opaque"
	"pgregory.net/rapid"
)

type rapidTB interface {
	Helper()
	Fatalf(format string, args ...any)
}

func rapidRequireWitnessHits(t *testing.T, hits map[string]int, names []string) {
	t.Helper()
	var missing []string
	for _, name := range names {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("rapid deterministic witness branches never executed: %v (all hits: %v)", missing, hits)
	}
}

func rapidRequireBranchHits(t *testing.T, hits map[string]int, names []string) {
	t.Helper()
	if testing.Short() {
		// rapid.Check reduces checks from 100 to 20 under -short, so a
		// Draw-driven branch map can miss a branch by chance. The deterministic
		// witnesses asserted by rapidRequireWitnessHits still verify every
		// branch under -short; default full runs enforce strict Draw-driven
		// branch coverage (see docs/lessons/testing.md).
		return
	}
	var missing []string
	for _, name := range names {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("rapid generator branches never executed: %v (all hits: %v)", missing, hits)
	}
}

func rapidPickString(rt *rapid.T, label string, values []string) string {
	return values[rapid.IntRange(0, len(values)-1).Draw(rt, label)]
}

func rapidPakeRequireError(tb rapidTB, label string, err error) {
	tb.Helper()
	if err == nil {
		tb.Fatalf("%s unexpectedly succeeded", label)
	}
}

func rapidPakeCallNoPanic(tb rapidTB, label string, fn func() error) (err error) {
	tb.Helper()
	defer func() {
		if r := recover(); r != nil {
			tb.Fatalf("%s panicked: %v", label, r)
		}
	}()
	return fn()
}

func rapidPakeSessionOptions(index, session int) ([]*opaque.ClientOptions, []*opaque.ServerOptions) {
	base := uint64(index*20 + session*4)
	nonceClient := byte(0x21 + base)
	nonceServer := byte(0x31 + base)
	maskServer := byte(0x41 + base)
	clientOpts := []*opaque.ClientOptions{{
		OPRFBlind: ecc.Ristretto255Sha512.NewScalar().SetUInt64(10 + base),
		AKE: &opaque.AKEOptions{
			SecretKeyShare: ecc.Ristretto255Sha512.NewScalar().SetUInt64(20 + base),
			Nonce:          bytes.Repeat([]byte{nonceClient}, 32),
		},
	}}
	serverOpts := []*opaque.ServerOptions{{
		MaskingNonce: bytes.Repeat([]byte{maskServer}, 32),
		AKE: &opaque.AKEOptions{
			SecretKeyShare: ecc.Ristretto255Sha512.NewScalar().SetUInt64(30 + base),
			Nonce:          bytes.Repeat([]byte{nonceServer}, 32),
		},
	}}
	return clientOpts, serverOpts
}

type rapidPakeSession struct {
	ke1        []byte
	ke2        []byte
	ke3        []byte
	clientMAC  []byte
	sessionKey []byte
}

type rapidPakeEntry struct {
	index        int
	hubKind      string
	hub          string
	password     []byte
	credID       []byte
	keys         []byte
	fresh        *opaque.Server
	recordBytes  []byte
	clientRecord *opaque.ClientRecord
	regReq       []byte
	regResp      []byte
	sessionA     rapidPakeSession
	sessionB     rapidPakeSession
}

func rapidPakeBuildEntry(t *testing.T, index int, hubKind, hub, password, credID string, sessions int) rapidPakeEntry {
	t.Helper()
	server, keys, err := NewServer(hub)
	if err != nil {
		t.Fatalf("NewServer(%s): %v", hubKind, err)
	}
	client, err := Configuration().Client()
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	regReq, err := client.RegistrationInit([]byte(password))
	if err != nil {
		t.Fatalf("RegistrationInit: %v", err)
	}
	regResp, err := server.RegistrationResponse(regReq, []byte(credID), nil)
	if err != nil {
		t.Fatalf("RegistrationResponse: %v", err)
	}
	record, _, err := client.RegistrationFinalize(regResp, ClientIdentity, []byte(ServerIdentity(hub)))
	if err != nil {
		t.Fatalf("RegistrationFinalize: %v", err)
	}
	recordBytes := record.Serialize()
	entry := rapidPakeEntry{
		index:        index,
		hubKind:      hubKind,
		hub:          hub,
		password:     []byte(password),
		credID:       []byte(credID),
		keys:         keys,
		fresh:        server,
		recordBytes:  recordBytes,
		clientRecord: &opaque.ClientRecord{CredentialIdentifier: []byte(credID), ClientIdentity: ClientIdentity, RegistrationRecord: record},
		regReq:       regReq.Serialize(),
		regResp:      regResp.Serialize(),
	}
	for sessionIdx := 0; sessionIdx < sessions; sessionIdx++ {
		clientOpts, serverOpts := rapidPakeSessionOptions(index, sessionIdx)
		c, err := Configuration().Client()
		if err != nil {
			t.Fatalf("session client: %v", err)
		}
		ke1, err := c.GenerateKE1(entry.password, clientOpts...)
		if err != nil {
			t.Fatalf("GenerateKE1: %v", err)
		}
		ke2, out, err := server.GenerateKE2(ke1, entry.clientRecord, serverOpts...)
		if err != nil {
			t.Fatalf("GenerateKE2: %v", err)
		}
		ke3, sessionKey, _, err := c.GenerateKE3(ke2, ClientIdentity, []byte(ServerIdentity(hub)))
		if err != nil {
			t.Fatalf("GenerateKE3: %v", err)
		}
		if !bytes.Equal(sessionKey, out.SessionSecret) {
			t.Fatalf("client and server session keys differ")
		}
		if err := server.LoginFinish(ke3, out.ClientMAC); err != nil {
			t.Fatalf("fresh LoginFinish: %v", err)
		}
		session := rapidPakeSession{
			ke1:        ke1.Serialize(),
			ke2:        ke2.Serialize(),
			ke3:        ke3.Serialize(),
			clientMAC:  append([]byte(nil), out.ClientMAC...),
			sessionKey: append([]byte(nil), sessionKey...),
		}
		if sessionIdx == 0 {
			entry.sessionA = session
		} else {
			entry.sessionB = session
		}
	}
	return entry
}

var (
	rapidPakeSharedPoolOnce sync.Once
	rapidPakeSharedPoolVal  []rapidPakeEntry
)

// rapidPakeSharedPool pre-registers real Configuration() credentials once per
// test process, covering empty, ASCII, Unicode and colon/slash hub identities.
// Only the first entry keeps two full sessions for cross-session replay tests.
func rapidPakeSharedPool(t *testing.T) []rapidPakeEntry {
	t.Helper()
	rapidPakeSharedPoolOnce.Do(func() {
		rapidPakeSharedPoolVal = []rapidPakeEntry{
			rapidPakeBuildEntry(t, 0, "empty", "", "pass-empty", "cred-empty", 2),
			rapidPakeBuildEntry(t, 1, "ascii", "hub-ascii", "pass-ascii", "cred-ascii", 1),
			rapidPakeBuildEntry(t, 2, "unicode", "hub-\u4e2d\u6587", "pass-unicode", "cred-unicode", 1),
			rapidPakeBuildEntry(t, 3, "colon-slash", "hub:colon/slash", "pass-colon-slash", "cred-colon-slash", 1),
		}
	})
	return rapidPakeSharedPoolVal
}

func rapidPakeReplaySession(tb rapidTB, server *opaque.Server, entry rapidPakeEntry, session rapidPakeSession, sessionIdx int) {
	tb.Helper()
	ke1, err := server.Deserialize.KE1(session.ke1)
	if err != nil {
		tb.Fatalf("replay KE1: %v", err)
	}
	_, serverOpts := rapidPakeSessionOptions(entry.index, sessionIdx)
	ke2, out, err := server.GenerateKE2(ke1, entry.clientRecord, serverOpts...)
	if err != nil {
		tb.Fatalf("replay GenerateKE2: %v", err)
	}
	if !bytes.Equal(ke2.Serialize(), session.ke2) {
		tb.Fatalf("replayed KE2 differs from cached session")
	}
	if !bytes.Equal(out.ClientMAC, session.clientMAC) {
		tb.Fatalf("replayed ClientMAC differs from cached session")
	}
	if !bytes.Equal(out.SessionSecret, session.sessionKey) {
		tb.Fatalf("replayed session secret differs from cached session key")
	}
	ke3, err := server.Deserialize.KE3(session.ke3)
	if err != nil {
		tb.Fatalf("replay KE3: %v", err)
	}
	if err := server.LoginFinish(ke3, out.ClientMAC); err != nil {
		tb.Fatalf("replay LoginFinish: %v", err)
	}
}

func TestRapidPasswordPakeSuiteAndIdentityPins(t *testing.T) {
	witnessHits := map[string]int{}
	required := []string{
		"pin:suite", "pin:client-identity", "pin:server-identity-prefix",
		"pin:server-identity-empty", "pin:server-identity-ascii",
		"pin:server-identity-unicode", "pin:server-identity-colon-slash",
		"pin:context", "pin:oprf", "pin:ake", "pin:group", "pin:kdf", "pin:mac",
		"pin:hash", "pin:ksf", "pin:ksf-params", "pin:config-serialized",
	}
	if Suite != "opaque-ristretto255-sha512-argon2id-v1" {
		t.Fatalf("Suite = %q", Suite)
	}
	witnessHits["pin:suite"]++
	if !bytes.Equal(ClientIdentity, []byte("persona-client")) {
		t.Fatalf("ClientIdentity = %q", ClientIdentity)
	}
	witnessHits["pin:client-identity"]++
	hubs := []struct {
		name string
		hub  string
	}{
		{"empty", ""},
		{"ascii", "hub-ascii"},
		{"unicode", "hub-\u4e2d\u6587"},
		{"colon-slash", "hub:colon/slash"},
	}
	for _, tc := range hubs {
		if got := ServerIdentity(tc.hub); got != "persona-hub:"+tc.hub {
			t.Fatalf("ServerIdentity(%s) = %q", tc.name, got)
		}
		witnessHits["pin:server-identity-"+tc.name]++
	}
	witnessHits["pin:server-identity-prefix"]++
	cfg := Configuration()
	if !bytes.Equal(cfg.Context, []byte("persona/client-password-login/v1")) {
		t.Fatalf("Configuration context = %q", cfg.Context)
	}
	witnessHits["pin:context"]++
	if cfg.OPRF != opaque.RistrettoSha512 || uint8(cfg.OPRF) != 1 {
		t.Fatalf("OPRF = %v (%d), want RistrettoSha512 (1)", cfg.OPRF, uint8(cfg.OPRF))
	}
	witnessHits["pin:oprf"]++
	if cfg.AKE != opaque.RistrettoSha512 || uint8(cfg.AKE) != 1 {
		t.Fatalf("AKE = %v (%d), want RistrettoSha512 (1)", cfg.AKE, uint8(cfg.AKE))
	}
	witnessHits["pin:ake"]++
	if cfg.OPRF.Group() != ecc.Ristretto255Sha512 || cfg.AKE.Group() != ecc.Ristretto255Sha512 {
		t.Fatalf("group = %v/%v, want Ristretto255Sha512", cfg.OPRF.Group(), cfg.AKE.Group())
	}
	witnessHits["pin:group"]++
	if cfg.KDF != crypto.SHA512 || uint8(cfg.KDF) != 7 {
		t.Fatalf("KDF = %v (%d), want SHA512 (7)", cfg.KDF, uint8(cfg.KDF))
	}
	witnessHits["pin:kdf"]++
	if cfg.MAC != crypto.SHA512 || uint8(cfg.MAC) != 7 {
		t.Fatalf("MAC = %v (%d), want SHA512 (7)", cfg.MAC, uint8(cfg.MAC))
	}
	witnessHits["pin:mac"]++
	if cfg.Hash != crypto.SHA512 || uint8(cfg.Hash) != 7 {
		t.Fatalf("Hash = %v (%d), want SHA512 (7)", cfg.Hash, uint8(cfg.Hash))
	}
	witnessHits["pin:hash"]++
	if cfg.KSF != ksf.Argon2id || uint8(cfg.KSF) != 1 {
		t.Fatalf("KSF = %v (%d), want Argon2id (1)", cfg.KSF, uint8(cfg.KSF))
	}
	witnessHits["pin:ksf"]++
	params := cfg.KSF.DefaultParameters()
	if len(params) != 3 || params[0] != 3 || params[1] != 65536 || params[2] != 4 {
		t.Fatalf("Argon2id parameters = %v, want [3 65536 4]", params)
	}
	witnessHits["pin:ksf-params"]++
	const wantSerialized = "0101010707070020706572736f6e612f636c69656e742d70617373776f72642d6c6f67696e2f7631"
	if got := hex.EncodeToString(cfg.Serialize()); got != wantSerialized {
		t.Fatalf("serialized configuration = %s, want %s", got, wantSerialized)
	}
	decoded, err := opaque.DeserializeConfiguration(cfg.Serialize())
	if err != nil {
		t.Fatalf("DeserializeConfiguration: %v", err)
	}
	if err := cfg.Equals(decoded); err != nil {
		t.Fatalf("configuration round trip: %v", err)
	}
	witnessHits["pin:config-serialized"]++
	rapidRequireWitnessHits(t, witnessHits, required)
}

func TestRapidPasswordPakeServerKeyPersistence(t *testing.T) {
	pool := rapidPakeSharedPool(t)
	corruptModes := []string{"truncate", "trailing", "bitflip", "empty", "garbage"}
	required := make([]string, 0, len(pool)+2+len(corruptModes))
	for _, entry := range pool {
		required = append(required, "hub:"+entry.hubKind)
	}
	required = append(required, "server:fresh", "server:restored")
	for _, mode := range corruptModes {
		required = append(required, "corrupt:"+mode)
	}
	witnessHits := map[string]int{}
	for _, entry := range pool {
		_, keys1, err := NewServer(entry.hub)
		if err != nil {
			t.Fatalf("witness NewServer1(%s): %v", entry.hubKind, err)
		}
		_, keys2, err := NewServer(entry.hub)
		if err != nil {
			t.Fatalf("witness NewServer2(%s): %v", entry.hubKind, err)
		}
		if bytes.Equal(keys1, keys2) {
			t.Fatalf("witness NewServer reused encoded key material for hub %s", entry.hubKind)
		}
		if _, err := Server(keys1); err != nil {
			t.Fatalf("witness Server(keys1) for %s: %v", entry.hubKind, err)
		}
		if _, err := Server(keys2); err != nil {
			t.Fatalf("witness Server(keys2) for %s: %v", entry.hubKind, err)
		}
		restored, err := Server(entry.keys)
		if err != nil {
			t.Fatalf("witness Server(persisted keys) for %s: %v", entry.hubKind, err)
		}
		rapidPakeReplaySession(t, entry.fresh, entry, entry.sessionA, 0)
		witnessHits["server:fresh"]++
		rapidPakeReplaySession(t, restored, entry, entry.sessionA, 0)
		witnessHits["server:restored"]++
		witnessHits["hub:"+entry.hubKind]++
		for _, mode := range corruptModes {
			corrupted := rapidPakeCorruptKeysDeterministic(mode, entry.keys)
			err = rapidPakeCallNoPanic(t, "witness Server(corrupted "+mode+")", func() error {
				_, err := Server(corrupted)
				return err
			})
			if err == nil {
				t.Fatalf("witness Server accepted corrupted keys mode=%s hub=%s", mode, entry.hubKind)
			}
			witnessHits["corrupt:"+mode]++
		}
	}
	rapidRequireWitnessHits(t, witnessHits, required)
	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(4, 6).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			prefix := fmt.Sprintf("s%d_", i)
			entry := pool[rapid.IntRange(0, len(pool)-1).Draw(rt, prefix+"hub")]
			_, keys1, err := NewServer(entry.hub)
			if err != nil {
				rt.Fatalf("NewServer1(%s): %v", entry.hubKind, err)
			}
			_, keys2, err := NewServer(entry.hub)
			if err != nil {
				rt.Fatalf("NewServer2(%s): %v", entry.hubKind, err)
			}
			if bytes.Equal(keys1, keys2) {
				rt.Fatalf("NewServer reused encoded key material for hub %s", entry.hubKind)
			}
			if _, err := Server(keys1); err != nil {
				rt.Fatalf("Server(keys1) for %s: %v", entry.hubKind, err)
			}
			if _, err := Server(keys2); err != nil {
				rt.Fatalf("Server(keys2) for %s: %v", entry.hubKind, err)
			}
			restored, err := Server(entry.keys)
			if err != nil {
				rt.Fatalf("Server(persisted keys) for %s: %v", entry.hubKind, err)
			}
			useFresh := rapid.Bool().Draw(rt, prefix+"fresh")
			server := restored
			if useFresh {
				server = entry.fresh
			}
			rapidPakeReplaySession(rt, server, entry, entry.sessionA, 0)
			if useFresh {
				genHits["server:fresh"]++
			} else {
				genHits["server:restored"]++
			}
			genHits["hub:"+entry.hubKind]++
			mode := rapidPickString(rt, prefix+"corrupt", corruptModes)
			corrupted := rapidPakeCorruptKeys(rt, prefix+"corrupt_", mode, entry.keys)
			err = rapidPakeCallNoPanic(rt, "Server(corrupted)", func() error {
				_, err := Server(corrupted)
				return err
			})
			if err == nil {
				rt.Fatalf("Server accepted corrupted keys mode=%s hub=%s", mode, entry.hubKind)
			}
			genHits["corrupt:"+mode]++
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

// rapidPakeCorruptKeysDeterministic mutates keys with fixed offsets and lengths
// so deterministic witnesses cover every corruption mode.
func rapidPakeCorruptKeysDeterministic(mode string, keys []byte) []byte {
	switch mode {
	case "truncate":
		return append([]byte(nil), keys[:len(keys)/2]...)
	case "trailing":
		return append(append([]byte(nil), keys...), 0xde, 0xad, 0xbe, 0xef)
	case "bitflip":
		out := append([]byte(nil), keys...)
		out[0] ^= 0x01
		return out
	case "empty":
		return []byte{}
	case "garbage":
		return []byte{0x00, 0xde, 0xad, 0xbe, 0xef}
	default:
		return nil
	}
}

func rapidPakeCorruptKeys(rt *rapid.T, prefix, mode string, keys []byte) []byte {
	switch mode {
	case "truncate":
		cut := rapid.IntRange(0, len(keys)-1).Draw(rt, prefix+"cut")
		return append([]byte(nil), keys[:cut]...)
	case "trailing":
		extra := rapid.IntRange(1, 32).Draw(rt, prefix+"extra")
		out := append([]byte(nil), keys...)
		for i := 0; i < extra; i++ {
			out = append(out, rapid.Byte().Draw(rt, fmt.Sprintf("%stail%d", prefix, i)))
		}
		return out
	case "bitflip":
		out := append([]byte(nil), keys...)
		flips := rapid.IntRange(1, 4).Draw(rt, prefix+"flips")
		base := rapid.IntRange(0, 68).Draw(rt, prefix+"base")
		// Only the structurally validated prefix (group, scalar, public key and
		// length headers) is flipped: OPRF seed payload bytes and identity bytes
		// are opaque length-checked fields whose bit flips stay valid encodings.
		for i := 0; i < flips; i++ {
			pos := (base + i) % 69
			bit := rapid.IntRange(0, 7).Draw(rt, fmt.Sprintf("%sbit%d", prefix, i))
			out[pos] ^= byte(1 << uint(bit))
		}
		return out
	case "empty":
		if rapid.Bool().Draw(rt, prefix+"nil") {
			return nil
		}
		return []byte{}
	case "garbage":
		n := rapid.IntRange(1, 160).Draw(rt, prefix+"len")
		out := make([]byte, n)
		seed := rapid.Int64().Draw(rt, prefix+"seed")
		rng := mrand.New(mrand.NewSource(seed))
		if _, err := rng.Read(out); err != nil {
			rt.Fatalf("garbage bytes: %v", err)
		}
		badGroups := []byte{0x00, 0x02, 0x03, 0x04, 0x05, 0xff}
		out[0] = badGroups[rapid.IntRange(0, len(badGroups)-1).Draw(rt, prefix+"group")]
		return out
	default:
		rt.Fatalf("unknown corruption mode %q", mode)
		return nil
	}
}

type rapidPakeNegativeCache struct {
	wrongPasswordKE1      []byte
	wrongPasswordKE2      []byte
	wrongCredIDKE2        []byte
	crossHubKE2           []byte
	wrongContextServerKE2 []byte
}

var rapidPakeScenarios = []string{
	"login-fresh-A", "login-restored-A", "login-fresh-B", "login-restored-B",
	"replay-ke3", "replay-clientmac",
	"wrong-password", "wrong-credid", "cross-hub", "wrong-context-server",
}

func rapidPakeRunScenario(tb rapidTB, pool []rapidPakeEntry, negatives []rapidPakeNegativeCache, scenario string, entry rapidPakeEntry) {
	tb.Helper()
	switch scenario {
	case "login-fresh-A":
		rapidPakeReplaySession(tb, entry.fresh, entry, entry.sessionA, 0)
	case "login-restored-A":
		restored, err := Server(entry.keys)
		if err != nil {
			tb.Fatalf("login-restored-A Server(keys): %v", err)
		}
		rapidPakeReplaySession(tb, restored, entry, entry.sessionA, 0)
	case "login-fresh-B":
		rapidPakeReplaySession(tb, entry.fresh, entry, entry.sessionB, 1)
	case "login-restored-B":
		restored, err := Server(entry.keys)
		if err != nil {
			tb.Fatalf("login-restored-B Server(keys): %v", err)
		}
		rapidPakeReplaySession(tb, restored, entry, entry.sessionB, 1)
	case "replay-ke3":
		restored, err := Server(entry.keys)
		if err != nil {
			tb.Fatalf("replay-ke3 Server(keys): %v", err)
		}
		ke3A, err := restored.Deserialize.KE3(entry.sessionA.ke3)
		if err != nil {
			tb.Fatalf("replay-ke3 parse: %v", err)
		}
		rapidPakeRequireError(tb, "replay KE3 A into session B", restored.LoginFinish(ke3A, entry.sessionB.clientMAC))
	case "replay-clientmac":
		restored, err := Server(entry.keys)
		if err != nil {
			tb.Fatalf("replay-clientmac Server(keys): %v", err)
		}
		ke3B, err := restored.Deserialize.KE3(entry.sessionB.ke3)
		if err != nil {
			tb.Fatalf("replay-clientmac parse: %v", err)
		}
		rapidPakeRequireError(tb, "replay ClientMAC A into session B", restored.LoginFinish(ke3B, entry.sessionA.clientMAC))
	case "wrong-password":
		restored, err := Server(entry.keys)
		if err != nil {
			tb.Fatalf("wrong-password Server(keys): %v", err)
		}
		ke1, err := restored.Deserialize.KE1(negatives[entry.index].wrongPasswordKE1)
		if err != nil {
			tb.Fatalf("wrong-password parse KE1: %v", err)
		}
		_, serverOpts := rapidPakeSessionOptions(entry.index, 0)
		ke2, _, err := restored.GenerateKE2(ke1, entry.clientRecord, serverOpts...)
		if err != nil {
			tb.Fatalf("wrong-password GenerateKE2: %v", err)
		}
		got := ke2.Serialize()
		if !bytes.Equal(got, negatives[entry.index].wrongPasswordKE2) {
			tb.Fatalf("wrong-password KE2 differs from cached rejection transcript")
		}
		if bytes.Equal(got, entry.sessionA.ke2) {
			tb.Fatalf("wrong-password KE2 equals valid KE2")
		}
	case "wrong-credid":
		restored, err := Server(entry.keys)
		if err != nil {
			tb.Fatalf("wrong-credid Server(keys): %v", err)
		}
		ke1, err := restored.Deserialize.KE1(entry.sessionA.ke1)
		if err != nil {
			tb.Fatalf("wrong-credid parse KE1: %v", err)
		}
		_, serverOpts := rapidPakeSessionOptions(entry.index, 0)
		wrongRecord := &opaque.ClientRecord{
			CredentialIdentifier: []byte("wrong-cred"),
			ClientIdentity:       ClientIdentity,
			RegistrationRecord:   entry.clientRecord.RegistrationRecord,
		}
		ke2, _, err := restored.GenerateKE2(ke1, wrongRecord, serverOpts...)
		if err != nil {
			tb.Fatalf("wrong-credid GenerateKE2: %v", err)
		}
		got := ke2.Serialize()
		if !bytes.Equal(got, negatives[entry.index].wrongCredIDKE2) {
			tb.Fatalf("wrong-credid KE2 differs from cached rejection transcript")
		}
		if bytes.Equal(got, entry.sessionA.ke2) {
			tb.Fatalf("wrong-credid KE2 equals valid KE2")
		}
	case "cross-hub":
		otherEntry := pool[(entry.index+1)%len(pool)]
		other, err := Server(otherEntry.keys)
		if err != nil {
			tb.Fatalf("cross-hub Server(other keys): %v", err)
		}
		ke1, err := other.Deserialize.KE1(entry.sessionA.ke1)
		if err != nil {
			tb.Fatalf("cross-hub parse KE1: %v", err)
		}
		_, serverOpts := rapidPakeSessionOptions(entry.index, 0)
		ke2, _, err := other.GenerateKE2(ke1, entry.clientRecord, serverOpts...)
		if err != nil {
			tb.Fatalf("cross-hub GenerateKE2: %v", err)
		}
		got := ke2.Serialize()
		if !bytes.Equal(got, negatives[entry.index].crossHubKE2) {
			tb.Fatalf("cross-hub KE2 differs from cached rejection transcript")
		}
		if bytes.Equal(got, entry.sessionA.ke2) {
			tb.Fatalf("cross-hub KE2 equals valid KE2")
		}
	case "wrong-context-server":
		wrongCfg := Configuration()
		wrongCfg.Context = []byte("persona/client-password-login/wrong")
		km, err := wrongCfg.DecodeServerKeyMaterial(entry.keys)
		if err != nil {
			tb.Fatalf("wrong-context-server DecodeServerKeyMaterial: %v", err)
		}
		wrongServer, err := wrongCfg.Server()
		if err != nil {
			tb.Fatalf("wrong-context-server Server: %v", err)
		}
		if err := wrongServer.SetKeyMaterial(km); err != nil {
			tb.Fatalf("wrong-context-server SetKeyMaterial: %v", err)
		}
		ke1, err := wrongServer.Deserialize.KE1(entry.sessionA.ke1)
		if err != nil {
			tb.Fatalf("wrong-context-server parse KE1: %v", err)
		}
		_, serverOpts := rapidPakeSessionOptions(entry.index, 0)
		ke2, _, err := wrongServer.GenerateKE2(ke1, entry.clientRecord, serverOpts...)
		if err != nil {
			tb.Fatalf("wrong-context-server GenerateKE2: %v", err)
		}
		got := ke2.Serialize()
		if !bytes.Equal(got, negatives[entry.index].wrongContextServerKE2) {
			tb.Fatalf("wrong-context-server KE2 differs from cached rejection transcript")
		}
		if bytes.Equal(got, entry.sessionA.ke2) {
			tb.Fatalf("wrong-context-server KE2 equals valid KE2")
		}
	default:
		tb.Fatalf("unknown scenario %q", scenario)
	}
}

func TestRapidPasswordPakeRealConfigurationInvariants(t *testing.T) {
	pool := rapidPakeSharedPool(t)
	witnessHits := map[string]int{}
	requiredWitness := []string{
		"login:fresh", "login:restored",
		"negative:wrong-password", "negative:wrong-server-identity",
		"negative:wrong-client-identity", "negative:wrong-context-client",
		"negative:wrong-context-server", "negative:wrong-credential-id",
		"negative:cross-hub-server-key-mismatch",
		"negative:cross-session-replay-ke3", "negative:cross-session-replay-client-mac",
	}
	negatives := make([]rapidPakeNegativeCache, len(pool))
	wrongContext := []byte("persona/client-password-login/wrong")
	for i := range pool {
		entry := pool[i]
		rapidPakeReplaySession(t, entry.fresh, entry, entry.sessionA, 0)
		restored, err := Server(entry.keys)
		if err != nil {
			t.Fatalf("Server(keys) for %s: %v", entry.hubKind, err)
		}
		rapidPakeReplaySession(t, restored, entry, entry.sessionA, 0)
		witnessHits["login:fresh"]++
		witnessHits["login:restored"]++
		if len(entry.sessionB.ke1) > 0 {
			rapidPakeReplaySession(t, entry.fresh, entry, entry.sessionB, 1)
			rapidPakeReplaySession(t, restored, entry, entry.sessionB, 1)
			if bytes.Equal(entry.sessionA.clientMAC, entry.sessionB.clientMAC) {
				t.Fatalf("sessions A and B share ClientMAC for %s", entry.hubKind)
			}
			ke3A, err := restored.Deserialize.KE3(entry.sessionA.ke3)
			if err != nil {
				t.Fatalf("replay KE3 A parse: %v", err)
			}
			rapidPakeRequireError(t, "replay KE3 A into session B", restored.LoginFinish(ke3A, entry.sessionB.clientMAC))
			witnessHits["negative:cross-session-replay-ke3"]++
			ke3B, err := restored.Deserialize.KE3(entry.sessionB.ke3)
			if err != nil {
				t.Fatalf("replay KE3 B parse: %v", err)
			}
			rapidPakeRequireError(t, "replay ClientMAC A into session B", restored.LoginFinish(ke3B, entry.sessionA.clientMAC))
			witnessHits["negative:cross-session-replay-client-mac"]++
		}
		clientOpts, serverOpts := rapidPakeSessionOptions(entry.index, 0)

		wrongPassword := []byte("wrong-" + string(entry.password))
		c, err := Configuration().Client()
		if err != nil {
			t.Fatalf("wrong-password client: %v", err)
		}
		ke1, err := c.GenerateKE1(wrongPassword, clientOpts...)
		if err != nil {
			t.Fatalf("wrong-password GenerateKE1: %v", err)
		}
		ke2, _, err := restored.GenerateKE2(ke1, entry.clientRecord, serverOpts...)
		if err != nil {
			t.Fatalf("wrong-password GenerateKE2: %v", err)
		}
		negatives[i].wrongPasswordKE1 = ke1.Serialize()
		negatives[i].wrongPasswordKE2 = ke2.Serialize()
		if bytes.Equal(negatives[i].wrongPasswordKE2, entry.sessionA.ke2) {
			t.Fatalf("wrong-password KE2 equals valid KE2 for %s", entry.hubKind)
		}

		ke1A, err := restored.Deserialize.KE1(entry.sessionA.ke1)
		if err != nil {
			t.Fatalf("wrong-input KE1 parse for %s: %v", entry.hubKind, err)
		}
		wrongRecord := &opaque.ClientRecord{
			CredentialIdentifier: []byte("wrong-cred"),
			ClientIdentity:       ClientIdentity,
			RegistrationRecord:   entry.clientRecord.RegistrationRecord,
		}
		ke2, _, err = restored.GenerateKE2(ke1A, wrongRecord, serverOpts...)
		if err != nil {
			t.Fatalf("wrong-credential-id GenerateKE2: %v", err)
		}
		negatives[i].wrongCredIDKE2 = ke2.Serialize()
		if bytes.Equal(negatives[i].wrongCredIDKE2, entry.sessionA.ke2) {
			t.Fatalf("wrong-credential-id KE2 equals valid KE2 for %s", entry.hubKind)
		}

		otherEntry := pool[(i+1)%len(pool)]
		otherServer, err := Server(otherEntry.keys)
		if err != nil {
			t.Fatalf("cross-hub Server(other keys): %v", err)
		}
		otherKE1, err := otherServer.Deserialize.KE1(entry.sessionA.ke1)
		if err != nil {
			t.Fatalf("cross-hub KE1 parse: %v", err)
		}
		ke2, _, err = otherServer.GenerateKE2(otherKE1, entry.clientRecord, serverOpts...)
		if err != nil {
			t.Fatalf("cross-hub GenerateKE2: %v", err)
		}
		negatives[i].crossHubKE2 = ke2.Serialize()
		if bytes.Equal(negatives[i].crossHubKE2, entry.sessionA.ke2) {
			t.Fatalf("cross-hub KE2 equals valid KE2 for %s", entry.hubKind)
		}

		wrongServerCfg := Configuration()
		wrongServerCfg.Context = append([]byte(nil), wrongContext...)
		wrongKM, err := wrongServerCfg.DecodeServerKeyMaterial(entry.keys)
		if err != nil {
			t.Fatalf("wrong-context-server DecodeServerKeyMaterial: %v", err)
		}
		wrongServer, err := wrongServerCfg.Server()
		if err != nil {
			t.Fatalf("wrong-context-server Server: %v", err)
		}
		if err := wrongServer.SetKeyMaterial(wrongKM); err != nil {
			t.Fatalf("wrong-context-server SetKeyMaterial: %v", err)
		}
		wrongCtxKE1, err := wrongServer.Deserialize.KE1(entry.sessionA.ke1)
		if err != nil {
			t.Fatalf("wrong-context-server KE1 parse: %v", err)
		}
		ke2, _, err = wrongServer.GenerateKE2(wrongCtxKE1, entry.clientRecord, serverOpts...)
		if err != nil {
			t.Fatalf("wrong-context-server GenerateKE2: %v", err)
		}
		negatives[i].wrongContextServerKE2 = ke2.Serialize()
		if bytes.Equal(negatives[i].wrongContextServerKE2, entry.sessionA.ke2) {
			t.Fatalf("wrong-context-server KE2 equals valid KE2 for %s", entry.hubKind)
		}
	}

	negativeEntry := pool[0]
	negativeRestored, err := Server(negativeEntry.keys)
	if err != nil {
		t.Fatalf("negative Server(keys): %v", err)
	}
	clientOpts, _ := rapidPakeSessionOptions(negativeEntry.index, 0)
	requireClientReject := func(label string, password, clientIdentity, serverIdentity []byte, cfg *opaque.Configuration, ke2Bytes []byte) {
		t.Helper()
		c, err := cfg.Client()
		if err != nil {
			t.Fatalf("%s client: %v", label, err)
		}
		if _, err := c.GenerateKE1(password, clientOpts...); err != nil {
			t.Fatalf("%s GenerateKE1: %v", label, err)
		}
		ke2, err := negativeRestored.Deserialize.KE2(ke2Bytes)
		if err != nil {
			t.Fatalf("%s KE2 parse: %v", label, err)
		}
		_, _, _, err = c.GenerateKE3(ke2, clientIdentity, serverIdentity)
		rapidPakeRequireError(t, label, err)
	}
	hub := negativeEntry.hub
	serverID := []byte(ServerIdentity(hub))
	clientID := ClientIdentity
	correctCfg := Configuration()
	wrongClientCfg := Configuration()
	wrongClientCfg.Context = append([]byte(nil), wrongContext...)

	requireClientReject("wrong password", []byte("wrong-"+string(negativeEntry.password)), clientID, serverID, correctCfg, negatives[0].wrongPasswordKE2)
	witnessHits["negative:wrong-password"]++
	requireClientReject("wrong server identity", negativeEntry.password, clientID, []byte(ServerIdentity(hub+"-other")), correctCfg, negativeEntry.sessionA.ke2)
	witnessHits["negative:wrong-server-identity"]++
	requireClientReject("wrong client identity", negativeEntry.password, []byte("other-client"), serverID, correctCfg, negativeEntry.sessionA.ke2)
	witnessHits["negative:wrong-client-identity"]++
	requireClientReject("wrong client context", negativeEntry.password, clientID, serverID, wrongClientCfg, negativeEntry.sessionA.ke2)
	witnessHits["negative:wrong-context-client"]++
	requireClientReject("wrong server context", negativeEntry.password, clientID, serverID, correctCfg, negatives[0].wrongContextServerKE2)
	witnessHits["negative:wrong-context-server"]++
	requireClientReject("wrong credential identifier", negativeEntry.password, clientID, serverID, correctCfg, negatives[0].wrongCredIDKE2)
	witnessHits["negative:wrong-credential-id"]++
	requireClientReject("cross-hub server key mismatch", negativeEntry.password, clientID, serverID, correctCfg, negatives[0].crossHubKE2)
	witnessHits["negative:cross-hub-server-key-mismatch"]++

	rapidRequireWitnessHits(t, witnessHits, requiredWitness)

	required := make([]string, 0, len(rapidPakeScenarios)+len(pool))
	for _, scenario := range rapidPakeScenarios {
		required = append(required, "scenario:"+scenario)
	}
	for _, entry := range pool {
		required = append(required, "hub:"+entry.hubKind)
	}
	deterministicEntries := func(scenario string) []rapidPakeEntry {
		switch scenario {
		case "login-fresh-B", "login-restored-B", "replay-ke3", "replay-clientmac":
			return pool[:1]
		default:
			return pool
		}
	}
	for _, scenario := range rapidPakeScenarios {
		for _, entry := range deterministicEntries(scenario) {
			rapidPakeRunScenario(t, pool, negatives, scenario, entry)
			witnessHits["scenario:"+scenario]++
			witnessHits["hub:"+entry.hubKind]++
		}
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(8, 12).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			prefix := fmt.Sprintf("s%d_", i)
			scenario := rapidPickString(rt, prefix+"scenario", rapidPakeScenarios)
			var entry rapidPakeEntry
			switch scenario {
			case "login-fresh-B", "login-restored-B", "replay-ke3", "replay-clientmac":
				entry = pool[0]
			default:
				entry = pool[rapid.IntRange(0, len(pool)-1).Draw(rt, prefix+"entry")]
			}
			rapidPakeRunScenario(rt, pool, negatives, scenario, entry)
			genHits["scenario:"+scenario]++
			genHits["hub:"+entry.hubKind]++
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

var rapidPakeWireKinds = []string{
	"RegistrationRequest", "RegistrationResponse", "RegistrationRecord",
	"KE1", "KE2", "KE3", "ClientMAC",
}
var rapidPakeWireModes = []string{"tamper", "truncate", "extend"}

func rapidPakeTamperWire(rt *rapid.T, prefix, mode, kind string, original []byte) []byte {
	switch mode {
	case "tamper":
		if kind == "ClientMAC" {
			out := append([]byte(nil), original...)
			out[0] ^= 1
			return out
		}
		if kind == "KE3" {
			return make([]byte, len(original))
		}
		return bytes.Repeat([]byte{0xff}, len(original))
	case "truncate":
		cut := rapid.IntRange(1, len(original)-1).Draw(rt, prefix+"cut")
		return append([]byte(nil), original[:cut]...)
	case "extend":
		extra := rapid.SliceOfN(rapid.Byte(), 1, 16).Draw(rt, prefix+"extra")
		return append(append([]byte(nil), original...), extra...)
	default:
		rt.Fatalf("unknown wire tamper mode %q", mode)
		return nil
	}
}

func TestRapidPasswordPakeWireTampering(t *testing.T) {
	entry := rapidPakeSharedPool(t)[0]
	witnessHits := map[string]int{}
	requiredWitness := []string{
		"tamper:ke1-nonce", "tamper:ke2-server-mac",
		"tamper:registration-record-masking-key",
		"tamper:ke3-client-mac", "tamper:client-mac",
	}
	restored, err := Server(entry.keys)
	if err != nil {
		t.Fatalf("Server(keys): %v", err)
	}
	clientOpts, serverOpts := rapidPakeSessionOptions(entry.index, 0)

	tamperedKE1 := append([]byte(nil), entry.sessionA.ke1...)
	tamperedKE1[32] ^= 1
	parsedKE1, err := restored.Deserialize.KE1(tamperedKE1)
	if err != nil {
		t.Fatalf("tampered KE1 nonce should parse: %v", err)
	}
	c, err := Configuration().Client()
	if err != nil {
		t.Fatalf("tamper KE1 client: %v", err)
	}
	if _, err := c.GenerateKE1(entry.password, clientOpts...); err != nil {
		t.Fatalf("tamper KE1 GenerateKE1: %v", err)
	}
	ke2, _, err := restored.GenerateKE2(parsedKE1, entry.clientRecord, serverOpts...)
	if err != nil {
		t.Fatalf("tamper KE1 GenerateKE2: %v", err)
	}
	_, _, _, err = c.GenerateKE3(ke2, ClientIdentity, []byte(ServerIdentity(entry.hub)))
	rapidPakeRequireError(t, "tampered KE1 nonce", err)
	witnessHits["tamper:ke1-nonce"]++

	c, err = Configuration().Client()
	if err != nil {
		t.Fatalf("tamper KE2 client: %v", err)
	}
	ke1, err := c.GenerateKE1(entry.password, clientOpts...)
	if err != nil {
		t.Fatalf("tamper KE2 GenerateKE1: %v", err)
	}
	ke2, _, err = restored.GenerateKE2(ke1, entry.clientRecord, serverOpts...)
	if err != nil {
		t.Fatalf("tamper KE2 GenerateKE2: %v", err)
	}
	tamperedKE2 := append([]byte(nil), ke2.Serialize()...)
	tamperedKE2[len(tamperedKE2)-1] ^= 1
	parsedKE2, err := restored.Deserialize.KE2(tamperedKE2)
	if err != nil {
		t.Fatalf("tampered KE2 server mac should parse: %v", err)
	}
	_, _, _, err = c.GenerateKE3(parsedKE2, ClientIdentity, []byte(ServerIdentity(entry.hub)))
	rapidPakeRequireError(t, "tampered KE2 server mac", err)
	witnessHits["tamper:ke2-server-mac"]++

	tamperedRecordBytes := append([]byte(nil), entry.recordBytes...)
	tamperedRecordBytes[32] ^= 1
	tamperedRecord, err := restored.Deserialize.RegistrationRecord(tamperedRecordBytes)
	if err != nil {
		t.Fatalf("tampered record masking key should parse: %v", err)
	}
	c, err = Configuration().Client()
	if err != nil {
		t.Fatalf("tamper record client: %v", err)
	}
	ke1, err = c.GenerateKE1(entry.password, clientOpts...)
	if err != nil {
		t.Fatalf("tamper record GenerateKE1: %v", err)
	}
	ke2, _, err = restored.GenerateKE2(ke1, &opaque.ClientRecord{
		CredentialIdentifier: entry.credID,
		ClientIdentity:       ClientIdentity,
		RegistrationRecord:   tamperedRecord,
	}, serverOpts...)
	if err != nil {
		t.Fatalf("tamper record GenerateKE2: %v", err)
	}
	_, _, _, err = c.GenerateKE3(ke2, ClientIdentity, []byte(ServerIdentity(entry.hub)))
	rapidPakeRequireError(t, "tampered registration record masking key", err)
	witnessHits["tamper:registration-record-masking-key"]++

	ke3, err := restored.Deserialize.KE3(entry.sessionA.ke3)
	if err != nil {
		t.Fatalf("tamper KE3 parse: %v", err)
	}
	tamperedKE3Bytes := append([]byte(nil), entry.sessionA.ke3...)
	tamperedKE3Bytes[len(tamperedKE3Bytes)-1] ^= 1
	tamperedKE3, err := restored.Deserialize.KE3(tamperedKE3Bytes)
	if err != nil {
		t.Fatalf("tampered KE3 should parse: %v", err)
	}
	rapidPakeRequireError(t, "tampered KE3 client mac", restored.LoginFinish(tamperedKE3, entry.sessionA.clientMAC))
	witnessHits["tamper:ke3-client-mac"]++

	tamperedMAC := append([]byte(nil), entry.sessionA.clientMAC...)
	tamperedMAC[0] ^= 1
	rapidPakeRequireError(t, "tampered ClientMAC", restored.LoginFinish(ke3, tamperedMAC))
	witnessHits["tamper:client-mac"]++
	rapidRequireWitnessHits(t, witnessHits, requiredWitness)

	required := make([]string, 0, len(rapidPakeWireKinds)*len(rapidPakeWireModes))
	for _, kind := range rapidPakeWireKinds {
		for _, mode := range rapidPakeWireModes {
			required = append(required, "case:"+kind+":"+mode)
		}
	}
	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(16, 24).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			prefix := fmt.Sprintf("s%d_", i)
			kind := rapidPickString(rt, prefix+"message", rapidPakeWireKinds)
			mode := rapidPickString(rt, prefix+"mode", rapidPakeWireModes)
			var original []byte
			switch kind {
			case "RegistrationRequest":
				original = entry.regReq
			case "RegistrationResponse":
				original = entry.regResp
			case "RegistrationRecord":
				original = entry.recordBytes
			case "KE1":
				original = entry.sessionA.ke1
			case "KE2":
				original = entry.sessionA.ke2
			case "KE3":
				original = entry.sessionA.ke3
			case "ClientMAC":
				original = entry.sessionA.clientMAC
			default:
				rt.Fatalf("unknown wire message kind %q", kind)
			}
			mutated := rapidPakeTamperWire(rt, prefix, mode, kind, original)
			var err error
			if kind == "ClientMAC" {
				ke3, derr := entry.fresh.Deserialize.KE3(entry.sessionA.ke3)
				if derr != nil {
					rt.Fatalf("parse reference KE3: %v", derr)
				}
				err = rapidPakeCallNoPanic(rt, "LoginFinish("+mode+")", func() error {
					return entry.fresh.LoginFinish(ke3, mutated)
				})
			} else {
				err = rapidPakeCallNoPanic(rt, kind+"("+mode+")", func() error {
					switch kind {
					case "RegistrationRequest":
						_, e := entry.fresh.Deserialize.RegistrationRequest(mutated)
						return e
					case "RegistrationResponse":
						_, e := entry.fresh.Deserialize.RegistrationResponse(mutated)
						return e
					case "RegistrationRecord":
						_, e := entry.fresh.Deserialize.RegistrationRecord(mutated)
						return e
					case "KE1":
						_, e := entry.fresh.Deserialize.KE1(mutated)
						return e
					case "KE2":
						_, e := entry.fresh.Deserialize.KE2(mutated)
						return e
					case "KE3":
						_, e := entry.fresh.Deserialize.KE3(mutated)
						return e
					}
					return nil
				})
			}
			if err == nil {
				rt.Fatalf("wire message %s accepted tamper mode %s", kind, mode)
			}
			genHits["case:"+kind+":"+mode]++
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

const (
	rapidPakeFixedKeysHex   = "010020843567bd031b1fc903775f1738ac49966d83e5ee25e9095b4b9a8c715cee4b0500207edf92d459b111dce882afb33b60aa66c685ceca133b4921a52dbcae6c28cd240040315c9f01066f893fec4a9491e75de7e4674b476ca23dc5871491527e82fbff00d75e4a51292c4ccac084c43a3a27e82540d8b79296215788ac8c4c3a8f5dcb700016706572736f6e612d6875623a636f6d7061742d687562"
	rapidPakeFixedRecordHex = "ee0c1c82fb3336036c50f84afdb44152955991e5aa0dce4190b3a00e3ec86f1250deb8ecb0299bc4dbfc2c59c33eab1673f117622a50174f4eadc509493043198c7d4d95bbcfadb8d77bd7e3369f9f05ccc3d3f6fcee43832767eed95e0b101ecda919f92cbba11b6ec069062082742522e27119f4dcfb297c089edb94b22cd12884721b2292a0feb1a38dd01d52880bc3891bd12b8f037e8f53de199d2c71c2fd2e0a7edc9dabbb010d69c4e801da120497e4f16b48100b11519afe1de07fd4"
	rapidPakeFixedHub       = "compat-hub"
	rapidPakeFixedPassword  = "compat-password-2026"
	rapidPakeFixedCredID    = "compat-cred-1"
)

func TestRapidPasswordPakeCompatibilityVectors(t *testing.T) {
	witnessHits := map[string]int{}
	required := []string{
		"vector:server-decode", "vector:key-material-decode",
		"vector:record-decode", "vector:valid-login",
		"vector:wrong-password", "vector:mutated-keys",
	}
	keys, err := hex.DecodeString(rapidPakeFixedKeysHex)
	if err != nil {
		t.Fatalf("decode fixed keys hex: %v", err)
	}
	recordBytes, err := hex.DecodeString(rapidPakeFixedRecordHex)
	if err != nil {
		t.Fatalf("decode fixed record hex: %v", err)
	}
	server, err := Server(keys)
	if err != nil {
		t.Fatalf("Server(fixed keys): %v", err)
	}
	witnessHits["vector:server-decode"]++
	km, err := Configuration().DecodeServerKeyMaterial(keys)
	if err != nil {
		t.Fatalf("DecodeServerKeyMaterial(fixed keys): %v", err)
	}
	if !bytes.Equal(km.Identity, []byte(ServerIdentity(rapidPakeFixedHub))) {
		t.Fatalf("fixed key material identity = %q", km.Identity)
	}
	witnessHits["vector:key-material-decode"]++
	record, err := server.Deserialize.RegistrationRecord(recordBytes)
	if err != nil {
		t.Fatalf("Deserialize.RegistrationRecord(fixed record): %v", err)
	}
	witnessHits["vector:record-decode"]++

	clientRecord := &opaque.ClientRecord{
		CredentialIdentifier: []byte(rapidPakeFixedCredID),
		ClientIdentity:       ClientIdentity,
		RegistrationRecord:   record,
	}
	client, err := Configuration().Client()
	if err != nil {
		t.Fatalf("fixed vector client: %v", err)
	}
	ke1, err := client.GenerateKE1([]byte(rapidPakeFixedPassword))
	if err != nil {
		t.Fatalf("fixed vector GenerateKE1: %v", err)
	}
	ke2, out, err := server.GenerateKE2(ke1, clientRecord)
	if err != nil {
		t.Fatalf("fixed vector GenerateKE2: %v", err)
	}
	ke3, sessionKey, _, err := client.GenerateKE3(ke2, ClientIdentity, []byte(ServerIdentity(rapidPakeFixedHub)))
	if err != nil {
		t.Fatalf("fixed vector GenerateKE3: %v", err)
	}
	if !bytes.Equal(sessionKey, out.SessionSecret) {
		t.Fatalf("fixed vector client and server session keys differ")
	}
	if err := server.LoginFinish(ke3, out.ClientMAC); err != nil {
		t.Fatalf("fixed vector LoginFinish: %v", err)
	}
	witnessHits["vector:valid-login"]++

	wrongClient, err := Configuration().Client()
	if err != nil {
		t.Fatalf("fixed vector wrong client: %v", err)
	}
	wrongKE1, err := wrongClient.GenerateKE1([]byte("wrong-" + rapidPakeFixedPassword))
	if err != nil {
		t.Fatalf("fixed vector wrong GenerateKE1: %v", err)
	}
	wrongKE2, _, err := server.GenerateKE2(wrongKE1, clientRecord)
	if err != nil {
		t.Fatalf("fixed vector wrong GenerateKE2: %v", err)
	}
	_, _, _, err = wrongClient.GenerateKE3(wrongKE2, ClientIdentity, []byte(ServerIdentity(rapidPakeFixedHub)))
	rapidPakeRequireError(t, "fixed vector wrong password", err)
	witnessHits["vector:wrong-password"]++

	for _, pos := range []int{0, 10, 40} {
		mutated := append([]byte(nil), keys...)
		mutated[pos] ^= 1
		if _, err := Server(mutated); err == nil {
			t.Fatalf("Server accepted fixed keys mutated at %d", pos)
		}
	}
	witnessHits["vector:mutated-keys"]++

	rapidRequireWitnessHits(t, witnessHits, required)
}
