package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/push"
)

type failingPrefsStore struct {
	push.Store
	down bool
}

func (s *failingPrefsStore) SetDevicePrefs(context.Context, string, string, json.RawMessage) error {
	if s.down {
		return errors.New("storage unavailable")
	}
	return nil
}

func TestDevicePrefsStorageFailure(t *testing.T) {
	h := newTestHub(t)
	store := &failingPrefsStore{Store: newGradingStore()}
	testPush(h, withStore(store))
	if err := setPrefs(h.push, "device", push.DecodePrefs(nil)); err != nil {
		t.Fatal(err)
	}
	store.down = true
	srv := httptest.NewServer(h.routes())
	defer srv.Close()
	r, err := http.NewRequest(http.MethodPut, srv.URL+"/api/v1/devices/device/prefs", strings.NewReader(`{"input":false,"done":"off"}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError || !reflect.DeepEqual(h.push.Prefs("device"), push.DecodePrefs(nil)) {
		t.Fatalf("failed write = %d, prefs = %+v", resp.StatusCode, h.push.Prefs("device"))
	}
}
