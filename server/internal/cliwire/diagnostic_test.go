package cliwire

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDiagnosticPrivacy(t *testing.T) {
	for _, raw := range []string{
		`{"code":123,"msg":"private body","error":{"type":"api","message":"token private"}}`,
		`{"error":{"code":"123","type":"validation","subtype":"invalid_argument","param":"--text","message":"private body"}}`,
	} {
		d := ParseDiagnostic([]byte(raw))
		if d == nil || d.Code != "123" {
			t.Fatalf("diagnosis = %+v", d)
		}
		b, _ := json.Marshal(d)
		if strings.Contains(string(b), "private") {
			t.Fatalf("leaked: %s", b)
		}
	}
	if d := ParseDiagnostic([]byte(`{"error":{"code":"private","type":"private","subtype":"private","param":"private"}}`)); d != nil {
		t.Fatalf("untrusted fields: %+v", d)
	}
}
