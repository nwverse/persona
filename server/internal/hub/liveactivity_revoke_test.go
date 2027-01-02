package hub

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/relayproto"
)

func TestRevokedCredentialEndsOnlyItsLiveActivities(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusGone, http.StatusBadRequest} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newTestHub(t)
				la, t0 := h.live, time.Now()
				state := FleetState{Phase: "needsYou", NeedsYou: 1, Items: []FleetItem{{ID: "computer/session", Title: "Review changes"}}}
				la.SeedSharedStateForTest(state, 3, t0, t0.Add(time.Second), t0.Add(2*time.Second))
				for _, id := range []string{"phone", "tablet", "idle", "unreachable", "other"} {
					credential := "dev_revoked"
					if id == "other" {
						credential = "dev_other"
					}
					d := push.Device{DeviceID: id, Credential: credential, CredentialID: credential, APNSToken: id + "-device", Topic: "app.example",
						RelayURL: "https://relay.example.com", RelayGrant: "grant", PushKey: id + "-key"}
					if id == "unreachable" {
						d.RelayURL = ""
					}
					if err := register(h.push, d); err != nil {
						t.Fatal(err)
					}
					la.update(id, func(v *db.LiveActivity) {
						v.PushToStartToken, v.StartedAt = id+"-start", t0
						if id != "idle" {
							v.ActivityID, v.PushToken = id+"-activity", id+"-update"
						}
					})
					la.SeedDeviceDeliveryForTest(id, []byte("previous state"), t0, 3)
				}
				// Revocation must dismiss a running activity even if its preference has since been disabled.
				if err := setPrefs(h.push, "tablet", push.NotifyPrefs{LiveActivity: false}); err != nil {
					t.Fatal(err)
				}
				other, _ := la.Row("other")
				var mu sync.Mutex
				var requests []relayproto.PushRequest
				release := make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				defer unblock()
				setRelay(h, registrationTransport(func(r *http.Request) (*http.Response, error) {
					var req relayproto.PushRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						return nil, err
					}
					_ = r.Body.Close()
					mu.Lock()
					requests = append(requests, req)
					mu.Unlock()
					<-release
					return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
				}))
				done := make(chan struct{})
				go func() { h.devtok.devices.RevokeCredential("dev_revoked", h.revocationDeps()); close(done) }()
				synctest.Wait()
				select {
				case <-done:
					t.Fatal("revocation forgot push routes before the end attempts completed")
				default:
				}
				mu.Lock()
				got := append([]relayproto.PushRequest(nil), requests...)
				mu.Unlock()
				if len(got) != 2 {
					t.Fatalf("want both running reachable activities dispatched concurrently, got %d", len(got))
				}
				for _, req := range got {
					if req.Type != "liveactivity" || req.Priority != "10" || req.APS["event"] != "end" ||
						(req.Token != "phone-update" && req.Token != "tablet-update") {
						t.Fatalf("unexpected end request: %+v", req)
					}
					if req.APS["dismissal-date"] != float64(time.Now().Unix()) || req.APS["timestamp"] != req.APS["dismissal-date"] {
						t.Fatalf("end does not dismiss immediately: %+v", req.APS)
					}
					body, _ := json.Marshal(req.APS["content-state"])
					var final FleetState
					if err := json.Unmarshal(body, &final); err != nil || !reflect.DeepEqual(final, FleetState{}) {
						t.Fatalf("end retains fleet details: %s (%v)", body, err)
					}
				}
				for _, id := range []string{"phone", "tablet", "idle", "unreachable"} {
					if _, ok := h.push.DeviceByID(id); !ok {
						t.Fatalf("%s forgotten before end attempts completed", id)
					}
					if _, ok := la.Row(id); ok {
						t.Fatalf("%s can still receive fleet updates during revocation", id)
					}
				}
				unblock()
				<-done
				synctest.Wait()
				if got := h.push.List(); len(got) != 1 || got[0].DeviceID != "other" {
					t.Fatalf("revocation did not forget exactly its devices: %+v", got)
				}
				gotLast, gotEpisode, gotEmptyAt, gotDoneSince, gotAnsweredAt := la.SharedState()
				gotSent, gotSentAt, okSent := la.SentState("other")
				gotStarted, okStarted := la.StartedEpisode("other")
				if gotOther, okRow := la.Row("other"); !reflect.DeepEqual(gotLast, state) || gotEpisode != 3 ||
					gotEmptyAt.IsZero() || !gotEmptyAt.Equal(t0) || gotDoneSince.IsZero() || !gotDoneSince.Equal(t0.Add(time.Second)) ||
					gotAnsweredAt.IsZero() || !gotAnsweredAt.Equal(t0.Add(2*time.Second)) || !okRow || gotOther != other ||
					!okSent || string(gotSent) != "previous state" || !gotSentAt.Equal(t0) || !okStarted || gotStarted != 3 ||
					la.RowCount() != 1 || la.SentCount() != 1 || la.SentAtCount() != 1 || la.StartedCount() != 1 {
					t.Fatal("revocation changed shared fleet state or retained revoked device state")
				}
				h.devtok.devices.RevokeCredential("dev_revoked", h.revocationDeps())
				h.devtok.devices.RevokeCredential("", h.revocationDeps())
				synctest.Wait()
				if gotOther, _ := la.Row("other"); len(requests) != 2 || gotOther != other {
					t.Fatal("repeated or empty revocation sent more pushes or changed another activity")
				}
			})
		})
	}
}
