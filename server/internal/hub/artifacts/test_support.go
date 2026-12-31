package artifacts

import (
	"context"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretkey"
)

const (
	testRoleScoped   = "scoped"
	testRoleAnswer   = "answer"
	testRoleReadOnly = "readonly"
	testRoleLink     = "link"
	roleLink         = testRoleLink
	roleAnswer       = testRoleAnswer
	roleScoped       = testRoleScoped
	roleReadOnly     = testRoleReadOnly
)

type Config = testConfig

type Store any

type testConfig struct {
	dir       string
	Token     string
	PublicURL string
	Artifacts *ArtifactsConfig
	Security  struct {
		AllowReadOnlySessions bool
	}
}

type testPublicState struct {
	mu   sync.RWMutex
	id   string
	port int
}

type testDR struct {
	mu          sync.Mutex
	quarantined bool
}

func (d *testDR) Quarantined() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.quarantined
}

func (d *testDR) EnterSelfFence(_ context.Context, _ any, _, _ int64, _, _ string, _ any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.quarantined = true
}

type testQuiesce struct {
	mu       sync.Mutex
	paused   bool
	inflight int
}

func (q *testQuiesce) pause(context.Context) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.paused = true
	return nil
}

func (q *testQuiesce) resume() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.paused = false
}

func (q *testQuiesce) begin() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.paused {
		return false
	}
	q.inflight++
	return true
}

func (q *testQuiesce) end() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.inflight > 0 {
		q.inflight--
	}
}

type testPrincipal struct {
	ID               string
	Role             string
	RegisteredDevice bool
	PairHash         string
	Extension        string
	Machine          string
}

type testPrincipalKey struct{}

type testCardStore struct {
	mu    sync.Mutex
	cards map[string]proto.Interaction
}

type testMesh struct{}

func (testMesh) IsMember() bool                               { return false }
func (testMesh) IsCenter() bool                               { return false }
func (testMesh) CenterID() string                             { return "" }
func (testMesh) RecordOf(string) *federation.Record           { return nil }
func (testMesh) RecordsForCenter(string) []*federation.Record { return nil }
func (testMesh) MeshCall(context.Context, string, string, any, any) error {
	return nil
}
func (testMesh) RegisterMeshHandler(string, federation.MeshHandler, time.Duration) {}

type Hub struct {
	*Service
	cfg     *testConfig
	store   any
	logger  *log.Logger
	public  testPublicState
	admin   struct{ dr *testDR }
	quiesce testQuiesce
	cards   testCardStore
}

type AdminConfig struct{ Access string }

const accessAny = "any"

func setAdmin(*Hub, AdminConfig) {}

func randomToken() string { return "tok_" + randomHex(24) }

func newTestHub(t *testing.T) *Hub { return newHub() }

func newHub() *Hub {
	h := &Hub{
		cfg:    &testConfig{},
		logger: log.New(os.Stderr, "", 0),
	}
	h.admin.dr = &testDR{}
	h.cards.cards = map[string]proto.Interaction{}
	h.Service = New(h)
	return h
}

func (h *Hub) ConfigView() *ConfigView {
	c := h.cfg
	return &ConfigView{
		Artifacts: c.Artifacts,
		Dir:       c.dir,
		PublicURL: c.PublicURL,
		Security:  SecurityConfigView{PrivateNetworkOnly: false},
	}
}

func (h *Hub) SettingsStore() SettingsStore {
	s, _ := h.store.(SettingsStore)
	return s
}
func (h *Hub) HubID() string {
	h.public.mu.Lock()
	defer h.public.mu.Unlock()
	if h.public.id == "" {
		h.public.id = randomHex(12)
	}
	return h.public.id
}
func (h *Hub) Mesh() Mesh { return testMesh{} }
func (h *Hub) RequestLang(r *http.Request) i18n.Lang {
	return i18n.FromRequest(r).Or(i18n.En)
}
func (h *Hub) Principal(r *http.Request) PrincipalView {
	p, ok := r.Context().Value(testPrincipalKey{}).(testPrincipal)
	return PrincipalView{
		OK: ok, Registered: p.RegisteredDevice, ID: p.ID, Role: p.Role,
		PairHash: p.PairHash, Extension: p.Extension, Machine: p.Machine,
	}
}
func (h *Hub) ForwardedLocal(*http.Request) bool      { return false }
func (h *Hub) IsForwarded(*http.Request) bool         { return false }
func (h *Hub) StripPeerHeaders(*http.Request)         {}
func (h *Hub) MemberRefuses(http.ResponseWriter) bool { return false }
func (h *Hub) AdminSession(http.ResponseWriter, *http.Request) (*db.AdminSession, bool) {
	return nil, false
}
func (h *Hub) MemberForward(next http.Handler) http.Handler { return next }
func (h *Hub) Logf(format string, args ...any) {
	if h.logger != nil {
		h.logger.Printf(format, args...)
	}
}
func (h *Hub) DB() (*db.DB, bool) {
	s, ok := h.store.(*db.DB)
	return s, ok && s != nil
}
func (h *Hub) MaintenanceStore() (MaintenanceStore, bool) {
	s, ok := h.store.(MaintenanceStore)
	return s, ok && s != nil
}
func (h *Hub) SecretKey() ([]byte, error) {
	return secretkey.New(filepath.Join(h.cfg.dir, "secret.key")).Key()
}
func (h *Hub) OwnerLabels(context.Context) map[string]string { return map[string]string{} }
func (h *Hub) MachineDisplay(machineID, sessionID, machineName, sessionTitle string) (string, string) {
	return machineName, sessionTitle
}
func (h *Hub) DRQuarantined() bool                 { return h.admin.dr.Quarantined() }
func (h *Hub) QuiesceBegin() bool                  { return h.quiesce.begin() }
func (h *Hub) QuiesceEnd()                         { h.quiesce.end() }
func (h *Hub) NotifyBus(string, string, any) error { return nil }
func (h *Hub) ManagerConnected(string) bool        { return false }
func (h *Hub) PublishConfirmation(managerID string, ix proto.Interaction) (proto.Interaction, bool) {
	h.cards.mu.Lock()
	defer h.cards.mu.Unlock()
	if existing, ok := h.cards.cards[ix.ID]; ok && existing.Manager != "" && existing.Manager != managerID {
		return proto.Interaction{}, false
	}
	ix.Manager = managerID
	h.cards.cards[ix.ID] = ix
	return ix, true
}
func (h *Hub) EndConfirmation(managerID, interactionID string, _ time.Time) (proto.Interaction, bool) {
	h.cards.mu.Lock()
	defer h.cards.mu.Unlock()
	ix, ok := h.cards.cards[interactionID]
	if !ok || ix.Manager != managerID {
		return proto.Interaction{}, false
	}
	delete(h.cards.cards, interactionID)
	return ix, true
}
func (h *Hub) FindPendingInteraction(interactionID string) bool {
	h.cards.mu.Lock()
	defer h.cards.mu.Unlock()
	_, ok := h.cards.cards[interactionID]
	return ok
}
func (h *Hub) BroadcastEvent(any)                                                                  {}
func (h *Hub) BroadcastResolvedInteraction(proto.Interaction, proto.InteractionResolvedEvent)      {}
func (h *Hub) WithdrawInteractionPush(string, time.Time)                                           {}
func (h *Hub) PushCredentialAlert(string, string, bool, string, LocalizedPayload, map[string]bool) {}
func (h *Hub) NotifyCredentials(string, LocalizedPayload, map[string]bool)                         {}

