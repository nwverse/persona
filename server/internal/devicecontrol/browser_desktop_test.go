package devicecontrol

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestRefuseAwayBrowser(t *testing.T) {
	t.Run("refuses away mac browser after live recheck", func(t *testing.T) {
		refreshed := 0
		b := &proto.Browser{Enabled: true, Desktop: "away"}
		got := RefuseAwayBrowser(context.Background(), "darwin", "Studio Mac", b, nil,
			func(context.Context) *proto.Browser { refreshed++; return b }, nil)
		if refreshed != 1 {
			t.Fatalf("refreshBrowser calls = %d, want 1", refreshed)
		}
		if !strings.Contains(got, "Studio Mac") ||
			!strings.Contains(got, "no one is logged in to this Mac's desktop (login window)") ||
			!strings.Contains(got, "Screen Sharing") ||
			strings.Contains(strings.ToLower(got), "automatic login") {
			t.Fatalf("unexpected refusal: %q", got)
		}
	})

	t.Run("recovers when user signed in before retry", func(t *testing.T) {
		b := &proto.Browser{Enabled: true, Desktop: "away"}
		got := RefuseAwayBrowser(context.Background(), "darwin", "Studio Mac", b, nil,
			func(context.Context) *proto.Browser { return &proto.Browser{Enabled: true, Desktop: "active"} }, nil)
		if got != "" {
			t.Fatalf("expected recovery after sign-in, got %q", got)
		}
	})

	t.Run("falls back to computer desktop on older node without Browser.Desktop", func(t *testing.T) {
		refreshedComputer := 0
		b := &proto.Browser{Enabled: true}
		c := &proto.Computer{Enabled: true, Desktop: "away"}
		got := RefuseAwayBrowser(context.Background(), "darwin", "Old Mac", b, c,
			func(context.Context) *proto.Browser {
				t.Fatal("should not refresh browser when Browser.Desktop is empty")
				return b
			},
			func(context.Context) *proto.Computer { refreshedComputer++; return c })
		if refreshedComputer != 1 || !strings.Contains(got, "no one is logged in to this Mac's desktop (login window)") {
			t.Fatalf("fallback refusal = (%d, %q)", refreshedComputer, got)
		}
	})

	t.Run("windows locked and away refuse without mac guidance", func(t *testing.T) {
		for _, state := range []string{"locked", "away"} {
			refreshed := 0
			b := &proto.Browser{Enabled: true, Desktop: state}
			got := RefuseAwayBrowser(context.Background(), "windows", "Studio PC", b, nil,
				func(context.Context) *proto.Browser { refreshed++; return b }, nil)
			if refreshed != 1 {
				t.Fatalf("%s refreshBrowser calls = %d, want 1", state, refreshed)
			}
			lower := strings.ToLower(got)
			wantState := "locked"
			if state == "away" {
				wantState = "no one is logged in"
			}
			if !strings.Contains(got, "Studio PC") || !strings.Contains(got, "Windows desktop") ||
				!strings.Contains(lower, wantState) || strings.Contains(got, "Mac") || strings.Contains(got, "Screen Sharing") ||
				strings.Contains(got, "VNC") || strings.Contains(lower, "automatic login") {
				t.Fatalf("%s refusal = %q", state, got)
			}
		}
	})

	t.Run("windows recovers when desktop becomes active", func(t *testing.T) {
		b := &proto.Browser{Enabled: true, Desktop: "locked"}
		got := RefuseAwayBrowser(context.Background(), "windows", "Studio PC", b, nil,
			func(context.Context) *proto.Browser { return &proto.Browser{Enabled: true, Desktop: "active"} }, nil)
		if got != "" {
			t.Fatalf("expected recovery after unlock, got %q", got)
		}
	})

	t.Run("windows falls back to computer desktop", func(t *testing.T) {
		refreshed := 0
		b := &proto.Browser{Enabled: true}
		c := &proto.Computer{Enabled: true, Desktop: "locked"}
		got := RefuseAwayBrowser(context.Background(), "windows", "Old PC", b, c,
			func(context.Context) *proto.Browser {
				t.Fatal("should not refresh browser when Browser.Desktop is empty")
				return b
			},
			func(context.Context) *proto.Computer { refreshed++; return c })
		if refreshed != 1 || !strings.Contains(got, "Old PC") || !strings.Contains(strings.ToLower(got), "locked") {
			t.Fatalf("fallback refusal = (%d, %q)", refreshed, got)
		}
	})

	t.Run("allows active, locked, empty, and linux cdp without refreshing", func(t *testing.T) {
		cases := []struct {
			name string
			goos string
			b    *proto.Browser
			c    *proto.Computer
		}{
			{"active mac", "darwin", &proto.Browser{Enabled: true, Desktop: "active"}, &proto.Computer{Desktop: "away"}},
			{"locked mac", "darwin", &proto.Browser{Enabled: true, Desktop: "locked"}, nil},
			{"old node unreported", "darwin", &proto.Browser{Enabled: true}, nil},
			{"linux cdp", "linux", &proto.Browser{Enabled: true, Backend: "cdp", Desktop: "away"}, &proto.Computer{Desktop: "away"}},
			{"active windows", "windows", &proto.Browser{Enabled: true, Desktop: "active"}, &proto.Computer{Desktop: "locked"}},
			{"unknown windows", "windows", &proto.Browser{Enabled: true}, nil},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := RefuseAwayBrowser(context.Background(), tc.goos, "Box", tc.b, tc.c,
					func(context.Context) *proto.Browser { t.Fatal("unexpected browser refresh"); return tc.b },
					func(context.Context) *proto.Computer { t.Fatal("unexpected computer refresh"); return tc.c })
				if got != "" {
					t.Fatalf("got refusal %q, want empty", got)
				}
			})
		}
	})
}
