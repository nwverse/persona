package push

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apns"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func requireNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func requireEqual[T comparable](t *testing.T, got, want T, what string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

func gradingNotification(level, key, title string) assistantwire.Notification {
	return assistantwire.Notification{
		ID: "ntf_" + randomHex(8), Kind: assistantwire.NotifyPush, Subtitle: "Persona",
		Title: title, Body: "body of " + title, Level: level, RelatedKey: key,
	}
}

func (s *gradingStore) SetDevicePrefs(context.Context, string, string, json.RawMessage) error {
	return nil
}

func (s *gradingStore) DeleteDeviceIfCurrent(context.Context, db.Device) (bool, error) {
	return true, nil
}

func (s *gradingStore) UpsertDevice(context.Context, db.Device) error { return nil }

func (s *gradingStore) Devices(context.Context) ([]db.Device, error) { return nil, nil }

func (s *gradingStore) ReconcilePushDevices(context.Context, time.Time, time.Duration) (ret []db.PushDeviceRetirement, err error) {
	return nil, nil
}

// sentTable is a copy of the delivered-push rows.
func (s *gradingStore) sentTable() []db.PushSent {
	s.sentMu.Lock()
	defer s.sentMu.Unlock()
	return slices.Clone(s.sentRows)
}

func (s *gradingStore) AdoptPushSentSetting(_ context.Context, key string, after time.Time, keep int) (int, bool, error) {
	s.mu.Lock()
	raw, ok := s.vals[key] // left where it is, like the database's row
	s.mu.Unlock()
	var entries []db.PushSent
	if ok {
		if err := json.Unmarshal(raw, &entries); err != nil {
			return 0, false, err
		}
	}
	s.sentMu.Lock()
	defer s.sentMu.Unlock()
	missing, behind := db.MergePushSentSetting(entries, s.sentRows, after, keep)
	return s.addRowsLocked(missing), behind, nil
}

func (s *gradingStore) PrunePushSent(_ context.Context, before time.Time, keep int) (int64, error) {
	s.sentMu.Lock()
	defer s.sentMu.Unlock()
	first := max(len(s.sentRows)-keep, 0)
	kept := []db.PushSent{}
	for i, e := range s.sentRows {
		if i >= first && e.At.After(before) {
			kept = append(kept, e)
		}
	}
	gone := len(s.sentRows) - len(kept)
	s.sentRows = kept
	return int64(gone), nil
}

func (s *gradingStore) PushSentAfter(_ context.Context, after time.Time, limit int) ([]db.PushSent, error) {
	s.sentMu.Lock()
	defer s.sentMu.Unlock()
	out := []db.PushSent{}
	for i := len(s.sentRows) - 1; i >= 0 && len(out) < limit; i-- {
		if s.sentRows[i].At.After(after) {
			out = append(out, s.sentRows[i])
		}
	}
	slices.Reverse(out)
	return out, nil
}

func (s *gradingStore) UpdatePushSentOutcome(_ context.Context, out db.PushSentOutcome) error {
	if out.PushID == "" {
		return errors.New("push sent outcome has no push id")
	}
	s.sentMu.Lock()
	defer s.sentMu.Unlock()
	for i := range s.sentRows {
		if s.sentRows[i].ID == out.PushID {
			s.sentRows[i].Outcome = out.Outcome
			s.sentRows[i].AcceptedCount = out.AcceptedCount
			s.sentRows[i].RefusedCount = out.RefusedCount
			s.sentRows[i].UnknownCount = out.UnknownCount
			s.sentRows[i].LastErrorSummary = out.LastErrorSummary
			break
		}
	}
	return nil
}

// addRowsLocked appends the entries whose ID is not there yet, as the table's UNIQUE push_id with ON CONFLICT DO
// NOTHING does, and returns how many it added. sentMu is held.
func (s *gradingStore) addRowsLocked(entries []db.PushSent) int {
	have := map[string]bool{}
	for _, e := range s.sentRows {
		have[e.ID] = true
	}
	added := 0
	for _, e := range entries {
		if e.ID == "" {
			panic("push sent entry without an id")
		}
		if !have[e.ID] {
			have[e.ID] = true
			s.sentRows = append(s.sentRows, e)
			added++
		}
	}
	return added
}

