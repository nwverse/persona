package httpauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCredentialFailurePrecedenceAndBudget(t *testing.T) {
	for _, tc := range []struct {
		name, authorization, wantLookup string
		unavailable                     bool
	}{
		{"invalid bearer", "Bearer invalid", "invalid", false},
		{"malformed header", "Basic invalid", "", false},
		{"invalid signature", "", "signature", false},
		{"unavailable token store", "Bearer device", "device", true},
		{"unavailable signature store", "", "signature", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookups, charges, retries := 0, 0, 0
			lookup := func(token string) (Principal, bool, error) {
				lookups++
				if token != tc.wantLookup {
					t.Fatalf("unexpected credential source: %q", token)
				}
				if tc.unavailable {
					return Principal{}, false, errors.New("unavailable")
				}
				return Principal{}, false, nil
			}
			a := RequestAuth[Principal]{
				Local: func(*http.Request) bool { return false },
				Budget: FailureBudget{
					Public:    func(*http.Request) bool { return true },
					Forwarded: func(*http.Request) bool { return false },
					SourceKey: func(*http.Request) string { return "source" },
					ProxyKey:  func(*http.Request) string { return "" },
					Device: FailureBook{
						Retry: func(string, time.Time) time.Duration { retries++; return 0 },
						Fail:  func(string, time.Time) int { charges++; return charges },
					},
					Error: func(w http.ResponseWriter, _ *http.Request, status int, code string, n int) {
						if tc.unavailable && (code != CodeTokenStoreUnavailable || n != 0) {
							t.Errorf("code %q count %d", code, n)
						}
						w.WriteHeader(status)
					},
				},
				VerifyURL: func(*http.Request) (Principal, bool, error) { return lookup("signature") },
				Resolve:   func(_ context.Context, token string) (Principal, bool, error) { return lookup(token) },
			}
			r := httptest.NewRequest(http.MethodGet, "/api/v1/machines?sig=bad&token=other", nil)
			if tc.authorization != "" {
				r.Header.Set("Authorization", tc.authorization)
			}
			w := httptest.NewRecorder()
			a.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("request admitted") })).ServeHTTP(w, r)
			want, count := http.StatusUnauthorized, 1
			if tc.unavailable {
				want, count = http.StatusServiceUnavailable, 0
			}
			if w.Code != want || lookups != 1 || charges != count || retries != count {
				t.Errorf("status %d lookups %d charges %d retries %d", w.Code, lookups, charges, retries)
			}
		})
	}
}

func TestSocketFrameAdmission(t *testing.T) {
	disabled := func() bool { return true }
	if Socket(RoleScoped).Accept("client_hello", nil, nil) || Socket(RoleReadOnly).Accept("ping", nil, disabled) {
		t.Fatal("restricted frame recorded as activity")
	}
	for _, role := range []string{RoleAnswer, RoleScoped, RoleReadOnly, RoleExtension} {
		for _, cmd := range []string{"fs_watch", "register_phone", "tool_result"} {
			if Socket(role).Dispatch(cmd) || !Socket(RoleFull).Dispatch(cmd) {
				t.Fatalf("dispatch %s for %s", cmd, role)
			}
		}
	}
	hidden := func(string, string) bool { return false }
	if Socket(RoleScoped).Subscribe("m", "s", hidden, nil) || Socket(RoleReadOnly).Subscribe("m", "s", hidden, nil) || Socket(RoleExtension).Subscribe("m", "s", nil, hidden) {
		t.Fatal("accepted a hidden subscription")
	}
}
