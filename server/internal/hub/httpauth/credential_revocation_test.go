package httpauth

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

func TestRevokeCredentialRunsInOrderOutsideDetach(t *testing.T) {
	var steps []string
	c := &credentials{}
	d := RevocationDeps{
		InvalidateSignedDevice: func(id string) {
			if !c.DeviceCache.Revoked(id) {
				t.Fatal("credential cache was not invalidated before signed-link cleanup")
			}
			steps = append(steps, "signed")
		},
		RevokeFederationIdentity: func(string) { steps = append(steps, "federation") },
		PreviewDeviceRevoked:     func(string) { steps = append(steps, "preview") },
		Detach: func(string) (func(), int) {
			steps = append(steps, "detach")
			return func() { steps = append(steps, "close-clients") }, 2
		},
		AfterDetach: func() { steps = append(steps, "after-detach") },
		CloseLinks: func(string) int {
			steps = append(steps, "close-links")
			return 1
		},
		PeerUnpair:     func(string) { steps = append(steps, "peer-unpair") },
		NotifyManagers: func(string) { steps = append(steps, "notify-managers") },
		RevokePush:     func(string) { steps = append(steps, "push") },
		Logf:           func(string, ...any) {},
	}
	c.RevokeCredential("dev-1", d)
	want := []string{"signed", "federation", "preview", "detach", "after-detach", "close-clients", "close-links", "peer-unpair", "notify-managers", "push"}
	if !reflect.DeepEqual(steps, want) {
		t.Fatalf("revocation order = %v, want %v", steps, want)
	}
}

type uncertainLinkStore struct {
	tokens  []db.DeviceToken
	revoked []string
}

func (s *uncertainLinkStore) DeviceTokens(context.Context) ([]db.DeviceToken, error) {
	return s.tokens, nil
}

func (s *uncertainLinkStore) RevokeDeviceToken(_ context.Context, id string) (bool, error) {
	s.revoked = append(s.revoked, id)
	return true, nil
}

func TestRevokeOtherLinkTokensStopsWhenSwitchStateIsUncertain(t *testing.T) {
	for _, tc := range []struct {
		name string
		busy bool
		err  error
	}{
		{name: "under way", busy: true},
		{name: "lookup failed", err: errors.New("switch store unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &uncertainLinkStore{tokens: []db.DeviceToken{
				{ID: "old-link", Kind: "link", MachineID: "machine-1"},
			}}
			d := RevocationDeps{
				Store: store,
				LinkSwitchUnderWay: func(context.Context, string) (bool, error) {
					return tc.busy, tc.err
				},
				Logf: func(string, ...any) {},
			}
			(&credentials{}).RevokeOtherLinkTokens(context.Background(), d, "machine-1", "keep")
			if len(store.revoked) != 0 {
				t.Fatalf("revoked credentials while switch state was uncertain: %v", store.revoked)
			}
		})
	}
}
