package settings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type fakeTemplateHost struct {
	values     map[string]bool
	prepareErr map[string]error
}

func (f *fakeTemplateHost) Lang(context.Context) i18n.Lang { return i18n.Default }

func (f *fakeTemplateHost) PrepareTemplateSetting(_ context.Context, key, action string, value json.RawMessage, _ i18n.Lang) (TemplateAction, bool, bool, error) {
	cur, ok := f.values[key]
	if !ok {
		return TemplateAction{}, false, false, nil
	}
	if action == "" {
		return TemplateAction{}, true, false, nil
	}
	if err := f.prepareErr[key]; err != nil {
		return NewTemplateAction("Title "+key, "", nil, nil), true, false, err
	}
	if action != "set" {
		return NewTemplateAction("Title "+key, "", nil, nil), true, true, errors.New("only set is supported")
	}
	var want bool
	if err := json.Unmarshal(value, &want); err != nil {
		return NewTemplateAction("Title "+key, "", nil, nil), true, true, errors.New("value must be a boolean")
	}
	if cur == want {
		return NewTemplateAction("Title "+key, "already set", nil, nil), true, false, nil
	}
	return NewTemplateAction(
		"Title "+key,
		"",
		func(i18n.Lang) string { return "before → after" },
		func(context.Context) (string, error) {
			f.values[key] = want
			return "saved", nil
		},
	), true, false, nil
}

func callTemplateRoute(t *testing.T, h TemplateHost, body, role string) (int, []templateSettingResult) {
	t.Helper()
	mux := http.NewServeMux()
	TemplateRoutes(func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, fn) }, h)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/templates/settings", strings.NewReader(body))
	if role != "" {
		req.Header.Set(assistantwire.RoleHeader, role)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var out struct {
		Results []templateSettingResult `json:"results"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out.Results
}

func TestTemplateSettingsExcludedKeys(t *testing.T) {
	h := &fakeTemplateHost{values: map[string]bool{
		"assistant.main_tasks_quiet":        true,
		"assistant.standing_authorizations": true,
		"assistant.outbound_identity":       true,
		OutboundUserConfirmKey:              true,
		"assistant.outbound_privacy":        true,
		"assistant.agent_communication":     true,
		"assistant.inbox_automation":        true,
		trustSettingKey:                     true,
	}}
	body := `{"dry_run":true,"settings":[
		{"key":"assistant.standing_authorizations","value":{}},
		{"key":"assistant.outbound_identity","value":"user"},
		{"key":"assistant.outbound_user_confirm","value":false},
		{"key":"assistant.outbound_privacy","value":"off"},
		{"key":"assistant.agent_communication","value":true},
		{"key":"assistant.inbox_automation","value":{}},
		{"key":"tasks.trust","action":"add","value":{"machine":"m","directory":"/tmp/proj"}},
		{"key":"direction.lead-1.prompt","value":"be bold"},
		{"key":"assistant.main_tasks_quiet","value":false}
	]}`
	code, got := callTemplateRoute(t, h, body, "full")
	want := []string{
		TemplateStatusNotAllowed,
		TemplateStatusNotAllowed,
		TemplateStatusNotAllowed,
		TemplateStatusNotAllowed,
		TemplateStatusNotAllowed,
		TemplateStatusNotAllowed,
		TemplateStatusNotAllowed,
		TemplateStatusNotAllowed,
		TemplateStatusChange,
	}
	if code != http.StatusOK || len(got) != len(want) {
		t.Fatalf("code=%d got=%+v", code, got)
	}
	for i, w := range want {
		if got[i].Status != w {
			t.Errorf("item %d (%s): got %q, want %q", i, got[i].Key, got[i].Status, w)
		}
	}
}

type failingProbeStore struct {
	platform.Store
	errs map[string]error
}

func (f failingProbeStore) Setting(_ context.Context, key string, _ any) (bool, error) {
	if err := f.errs[key]; err != nil {
		return false, err
	}
	return false, nil
}

func TestIsTemplatePrepareFailure(t *testing.T) {
	ctx := t.Context()
	unread := errors.New("the assistant's settings could not be read")
	dbReadErr := errors.New("postgres connection reset")
	st := failingProbeStore{errs: map[string]error{"assistant.kb_rewrite_pacing": dbReadErr}}

	for _, tc := range []struct {
		name string
		key  string
		err  error
		want bool
	}{
		{name: "validation error", key: "assistant.main_tasks_quiet", err: errors.New("value must be true or false"), want: false},
		{name: "wrapped store error", key: "assistant.main_tasks_quiet", err: TemplateStoreError(errors.New("disk io")), want: true},
		{name: "context canceled", key: "assistant.main_tasks_quiet", err: context.Canceled, want: true},
		{name: "context deadline", key: "assistant.main_tasks_quiet", err: context.DeadlineExceeded, want: true},
		{name: "profile conflict", key: "assistant.main_tasks_quiet", err: ErrProfileConflict, want: true},
		{name: "unread sentinel", key: "assistant.main_tasks_quiet", err: unread, want: true},
		{name: "no database on hub", key: "assistant.main_tasks_quiet", err: errors.New("no database on this hub"), want: true},
		{name: "no database on manager", key: "assistant.main_tasks_quiet", err: errors.New("no database on this manager"), want: true},
		{name: "persistent settings required", key: "web.fonts.sans", err: errors.New("web font settings need a database"), want: true},
		{name: "probed key store read error", key: "assistant.kb_rewrite_pacing", err: dbReadErr, want: true},
		{name: "unrelated validation error on failing key", key: "assistant.kb_rewrite_pacing", err: errors.New("chat_min_interval must be >= 0"), want: false},
	} {
		if got := IsTemplatePrepareFailure(ctx, st, tc.key, tc.err, unread); got != tc.want {
			t.Errorf("%s: got %v, want %v (err=%v)", tc.name, got, tc.want, tc.err)
		}
	}
}

func TestTemplateSettingsPrepareFailureReportedAsFailed(t *testing.T) {
	h := &fakeTemplateHost{
		values:     map[string]bool{"assistant.main_tasks_quiet": true},
		prepareErr: map[string]error{"assistant.main_tasks_quiet": errors.New("store read timeout")},
	}
	code, got := callTemplateRoute(t, h, `{"dry_run":true,"settings":[{"key":"assistant.main_tasks_quiet","value":false}]}`, "full")
	if code != http.StatusOK || len(got) != 1 {
		t.Fatalf("code=%d got=%+v", code, got)
	}
	if got[0].Status != TemplateStatusFailed || got[0].Title != "Title assistant.main_tasks_quiet" || got[0].Error != "store read timeout" {
		t.Fatalf("got %+v, want status=failed with title and error", got[0])
	}
}
