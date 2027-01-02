package lifecycleapi_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func setOwnerDeviceHeaders(r *http.Request) {
	r.Header.Set(assistantwire.RoleHeader, "full")
	r.Header.Set(assistantwire.PersonHeader, "1")
}

func TestOwnPersonFullDeviceGate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		role   string
		person string
		ext    string
		want   bool
	}{
		{name: "owner_full_device", role: "full", person: "1", want: true},
		{name: "missing_headers", want: false},
		{name: "full_without_person_master_token", role: "full", want: false},
		{name: "full_person_zero", role: "full", person: "0", want: false},
		{name: "full_with_extension_header", role: "full", person: "1", ext: "ext-a", want: false},
		{name: "extension_role", role: "extension", person: "1", ext: "ext-a", want: false},
		{name: "readonly_role", role: "readonly", person: "1", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/cancel", nil)
			if tc.role != "" {
				req.Header.Set(assistantwire.RoleHeader, tc.role)
			}
			if tc.person != "" {
				req.Header.Set(assistantwire.PersonHeader, tc.person)
			}
			if tc.ext != "" {
				req.Header.Set(assistantwire.ExtensionHeader, tc.ext)
			}
			if got := lifecycleapi.OwnPersonFullDevice(req); got != tc.want {
				t.Fatalf("OwnPersonFullDevice = %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("rejects_multi_header_smuggling", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			edit func(*http.Request)
		}{
			{
				name: "duplicate_role_header",
				edit: func(r *http.Request) {
					r.Header.Add(assistantwire.RoleHeader, "full")
					r.Header.Add(assistantwire.RoleHeader, "readonly")
					r.Header.Set(assistantwire.PersonHeader, "1")
				},
			},
			{
				name: "duplicate_person_header",
				edit: func(r *http.Request) {
					r.Header.Set(assistantwire.RoleHeader, "full")
					r.Header.Add(assistantwire.PersonHeader, "1")
					r.Header.Add(assistantwire.PersonHeader, "0")
				},
			},
			{
				name: "second_extension_value_non_empty",
				edit: func(r *http.Request) {
					r.Header.Set(assistantwire.RoleHeader, "full")
					r.Header.Add(assistantwire.PersonHeader, "1")
					r.Header.Add(assistantwire.ExtensionHeader, "")
					r.Header.Add(assistantwire.ExtensionHeader, "ext-a")
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", nil)
				tc.edit(req)
				if lifecycleapi.OwnPersonFullDevice(req) {
					t.Fatalf("%s: OwnPersonFullDevice unexpectedly returned true", tc.name)
				}
			})
		}
	})
}
