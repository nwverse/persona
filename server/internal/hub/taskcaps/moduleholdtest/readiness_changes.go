package moduleholdtest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
)

// ReadinessTransition binds deterministic waiters to the real hub admission and lifecycle paths.
type ReadinessTransition[P any] struct {
	Admission httpauth.ClientAdmission[P]
	Principal P
	Change    func() error
	Cleanup   func()
}

// CheckReadinessTransitions verifies owner invalidation and real probation confirmation.
// Promotion persistence is held so a later ownersChanged cannot mask a missing promotion wake.
func CheckReadinessTransitions[P any](t *testing.T, build func(*testing.T, bool, func(context.Context, string, *db.BusIdentity) error) ReadinessTransition[P]) {
	t.Helper()
	t.Setenv(assistantwire.EnvHotHandover, "1")
	for _, promotion := range []bool{false, true} {
		name := "ownersChanged"
		if promotion {
			name = "probation promotion before persistence"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				persisting, release := make(chan struct{}), make(chan struct{})
				releaseNow := sync.OnceFunc(func() { close(release) })
				defer releaseNow()
				h := build(t, promotion, func(context.Context, string, *db.BusIdentity) error {
					close(persisting)
					<-release
					return nil
				})
				defer h.Cleanup()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				response := httptest.NewRecorder()
				request := httptest.NewRequest(http.MethodGet, "/api/v1/ws", nil).WithContext(ctx)
				request.Header.Set("X-Persona-Client-Protocol", strconv.Itoa(max(1, proto.MinClientProtocol)))
				request.Header.Set("X-Persona-Min-Hub-Protocol", strconv.Itoa(proto.Protocol))
				request.Header.Set("X-Persona-App-Build", strconv.Itoa(max(1, proto.MinAppBuild)))
				admitted := make(chan bool, 1)
				go func() { admitted <- h.Admission.Admit(response, request, h.Principal) != nil }()
				synctest.Wait()
				if len(admitted) != 0 {
					t.Fatal("handshake did not wait for the absent default manager")
				}
				changed := make(chan error, 1)
				started := time.Now()
				go func() { changed <- h.Change() }()
				synctest.Wait()
				if promotion {
					select {
					case <-persisting:
					default:
						t.Fatal("confirmation did not reach the held post-promotion persistence")
					}
				} else if err := <-changed; err != nil {
					t.Fatal(err)
				}
				select {
				case ok := <-admitted:
					if !ok || response.Code != http.StatusOK || time.Since(started) != 0 {
						t.Fatalf("admitted=%v status=%d elapsed=%v, want immediate admission", ok, response.Code, time.Since(started))
					}
				default:
					t.Fatal("ready transition left a legitimate handshake asleep until its timeout")
				}
				if promotion {
					releaseNow()
					if err := <-changed; err != nil {
						t.Fatal(err)
					}
				}
			})
		})
	}
}

// AcceptReport preserves the existing root fixture's serialization and assertions.
func AcceptReport(t *testing.T, report extwire.Report, accept func(json.RawMessage)) {
	t.Helper()
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	accept(raw)
}

// NodeFeatures checks the same advertised features after a node configuration round trip.
func NodeFeatures(t *testing.T, raw json.RawMessage, want []string) []string {
	t.Helper()
	var features []string
	if err := json.Unmarshal(raw, &features); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(features, want) {
		t.Fatalf("node features %v differ from the hello's %v", features, want)
	}
	return features
}

// CheckNodeModuleFeatures retains the node/provider scenario outside the controlled root.
func CheckNodeModuleFeatures[C any](t *testing.T, hello func(...string) C, report func(C, bool), configured func() json.RawMessage, features func() []string) {
	t.Helper()
	c := hello("modules", "module.volc")
	report(c, true)
	WantFeatures(t, "provider on", NodeFeatures(t, configured(), features()), []string{"modules", "module.volc"}, nil)
	report(c, false)
	WantFeatures(t, "provider off", NodeFeatures(t, configured(), features()), []string{"modules"}, []string{"module.volc"})
}
