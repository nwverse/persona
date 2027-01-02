package reviewshares

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/publicshare"
	"github.com/nwverse/persona/server/internal/hub/reviewshares/reviewstore"
	"github.com/nwverse/persona/server/internal/shareproof"
)

type boundaryReviewGateway struct {
	admit func(w http.ResponseWriter, r *http.Request, tokenHash string, now time.Time) (string, func(), bool)
	key   []byte
}

func (g boundaryReviewGateway) Admit(w http.ResponseWriter, r *http.Request, tokenHash string, now time.Time) (string, func(), bool) {
	return g.admit(w, r, tokenHash, now)
}
func (g boundaryReviewGateway) InviteKey() []byte               { return g.key }
func (boundaryReviewGateway) CheckPasscode(string, string) bool { return false }
func (boundaryReviewGateway) WakeDigest()                       {}

type boundaryReviewPublicStore struct {
	publicshare.Store
	snap   *reviewstore.ReviewSnapshot
	invite *reviewstore.ReviewSnapshotInvite
}

func (s boundaryReviewPublicStore) ReviewSnapshotByTokenHash(context.Context, string) (*reviewstore.ReviewSnapshot, error) {
	if s.snap == nil {
		return nil, reviewstore.ErrReviewNotFound
	}
	return s.snap, nil
}

func (s boundaryReviewPublicStore) ReviewInviteByID(context.Context, string, string) (*reviewstore.ReviewSnapshotInvite, error) {
	if s.invite == nil {
		return nil, reviewstore.ErrReviewNotFound
	}
	return s.invite, nil
}

