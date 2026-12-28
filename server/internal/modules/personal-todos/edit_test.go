package personaltodos

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/modapi"
)

type editCapturePort struct {
	modapi.PersonalTodoPort
	called bool
	got    modapi.PersonalTodoEdit
}

func (p *editCapturePort) Edit(_ context.Context, id modapi.PersonalTodoID, in modapi.PersonalTodoEdit) (modapi.PersonalTodo, error) {
	p.called = true
	p.got = in
	return modapi.PersonalTodo{ID: id, Title: "ok"}, nil
}

func TestEditRejectsNegativeZeroAndMalformedExpectedVersion(t *testing.T) {
	for _, raw := range []string{"-0", " -0 ", "-1", "null", "0.5", "1e2", `"0"`, "true", "9223372036854775808"} {
		t.Run(raw, func(t *testing.T) {
			port := &editCapturePort{}
			_, mux := newScopeProbeHost(t, port)
			body := `{"title":"Changed","expected_version":` + raw + `}`
			req := httptest.NewRequest(http.MethodPatch, modapi.PersonalTodosPath+"/items/t1", bytes.NewBufferString(body))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected_version=%s: got status %d body %s, want 400", raw, rec.Code, rec.Body.String())
			}
			if port.called {
				t.Fatalf("expected_version=%s: Edit was called despite invalid guard", raw)
			}
		})
	}
}

func TestEditParsesValidAndOmittedExpectedVersion(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want *int64
	}{
		{"omitted", `{"title":"Changed"}`, nil},
		{"zero", `{"title":"Changed","expected_version":0}`, new(int64(0))},
		{"padded_zero", `{"title":"Changed","expected_version": 0 }`, new(int64(0))},
		{"positive", `{"title":"Changed","expected_version":42}`, new(int64(42))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port := &editCapturePort{}
			_, mux := newScopeProbeHost(t, port)
			req := httptest.NewRequest(http.MethodPatch, modapi.PersonalTodosPath+"/items/t1", bytes.NewBufferString(tc.body))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("got status %d body %s, want 200", rec.Code, rec.Body.String())
			}
			if !port.called {
				t.Fatal("Edit was not called")
			}
			if (tc.want == nil) != (port.got.ExpectedVersion == nil) {
				t.Fatalf("ExpectedVersion=%v, want %v", port.got.ExpectedVersion, tc.want)
			}
			if tc.want != nil && *port.got.ExpectedVersion != *tc.want {
				t.Fatalf("ExpectedVersion=%d, want %d", *port.got.ExpectedVersion, *tc.want)
			}
		})
	}
}

func TestEditRejectsDuplicateExpectedVersionKeys(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"exact_duplicate", `{"title":"Changed","expected_version":0,"expected_version":1}`},
		{"same_value_duplicate", `{"title":"Changed","expected_version":0,"expected_version":0}`},
		{"case_variant", `{"title":"Changed","expected_version":0,"Expected_Version":1}`},
		{"upper_and_lower", `{"title":"Changed","EXPECTED_VERSION":1,"expected_version":1}`},
		{"escaped_key", `{"title":"Changed","expected_version":0,"\u0065xpected_version":1}`},
		{"duplicate_with_null", `{"title":"Changed","expected_version":0,"expected_version":null}`},
		{"null_then_valid", `{"title":"Changed","expected_version":null,"expected_version":0}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port := &editCapturePort{}
			_, mux := newScopeProbeHost(t, port)
			req := httptest.NewRequest(http.MethodPatch, modapi.PersonalTodosPath+"/items/t1", bytes.NewBufferString(tc.body))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("body=%s: got status %d body %s, want 400", tc.body, rec.Code, rec.Body.String())
			}
			if port.called {
				t.Fatalf("body=%s: Edit was called despite duplicate expected_version", tc.body)
			}
		})
	}
}

func TestEditRejectsOversizedBodyWith413(t *testing.T) {
	port := &editCapturePort{}
	_, mux := newScopeProbeHost(t, port)
	body := append([]byte(`{"notes":"`), bytes.Repeat([]byte("a"), 4<<20)...)
	body = append(body, `"}`...)
	req := httptest.NewRequest(http.MethodPatch, modapi.PersonalTodosPath+"/items/t1", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("got status %d, want 413", rec.Code)
	}
	if port.called {
		t.Fatal("Edit was called on oversized body")
	}
}