func (s *gradingStore) AddPushSent(_ context.Context, entries []db.PushSent) error {
	b, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	s.sentMu.Lock()
	defer s.sentMu.Unlock()
	s.addRowsLocked(entries)
	s.sentAdds++
	s.sentAddBytes += len(b)
	if s.landThenFail > 0 {
		s.landThenFail--
		return errors.New("timeout after commit")
	}
	return nil
}

func newGradingStore() *gradingStore {
	return &gradingStore{settingsStore: settingsStore{vals: map[string][]byte{}}}
}

// gradingStore is the in-memory settings store plus the device-table methods newPusher and setPrefs touch, and the
// delivered-push table (pushSentStore) kept as a slice with the same rules as internal/db/push_sent.go.
type gradingStore struct {
	settingsStore
	sentMu   sync.Mutex
	sentRows []db.PushSent
	// sentAdds counts AddPushSent calls and sentAddBytes the JSON size of the rows they carried: what one push writes.
	sentAdds     int
	sentAddBytes int
	// landThenFail makes that many AddPushSent calls keep their rows and still return an error, as a write the
	// database committed reports a timeout or a dropped connection.
	landThenFail int
}

func pushAskCard(labels ...string) proto.Interaction {
	q := proto.Question{Question: "Which library?", MultiSelect: true}
	for _, label := range labels {
		q.Options = append(q.Options, proto.QuestionOption{Label: label})
	}
	return proto.Interaction{ID: "ix_ask", MachineID: "m1", SessionID: "s1", Kind: proto.IxQuestion, Questions: []proto.Question{q}}
}

// setAttention makes the pusher read mode, in force for d from the pusher's clock (focus: immersive's matter).
func setAttention(h *desk, mode string, d time.Duration, focus *assistantwire.AttentionFocus) {
	a := &assistantwire.Attention{Mode: mode, Until: h.push.now().Add(d), SetBy: assistantwire.AttentionByUser, Focus: focus}
	var mu sync.Mutex
	h.push.attention = func() *assistantwire.Attention { mu.Lock(); defer mu.Unlock(); return a }
}

// todoDecision is the assistant's decision push of to-do id, round asked, keyed by the to-do and reason.
func todoDecision(id string, asked time.Time, reason string) assistantwire.Notification {
	return assistantwire.Notification{ID: "ntf_" + randomHex(8), Kind: assistantwire.NotifyDecide, Subtitle: "Persona",
		Title: "结论：修登录崩溃", Body: "🤔 要你拍板：先灰度还是直接全量", Level: assistantwire.LevelP0,
		RelatedKey: assistantwire.TodoPushKey(id, reason),
		Todo:       &assistantwire.NotifyTodo{ID: id, AskedAt: asked, Recommend: "先灰度 10%"}}
}

func directHub(t *testing.T, f http.Handler) *desk {
	h := newDesk(t)
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	h.push.direct = apns.NewWithKey(apnsConfig{KeyID: "K", TeamID: "T", Topic: "app.example"}, key)
	h.push.direct.Base = srv.URL
	h.push.retryWaits = []time.Duration{time.Millisecond, time.Millisecond}
	h.push.register(Device{DeviceID: "phone", Name: "phone", APNSToken: "devtok", Topic: "app.example"})
	return h
}

func card(id string) proto.Interaction {
	return proto.Interaction{ID: id, Kind: proto.IxPermission, MachineID: "m1", SessionID: "s1", Summary: "ls"}
}

