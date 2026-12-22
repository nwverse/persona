package meetingwire

import (
	"context"
	"testing"
)

func TestCalendarGrantRedirectContextAndValidation(t *testing.T) {
	if got := CalendarGrantRedirect(context.Background()); got != "" {
		t.Fatalf("empty ctx redirect = %q, want empty", got)
	}
	ctx := WithCalendarGrantRedirect(context.Background(), "https://hub.example.com/persona/lark-oauth")
	if got := CalendarGrantRedirect(ctx); got != "https://hub.example.com/persona/lark-oauth" {
		t.Fatalf("redirect = %q, want https://hub.example.com/persona/lark-oauth", got)
	}
	for _, valid := range []string{
		"https://hub.example.com/lark-oauth",
		"http://localhost:8080/lark-oauth",
		"https://hub.example.com/persona/lark-oauth",
	} {
		if !ValidCalendarGrantRedirect(valid) {
			t.Errorf("ValidCalendarGrantRedirect(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{
		"",
		"javascript:alert(1)",
		"https://evil.example.com/steal",
		"https://hub.example.com/lark-oauth?x=1",
		"https://hub.example.com/lark-oauth#frag",
		"https://user:pass@hub.example.com/lark-oauth",
		"https://hub.example.com/../lark-oauth",
	} {
		if ValidCalendarGrantRedirect(invalid) {
			t.Errorf("ValidCalendarGrantRedirect(%q) = true, want false", invalid)
		}
	}
}
