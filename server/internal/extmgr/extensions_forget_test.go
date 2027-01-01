package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

type failingForgetStore struct {
	*keepStore
	deleteErr, putErr error
}

func (s *failingForgetStore) DeleteConnectorSecret(ctx context.Context, id string) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	return s.keepStore.DeleteConnectorSecret(ctx, id)
}

func (s *failingForgetStore) UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	if s.putErr != nil {
		return nil, s.putErr
	}
	return s.keepStore.UpdateSetting(ctx, key, edit)
}

func forgetFixture(t *testing.T, st *failingForgetStore) (*Manager, *strings.Builder) {
	t.Helper()
	ctx := context.Background()
	if err := st.keepStore.PutConnectorSecret(ctx, "example", "sealed"); err != nil {
		t.Fatal(err)
	}
	cs := connectorSettings{
		Switch:  map[string]bool{"example": true, "other": true},
		Options: map[string]json.RawMessage{"example": json.RawMessage(`{"triage_rules":["keep"]}`), "other": json.RawMessage(`{"display":"keep"}`)},
		Archive: map[string]bool{"example": true, "other": true},
		Inbox:   map[string]bool{"example": true, "other": false},
	}
	if err := st.keepStore.PutSetting(ctx, connectorSettingsKey, cs); err != nil {
		t.Fatal(err)
	}
	h := newTestManager(t)
	h.store = st
	var logs strings.Builder
	logTo(h, &logs)
	return h, &logs
}

func storedSettings(t *testing.T, st *keepStore) connectorSettings {
	t.Helper()
	var cs connectorSettings
	if _, err := st.Setting(context.Background(), connectorSettingsKey, &cs); err != nil {
		t.Fatal(err)
	}
	return cs
}

func TestForgetConnectorDropsSecretAndSettings(t *testing.T) {
	st := &failingForgetStore{keepStore: newKeepStore()}
	h, logs := forgetFixture(t, st)
	h.forgetConnector(context.Background(), "example")
	if _, ok, _ := st.ConnectorSecret(context.Background(), "example"); ok {
		t.Fatal("the removed connector's sign-in is still stored")
	}
	cs := storedSettings(t, st.keepStore)
	if _, ok := cs.Switch["example"]; ok || !cs.Switch["other"] {
		t.Fatalf("switches after forget: %v", cs.Switch)
	}
	if _, ok := cs.Inbox["example"]; ok {
		t.Fatalf("inbox feeds after forget: %v", cs.Inbox)
	}
	if _, ok := cs.Options["example"]; ok {
		t.Fatalf("connector execution options survived forget: %v", cs.Options)
	}
	if _, ok := cs.Archive["example"]; ok {
		t.Fatalf("archive execution settings survived forget: %v", cs.Archive)
	}
	if !cs.Switch["other"] || !cs.Archive["other"] || len(cs.Options) != 1 || cs.Options["other"] == nil {
		t.Fatalf("another connector's settings were damaged: %+v", cs)
	}
	if logs.Len() != 0 {
		t.Fatalf("nothing failed, but the hub logged:\n%s", logs)
	}
}

func TestRemovedMailKeepsOwnConnectorSettings(t *testing.T) {
	h, base := extensionTestHub(t)
	st := &failingForgetStore{keepStore: base.keepStore}
	h.store = st
	cs := storedSettings(t, base.keepStore)
	if err := base.PutConnectorSecret(context.Background(), mailID, "mail-secret"); err != nil {
		t.Fatal(err)
	}
	h.extensions.changed(extension.Change{
		Kind: "removed", ID: mailID,
		Old: &extension.Extension{Record: extension.Record{ID: mailID}, Manifest: &extension.Manifest{}, Full: &extension.Manifest{}},
	})
	got := storedSettings(t, base.keepStore)
	if !reflect.DeepEqual(got, cs) {
		t.Fatalf("Mail's own connector settings changed: before=%+v after=%+v", cs, got)
	}
	if _, ok, err := base.ConnectorSecret(context.Background(), mailID); err != nil || !ok {
		t.Fatalf("Mail sign-in was forgotten by extension removal: ok=%v err=%v", ok, err)
	}
}

func TestForgetConnectorLogsWhatItCouldNotDelete(t *testing.T) {
	st := &failingForgetStore{keepStore: newKeepStore(), deleteErr: errors.New("database down"), putErr: errors.New("timeout")}
	h, logs := forgetFixture(t, st)
	h.forgetConnector(context.Background(), "example")
	got := logs.String()
	for _, want := range []string{"connector example: removed, but its sign-in is still stored: database down",
		"connector example: removed, but its settings are still stored: timeout"} {
		if !strings.Contains(got, want) {
			t.Errorf("log lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "sealed") {
		t.Errorf("the log carries the sealed secret:\n%s", got)
	}
}

func TestForgetConnectorClearsSettingsWhenTheSecretStays(t *testing.T) {
	st := &failingForgetStore{keepStore: newKeepStore(), deleteErr: errors.New("database down")}
	h, _ := forgetFixture(t, st)
	h.forgetConnector(context.Background(), "example")
	if _, ok := storedSettings(t, st.keepStore).Switch["example"]; ok {
		t.Fatal("a failed secret delete kept the connector's settings too")
	}
}