func TestReviewSharesOwnerAndPublicPermissionBoundaries(t *testing.T) {
	t.Run("owner routes fail closed when module disabled or caller is not full owner", func(t *testing.T) {
		disabled := true
		callerOK := false
		mux := http.NewServeMux()
		RegisterOwnerRoutes(mux, OwnerDeps{
			Disabled: func() bool { return disabled },
			Caller: func(*http.Request) (string, bool) {
				if !callerOK {
					return "", false
				}
				return "cred-owner", true
			},
			Store: func() Store { return nil },
		})

		req := httptest.NewRequest(http.MethodGet, "/api/v1/review-shares", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("disabled module status=%d, want 404", rec.Code)
		}

		disabled = false
		rec2 := httptest.NewRecorder()
		mux.ServeHTTP(rec2, req)
		if rec2.Code != http.StatusForbidden {
			t.Fatalf("non-full caller status=%d, want 403", rec2.Code)
		}

		callerOK = true
		rec3 := httptest.NewRecorder()
		mux.ServeHTTP(rec3, req)
		if rec3.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil store status=%d, want 503", rec3.Code)
		}
	})

	t.Run("public review API enforces gateway concurrency cap, revocation, expiry and shareproof ack", func(t *testing.T) {
		rawTok, _, _, err := publicshare.NewToken()
		if err != nil {
			t.Fatal(err)
		}
		key := DeriveInviteKey(nil, "test-review-key")
		now := time.Now().UTC()
		past := now.Add(-time.Minute)

		// Disabled module fails closed as 404 without calling gateway Admit.
		var admitCalls atomic.Int32
		gw := boundaryReviewGateway{
			key: key,
			admit: func(w http.ResponseWriter, _ *http.Request, _ string, _ time.Time) (string, func(), bool) {
				admitCalls.Add(1)
				return "iphash", func() {}, true
			},
		}
		var access publicshare.Access
		recDisabled := httptest.NewRecorder()
		ServePublicAPI(true, &access, recDisabled, httptest.NewRequest(http.MethodGet, publicshare.Prefix+rawTok, nil), nil, gw)
		if recDisabled.Code != http.StatusNotFound || admitCalls.Load() != 0 {
			t.Fatalf("disabled public API status=%d admitCalls=%d, want 404 and 0", recDisabled.Code, admitCalls.Load())
		}

		// Rate-limited / concurrency-capped gateway returns 429 with Retry-After.
		gwBusy := boundaryReviewGateway{
			key: key,
			admit: func(http.ResponseWriter, *http.Request, string, time.Time) (string, func(), bool) {
				return "iphash", nil, false
			},
		}
		recBusy := httptest.NewRecorder()
		ServePublicAPI(false, &access, recBusy, httptest.NewRequest(http.MethodGet, publicshare.Prefix+rawTok, nil), nil, gwBusy)
		if recBusy.Code != http.StatusTooManyRequests || recBusy.Header().Get("Retry-After") != "15" {
			t.Fatalf("busy gateway status=%d retry=%q, want 429 Retry-After=15", recBusy.Code, recBusy.Header().Get("Retry-After"))
		}

		// Revoked snapshot returns 410 revoked and releases gateway slot.
		var released atomic.Int32
		gwAck := boundaryReviewGateway{
			key: key,
			admit: func(w http.ResponseWriter, _ *http.Request, _ string, _ time.Time) (string, func(), bool) {
				w.Header().Set(shareproof.Acknowledgement, shareproof.Accepted)
				return "iphash", func() { released.Add(1) }, true
			},
		}
		storeRevoked := boundaryReviewPublicStore{
			snap: &reviewstore.ReviewSnapshot{ID: "snap-1", RevokedAt: &past},
		}
		recRev := httptest.NewRecorder()
		ServePublicAPI(false, &access, recRev, httptest.NewRequest(http.MethodGet, publicshare.Prefix+rawTok, nil), storeRevoked, gwAck)
		if recRev.Code != http.StatusGone || !strings.Contains(recRev.Body.String(), `"revoked"`) || released.Load() != 1 {
			t.Fatalf("revoked snapshot status=%d body=%s released=%d", recRev.Code, recRev.Body.String(), released.Load())
		}

		// Expired snapshot returns 410 expired.
		storeExpired := boundaryReviewPublicStore{
			snap: &reviewstore.ReviewSnapshot{ID: "snap-2", ExpiresAt: &past},
		}
		recExp := httptest.NewRecorder()
		ServePublicAPI(false, &access, recExp, httptest.NewRequest(http.MethodGet, publicshare.Prefix+rawTok, nil), storeExpired, gwAck)
		if recExp.Code != http.StatusGone || !strings.Contains(recExp.Body.String(), `"expired"`) {
			t.Fatalf("expired snapshot status=%d body=%s", recExp.Code, recExp.Body.String())
		}

		// Revoked and expired signed invites fail closed with 403.
		signed := publicshare.SignInvite(key, "snap-3", "inv-1", "Reviewer")
		for _, tc := range []struct {
			name   string
			invite *reviewstore.ReviewSnapshotInvite
			want   string
		}{
			{"revoked invite", &reviewstore.ReviewSnapshotInvite{ID: "inv-1", SnapshotID: "snap-3", ReviewerLabel: "Reviewer", RevokedAt: &past}, "invite_revoked"},
			{"expired invite", &reviewstore.ReviewSnapshotInvite{ID: "inv-1", SnapshotID: "snap-3", ReviewerLabel: "Reviewer", ExpiresAt: &past}, "invite_expired"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st := boundaryReviewPublicStore{
					snap:   &reviewstore.ReviewSnapshot{ID: "snap-3"},
					invite: tc.invite,
				}
				r := httptest.NewRequest(http.MethodGet, publicshare.Prefix+rawTok, nil)
				r.Header.Set("X-Review-Invite", signed)
				rec := httptest.NewRecorder()
				ServePublicAPI(false, &access, rec, r, st, gwAck)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("status=%d body=%s, want 403", rec.Code, rec.Body.String())
				}
				var out map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out["code"] != tc.want {
					t.Fatalf("code=%v, want %q (body=%s)", out["code"], tc.want, rec.Body.String())
				}
			})
		}
	})
}