// okRelay answers every push the way the relay does when APNs took it.
var okRelay = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}` + "\n"))
})

// redirect points client's transport at a test server: a clone of the transport the client really uses (the default
// one when it names none), so every connection setting under test is kept, with dial replaced and the test
// certificate trusted.
func redirect(client *http.Client, dial func(context.Context, string, string) (net.Conn, error), roots *x509.CertPool) *http.Transport {
	base, _ := client.Transport.(*http.Transport)
	if base == nil {
		base = http.DefaultTransport.(*http.Transport)
	}
	tr := base.Clone()
	tr.Proxy = nil
	tr.DialContext = dial
	tr.TLSClientConfig = &tls.Config{RootCAs: roots}
	client.Transport = tr
	return tr
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

// testCert is httptest's certificate (valid for *.example.com) and the pool that trusts it.
func testCert(t testing.TB) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	ts := httptest.NewTLSServer(http.NotFoundHandler())
	defer ts.Close()
	return ts.TLS.Certificates[0], ts.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
}

func (s *deviceRows) DeleteDeviceIfCurrent(_ context.Context, expected db.Device) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.rows[expected.DeviceID]
	if !ok || current.APNSToken != expected.APNSToken || current.RelayURL != expected.RelayURL {
		return false, nil
	}
	delete(s.rows, expected.DeviceID)
	s.deletes++
	return true, nil
}

func waitUntil(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	eventually(t, 3*time.Second, desc, cond)
}

func (s *deviceRows) ReconcilePushDevices(context.Context, time.Time, time.Duration) ([]db.PushDeviceRetirement, error) {
	return nil, nil
}

func (s *deviceRows) Devices(context.Context) ([]db.Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var rows []db.Device
	for _, d := range s.rows {
		rows = append(rows, d)
	}
	return rows, nil
}

func (s *deviceRows) PutSetting(context.Context, string, any) error { return nil }

func (s *deviceRows) Setting(context.Context, string, any) (bool, error) { return false, nil }

func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.done:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

// pipeListener is an in-memory listener: synctest needs connections whose blocked reads it can see (net.Pipe), which
// loopback sockets are not.
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (s *settingsStore) PrunePushGradingLayer(_ context.Context, key, manager string, keepSources []string) (bool, error) {
	if manager == "" {
		return false, errors.New("push grading layer prune requires a manager")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.vals[key]
	if !ok {
		return false, nil
	}
	var current map[string]any
	if err := json.Unmarshal(raw, &current); err != nil {
		return false, err
	}
	if current["manager"] != manager {
		return false, nil
	}
	src, _ := current["source"].(string)
	for _, keep := range keepSources {
		if src == keep {
			return false, nil
		}
	}
	delete(s.vals, key)
	return true, nil
}

func (s *settingsStore) ClearPushGradingLayer(_ context.Context, key, manager, source string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.vals[key]
	if !ok {
		return false, nil
	}
	var current map[string]any
	if err := json.Unmarshal(raw, &current); err != nil {
		return false, err
	}
	if manager != "" && current["manager"] != manager {
		return false, nil
	}
	if source != "" && current["source"] != source {
		return false, nil
	}
	delete(s.vals, key)
	return true, nil
}

func (s *settingsStore) DeletePushGradingLayer(_ context.Context, _, key, _, manager, source string, revision int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.vals[key]
	if !ok {
		return false, nil
	}
	var current map[string]any
	if err := json.Unmarshal(raw, &current); err != nil {
		return false, err
	}
	if current["manager"] != manager || current["source"] != source || revision > 0 && int64(current["revision"].(float64)) != revision {
		return false, nil
	}
	delete(s.vals, key)
	return true, nil
}

func (s *settingsStore) PutPushGradingLayer(_ context.Context, _, key, _, manager, source string, value any, out any) (bool, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var current map[string]any
	if existing, ok := s.vals[key]; ok {
		if err := json.Unmarshal(existing, &current); err != nil {
			return false, err
		}
		if current["manager"] != manager || current["source"] != source {
			return false, nil
		}
	}
	revision := 1
	if current != nil {
		revision = int(current["revision"].(float64)) + 1
	}
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		return false, err
	}
	object["revision"] = revision
	raw, err = json.Marshal(object)
	if err != nil {
		return false, err
	}
	s.vals[key] = raw
	s.puts++
	if out != nil {
		return true, json.Unmarshal(raw, out)
	}
	return true, nil
}

func (s *settingsStore) SetPushGradingSwitch(_ context.Context, baseKey, mirrorKey string, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	obj := map[string]any{"version": 1}
	if raw, ok := s.vals[baseKey]; ok {
		if err := json.Unmarshal(raw, &obj); err != nil {
			return err
		}
	}
	obj["enabled"] = enabled
	s.vals[baseKey], _ = json.Marshal(obj)
	s.vals[mirrorKey], _ = json.Marshal(enabled)
	s.puts++
	return nil
}

func (s *settingsStore) PutPushGradingBase(_ context.Context, baseKey, _, mirrorKey string, value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	base := value.(pushGradingConfig)
	if base.Enabled.Set && !base.Enabled.Null {
		s.vals[mirrorKey], _ = json.Marshal(base.Enabled.Value)
	} else if raw, ok := s.vals[baseKey]; ok {
		var old pushGradingConfig
		if err := json.Unmarshal(raw, &old); err != nil {
			return err
		}
		if old.Enabled.Set && !old.Enabled.Null {
			base.Enabled = old.Enabled
		}
	}
	s.puts++
	var err error
	s.vals[baseKey], err = json.Marshal(base)
	return err
}

func (s *settingsStore) Settings(_ context.Context, keys []string) (map[string]json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]json.RawMessage{}
	for _, key := range keys {
		if raw, ok := s.vals[key]; ok {
			out[key] = append(json.RawMessage(nil), raw...)
		}
	}
	return out, nil
}

func eventually(t *testing.T, within time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline, tick := time.After(within), time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !ok() {
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("not within %s: %s", within, what)
		}
	}
}

// fakeAPNs records what the hub sends.
type fakeAPNs struct {
	mu   sync.Mutex
	got  []apnsCall
	gone map[string]bool // tokens answered with 410
}

type apnsCall struct {
	Token, Topic, Type, Priority, Event string
	State                               assistantwire.FleetState
	Body                                []byte
	Collapse                            string // apns-collapse-id
}

func (f *fakeAPNs) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Only pushes count: a node on the test machine probing local ports sends GET / here too (docs/lessons/testing.md).
	if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/3/device/") {
		http.NotFound(w, r)
		return
	}
	b, _ := io.ReadAll(r.Body)
	var body struct {
		APS struct {
			Event string                   `json:"event"`
			State assistantwire.FleetState `json:"content-state"`
		} `json:"aps"`
	}
	_ = json.Unmarshal(b, &body)
	token := strings.TrimPrefix(r.URL.Path, "/3/device/")
	f.mu.Lock()
	f.got = append(f.got, apnsCall{token, r.Header.Get("apns-topic"), r.Header.Get("apns-push-type"), r.Header.Get("apns-priority"), body.APS.Event, body.APS.State, b, r.Header.Get("apns-collapse-id")})
	gone := f.gone[token]
	f.mu.Unlock()
	if gone {
		w.WriteHeader(410)
		_, _ = w.Write([]byte(`{"reason":"Unregistered"}`))
	}
}

func (f *fakeAPNs) calls(t *testing.T, n int) []apnsCall {
	t.Helper()
	var got []apnsCall
	eventually(t, 2*time.Second, fmt.Sprintf("%d APNs calls", n), func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		got = slices.Clone(f.got)
		return len(got) >= n
	})
	return got
}

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }

func (pipeAddr) String() string { return "peer" }

// settingsStore keeps settings in memory and returns empty task lists for snapshots.
type settingsStore struct {
	Store
	mu   sync.Mutex
	vals map[string][]byte
	puts int
}

func (s *settingsStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.vals[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(b, out)
}

func (s *settingsStore) PutSetting(ctx context.Context, key string, v any) error {
	return s.PutSettings(ctx, map[string]any{key: v})
}

func (s *settingsStore) PutSettings(_ context.Context, values map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, value := range values {
		s.vals[key], _ = json.Marshal(value)
	}
	s.puts++
	return nil
}
