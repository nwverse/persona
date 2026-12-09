package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// A browser signed in with a pairing code opens Published pages on a single-owner hub and is enrolled as the owner's
// device on that first request, with the first share's checks and audit (#27892). Hubs with no owner or two or more
// owners, and credentials that are not an interactive owner device, keep their behaviour.
func TestArtifactsOwnerEndpointsEnrollTheOwnersBrowserOnASingleOwnerHub(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.dir = t.TempDir()
	h.cfg.Token = "fixture-master-token"
	h.cfg.PublicURL = "https://app.example.com"
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	h.public.mu.Lock()
	h.public.id = randomToken()
	h.public.mu.Unlock()
	issuer := h.hubID()

	device := func(tok db.DeviceToken) (raw, id string) {
		t.Helper()
		raw = "jd_" + randomToken()
		tok.ID = "dev_" + randomHex(6)
		if tok.Name == "" {
			tok.Name = "test-" + tok.Kind
		}
		if err := store.CreateDeviceToken(ctx, tok, hashToken(raw)); err != nil {
			t.Fatalf("CreateDeviceToken: %v", err)
		}
		return raw, tok.ID
	}
	get := func(path, tok, lang string) (int, string, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "https://app.example.com"+path, nil)
		req.Host = "app.example.com"
		req.Header.Set("Authorization", "Bearer "+tok)
		if lang != "" {
			req.Header.Set("Accept-Language", lang)
		}
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, req)
		var body struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body.Code, body.Error
	}
	subjectOf := func(id string) string {
		t.Helper()
		b, err := store.OwnerBinding(ctx, issuer, id)
		if err != nil {
			t.Fatalf("OwnerBinding(%s): %v", id, err)
		}
		if b.Subject == nil {
			return ""
		}
		return *b.Subject
	}

	// No owner yet: the browser is the hub's single user, and opening Published pages creates no owner.
	firstTok, firstID := device(db.DeviceToken{Kind: "web", Role: roleFull})
	if code, errCode, _ := get("/api/v1/artifacts/config", firstTok, ""); code != http.StatusOK {
		t.Fatalf("zero-owner config = %d %s, want 200", code, errCode)
	}
	if subjects, err := store.OwnerSubjects(ctx, issuer); err != nil || len(subjects) != 0 || subjectOf(firstID) != "" {
		t.Fatalf("zero-owner hub after Published pages: subjects %+v (%v), binding %q; want none", subjects, err, subjectOf(firstID))
	}

	// One owner with an enrolled phone; a browser paired later opens Published pages and becomes the owner's device.
	owner, err := store.CreateOwnerSubject(ctx, issuer, "Owner", "admin-1", "seed")
	if err != nil {
		t.Fatal(err)
	}
	_, phoneID := device(db.DeviceToken{Kind: "phone", Role: roleFull})
	if _, err := store.EnrollOwner(ctx, issuer, phoneID, owner.Subject, "admin-1", "enroll", 0); err != nil {
		t.Fatal(err)
	}
	browserTok, browserID := device(db.DeviceToken{Name: "Pair-code browser", Kind: "web", Role: roleFull})
	if code, errCode, msg := get("/api/v1/artifacts/config", browserTok, ""); code != http.StatusOK {
		t.Fatalf("single-owner config from a new browser = %d %s %q, want 200", code, errCode, msg)
	}
	if got := subjectOf(browserID); got != owner.Subject {
		t.Fatalf("browser binding = %q, want the sole owner %q", got, owner.Subject)
	}
	for _, path := range []string{"/api/v1/artifacts", "/api/v1/artifact-drafts"} {
		if code, errCode, _ := get(path, browserTok, ""); code != http.StatusOK {
			t.Fatalf("GET %s after enrollment = %d %s, want 200", path, code, errCode)
		}
	}
	audits, err := store.OwnerEnrollmentAudits(ctx, issuer)
	if err != nil {
		t.Fatal(err)
	}
	var enrolled int
	for _, a := range audits {
		if a.Action == db.OwnerEnrollmentActionAutoEnrolled && a.CredentialID == browserID {
			enrolled++
			if a.Administrator != db.OwnerEnrollmentActorAuto || !strings.Contains(a.Reason, "Pair-code browser") {
				t.Fatalf("auto_enrolled audit = %+v", a)
			}
		}
	}
	if enrolled != 1 {
		t.Fatalf("auto_enrolled audits for the browser = %d, want 1", enrolled)
	}

	// Credentials that are not an interactive owner device are refused as before and stay unbound.
	expired := time.Now().UTC().Add(-time.Minute)
	for name, tok := range map[string]db.DeviceToken{
		"watch":       {Kind: "watch", Role: roleFull},
		"assistant":   {Kind: "assistant", Role: roleFull},
		"node":        {Kind: "node", Role: roleFull},
		"node_web":    {Kind: "web", Role: roleFull, MachineID: "box-1"},
		"answer_only": {Kind: "web", Role: roleAnswer},
		"scoped":      {Kind: "web", Role: roleScoped},
		"expired":     {Kind: "web", Role: roleFull, ExpiresAt: &expired},
	} {
		raw, id := device(tok)
		if code, _, _ := get("/api/v1/artifacts/config", raw, ""); code == http.StatusOK {
			t.Errorf("%s: config = 200, want a refusal", name)
		}
		if got := subjectOf(id); got != "" {
			t.Errorf("%s: bound to %q, want unbound", name, got)
		}
	}
	if code, errCode, _ := get("/api/v1/artifacts/config", h.cfg.Token, ""); code != http.StatusForbidden {
		t.Fatalf("master token config = %d %s, want 403", code, errCode)
	}
	watchTok, _ := device(db.DeviceToken{Kind: "watch", Role: roleFull})
	if code, errCode, _ := get("/api/v1/artifacts/config", watchTok, ""); code != http.StatusForbidden || errCode != "human_owner_required" {
		t.Fatalf("full watch config = %d %s, want 403 human_owner_required", code, errCode)
	}

	// Two owners: a new browser is not enrolled and is told, in plain words and its language, who can allow it.
	if _, err := store.CreateOwnerSubject(ctx, issuer, "Second person", "admin-1", "a second member"); err != nil {
		t.Fatal(err)
	}
	memberTok, memberID := device(db.DeviceToken{Kind: "web", Role: roleFull})
	code, errCode, msg := get("/api/v1/artifacts/config", memberTok, "en")
	if code != http.StatusForbidden || errCode != "owner_enrollment_required" || !strings.Contains(msg, "Hub Admin › Devices") || strings.Contains(msg, "interactive") {
		t.Fatalf("multi-owner config from a new browser = %d %s %q, want 403 owner_enrollment_required naming Hub Admin › Devices", code, errCode, msg)
	}
	if _, errCode, msg := get("/api/v1/artifacts", memberTok, "zh-Hans"); errCode != "owner_enrollment_required" || !strings.Contains(msg, "Hub Admin › 设备") { // i18n-ignore
		t.Fatalf("multi-owner list in zh-Hans = %s %q", errCode, msg)
	}
	if got := subjectOf(memberID); got != "" {
		t.Fatalf("multi-owner browser bound to %q, want unbound", got)
	}
	if code, errCode, _ := get("/api/v1/artifacts/config", browserTok, ""); code != http.StatusOK {
		t.Fatalf("enrolled browser on the now multi-owner hub = %d %s, want 200", code, errCode)
	}
}
