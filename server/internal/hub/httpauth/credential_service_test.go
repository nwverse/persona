package httpauth

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// pausedCredentialStore returns the snapshot read before revocation only after the test releases it.
type pausedCredentialStore struct {
	rows    map[string]db.DeviceToken
	mu      sync.Mutex
	revoked map[string]bool
	read    chan struct{}
	release chan struct{}
}

func (s *pausedCredentialStore) DeviceTokenByHash(ctx context.Context, hash string) (*db.DeviceToken, error) {
	s.mu.Lock()
	t, ok := s.rows[hash]
	revoked := s.revoked[t.ID]
	s.mu.Unlock()
	if !ok || revoked {
		return nil, nil
	}
	if s.read != nil {
		close(s.read)
		select {
		case <-s.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &t, nil
}

func (s *pausedCredentialStore) PairTokenByHash(context.Context, string) (*db.PairToken, error) {
	return nil, nil
}

func (s *pausedCredentialStore) RevokeDeviceToken(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revoked[id] {
		return false, nil
	}
	s.revoked[id] = true
	return true, nil
}

func TestDeviceTokenLookupConcurrentRevocation(t *testing.T) {
	for _, expired := range []bool{false, true} {
		name := "cold cache"
		if expired {
			name = "expired cache"
		}
		t.Run(name, func(t *testing.T) {
			const id, hash = "dev_inflight", "hash-inflight"
			rows := map[string]db.DeviceToken{hash: {ID: id, Name: "phone", Role: RoleFull}}
			s := &pausedCredentialStore{rows: rows, revoked: map[string]bool{}, read: make(chan struct{}), release: make(chan struct{})}
			c := &Credentials{}
			deps := LookupDeps[Principal]{
				Store: s, CacheLimit: 2048, Now: time.Now, HashToken: func(string) string { return hash },
				FromIdentity: func(p Principal) Principal { return p },
			}
			if expired {
				// Prewarm through the real owner with a clock 60s in the past, so
				// the entry is past the 30s TTL. The paused reader is not used.
				warm := &pausedCredentialStore{rows: rows, revoked: map[string]bool{}}
				_, ok, err := c.DeviceCache.Lookup(context.Background(), warm, hash, 2048, func() time.Time {
					return time.Now().Add(-60 * time.Second)
				})
				if err != nil || !ok {
					t.Fatalf("prewarm: ok=%v err=%v", ok, err)
				}
			}
			release := sync.OnceFunc(func() { close(s.release) })
			defer release()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			type result struct {
				p  Principal
				ok bool
			}
			done := make(chan result, 1)
			go func() {
				p, ok := c.Authenticate(ctx, "jd_inflight", deps)
				done <- result{p, ok}
			}()
			select {
			case <-s.read:
			case <-ctx.Done():
				t.Fatal("lookup did not reach the snapshot barrier")
			}
			if ok, err := s.RevokeDeviceToken(ctx, id); err != nil || !ok {
				t.Fatalf("revoke: %v, %v", ok, err)
			}
			c.RevokeCredential(id, RevocationDeps{
				InvalidateSignedDevice: func(string) {
					if !c.DeviceCache.Revoked(id) {
						t.Fatal("credential was not revoked before signed-link cleanup")
					}
				},
				RevokeFederationIdentity: func(string) {},
				PreviewDeviceRevoked:     func(string) {},
				Detach: func(string) (func(), int) {
					return func() {}, 0
				},
				AfterDetach:    func() {},
				CloseLinks:     func(string) int { return 0 },
				PeerUnpair:     func(string) {},
				NotifyManagers: func(string) {},
				RevokePush:     func(string) {},
				Logf:           func(string, ...any) {},
			})
			release()
			select {
			case got := <-done:
				if got.ok || got.p.ID != "" || got.p.Role != "" {
					t.Fatalf("stale lookup authenticated revoked device: %+v", got)
				}
			case <-ctx.Done():
				t.Fatal("lookup did not finish")
			}
			if _, ok := c.Authenticate(ctx, "jd_inflight", deps); ok {
				t.Fatal("subsequent lookup authenticated revoked device")
			}
		})
	}
}

type recordedDevices []db.DeviceToken

func (d recordedDevices) DeviceTokens(context.Context) ([]db.DeviceToken, error) { return d, nil }

// A manager that asks about a credential hears from the stored records: one that was signed out or has expired, and an
// ID with no record (a trusted proxy's assertion has such an ID), do not stand (#53178).
func TestBusCredentialStatusReadsDeviceRecords(t *testing.T) {
	past, future := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	records := recordedDevices{
		{ID: "dev-owner", Role: RoleFull},
		{ID: "dev-expiring", Role: RoleFull, ExpiresAt: &future},
		{ID: "dev-expired", Role: RoleFull, ExpiresAt: &past},
		{ID: "dev-signed-out", Role: RoleFull, RevokedAt: &past},
	}
	for id, want := range map[string]bool{
		"dev-owner": false, "dev-expiring": false, "dev-expired": true, "dev-signed-out": true, "proxy:trusted": true,
	} {
		if revoked, err := (&credentials{}).BusCredentialStatus(t.Context(), records, id); err != nil || revoked != want {
			t.Errorf("%s: revoked %t, %v; want %t", id, revoked, err, want)
		}
	}
}