type busConn struct{ ident db.BusIdentity }

func (c *busConn) IsManager() bool   { return c != nil && c.ident.Role == bus.RoleManager }
func (c *busConn) ManagerID() string { return c.ident.ID }

func setupTestDB(t *testing.T) *db.DB {
	t.Helper()
	dsn := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := db.Open(ctx, dsn, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if err := store.TruncateForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	return store
}

func newBusHub(t *testing.T) (*Hub, *httptest.Server, *db.DB) {
	t.Helper()
	dsn := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := db.Open(ctx, dsn, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	h := newHub()
	h.store = store
	srv := httptest.NewServer(h.routes())
	t.Cleanup(srv.Close)
	return h, srv, store
}

func (h *Hub) routes() http.Handler {
	api := http.NewServeMux()
	h.RegisterOwnerRoutes(api)
	h.RegisterStateRoutes(api)
	center := h.CenterArtifacts(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		artifactNotFound(w, r)
	}))
	root := http.NewServeMux()
	root.Handle("/api/", h.testAuth(api))
	root.Handle("/", center)
	return h.Dispatcher(root)
}

func (h *Hub) testAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := bearerToken(r)
		if tok == "" {
			writeAuthError(w, http.StatusUnauthorized, "invalid_token")
			return
		}
		if tok == h.cfg.Token {
			if !isLoopbackRemote(r.RemoteAddr) {
				writeAuthError(w, http.StatusForbidden, "master_token_local_only")
				return
			}
			ctx := context.WithValue(r.Context(), testPrincipalKey{}, testPrincipal{Role: roleFull})
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		if len(tok) >= 3 && tok[:3] == "jp_" {
			ctx := context.WithValue(r.Context(), testPrincipalKey{}, testPrincipal{
				ID: "pair_" + hashToken(tok), Role: roleFull, PairHash: hashToken(tok),
			})
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		if len(tok) < 3 || tok[:3] != "jd_" {
			writeAuthError(w, http.StatusUnauthorized, "invalid_token")
			return
		}
		database, ok := h.DB()
		if !ok || database == nil {
			writeAuthError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		row, err := database.DeviceTokenByHash(r.Context(), hashToken(tok))
		if err != nil {
			writeAuthError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		if row == nil {
			writeAuthError(w, http.StatusUnauthorized, "invalid_token")
			return
		}
		switch row.Role {
		case testRoleAnswer, testRoleLink:
			writeAuthError(w, http.StatusForbidden, "forbidden")
			return
		case testRoleScoped:
			writeAuthError(w, http.StatusForbidden, "permission_denied")
			return
		case testRoleReadOnly:
			if !h.cfg.Security.AllowReadOnlySessions {
				writeAuthError(w, http.StatusForbidden, "readonly_sessions_disabled")
				return
			}
		}
		extension := ""
		if row.Kind == "extension" {
			extension = row.Kind
		}
		ctx := context.WithValue(r.Context(), testPrincipalKey{}, testPrincipal{
			ID: row.ID, Role: row.Role, RegisteredDevice: true,
			Extension: extension, Machine: row.MachineID,
		})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func bearerToken(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if len(auth) > 7 && auth[:7] == "Bearer " && len(r.Header.Values("Authorization")) == 1 && !r.URL.Query().Has("token") {
		return auth[7:]
	}
	return ""
}

func isLoopbackRemote(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	return host == "127.0.0.1" || host == "::1" || host == "localhost"
}

func writeAuthError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"code":"` + code + `"}`))
}

func assertNoHubTopologyLeak(t *testing.T, label, text string) {
	t.Helper()
	low := strings.ToLower(text)
	for _, forbidden := range []string{"primary hub", "center hub", "member hub", "entry hub", "member_hub", "center_unreachable", "hub_unreachable", "syntheticprimary", "syntheticentry", "other hub"} {
		if strings.Contains(low, forbidden) {
			t.Fatalf("%s leaked hub topology %q in %q", label, forbidden, text)
		}
	}
}
