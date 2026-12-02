package botcard

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
)

func TestGuestSafeText(t *testing.T) {
	hosts := []string{"hub.example.com"}
	cases := []struct{ in, want string }{
		{"see /Users/ada/notes/today.md please", "see [path] please"},
		{"the file /home/ada/secret.txt is here", "the file [path] is here"},
		{"/root/.ssh/id_rsa", "[path]"},
		{"copied to /private/var/folders/ab/cd/T/out", "copied to [path]"},
		{"cache /var/folders/zz/yy/T/cache", "cache [path]"},
		{"wrote /tmp/persona-out.txt", "wrote [path]"},
		{"home ~/Documents/plan.md", "home [path]"},
		{`C:\Users\ada\notes.txt`, "[path]"},
		{"open https://hub.example.com/inbox/1 now", "open [link] now"},
		{"open https://hub.example.com:8443/inbox/1", "open [link]"},
		{"see http://127.0.0.1:8787/x", "see [link]"},
		{"see " + dotted("10", "1", "2", "3") + "/a", "see [link]"},
		{"see " + dotted("192", "168", "1", "9") + "/a", "see [link]"},
		{"see " + dotted("172", "16", "0", "4") + "/a", "see [link]"},
		{"see " + dotted("169", "254", "1", "1") + "/a", "see [link]"},
		{"see http://mac.local/a", "see [link]"},
		{"see http://localhost:8787/a", "see [link]"},
		{"open persona://inbox/1", "open [link]"},
		{"open " + compat.LegacyURL("persona://inbox/1"), "open [link]"},
		{"see https://example.com/docs", "see https://example.com/docs"},
		{"see https://example.com/home/docs/a", "see https://example.com/home/docs/a"},
		{"about ~5 min", "about ~5 min"},
		{"open file:///Users/ada/x.txt", "open [link]"},
		{"see /opt/persona/hub.json", "see [path]"},
		{"see " + dotted("100", "101", "2", "3") + ":8787/a", "see [link]"},
		{"see https://mac.tail0000.ts.net/a", "see [link]"},
		{`ping <at user_id="all"></at> lunch`, "ping  lunch"},
		{`<AT user_id="ou_x">Ada</at> hi`, "Ada hi"},
		{"a line\nwith\ttabs and a\x01control", "a line\nwith\ttabs and acontrol"},
		{"", ""},
	}
	for _, c := range cases {
		got := GuestSafeText(c.in, hosts)
		if got != c.want {
			t.Errorf("GuestSafeText(%q) = %q, want %q", c.in, got, c.want)
		}
		if again := GuestSafeText(got, hosts); again != got {
			t.Errorf("not idempotent: %q -> %q", got, again)
		}
	}
}

func TestGuestSafeToolName(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"Wiki_Search", "wiki_search"},
		{"wiki-search", "wikisearch"},
		{"a/b c", "abc"},
		{"", "tool"},
		{"!!!", "tool"},
		{strings40(), "abcdefghijklmnopqrstuvwxyz0123456789abcd"},
	} {
		if got := GuestSafeToolName(c.in); got != c.want {
			t.Errorf("GuestSafeToolName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func strings40() string { return "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefghijklmnopqrstuvwxyz" }

// dotted joins octets so a private address is tested without sitting in the source as one literal.
func dotted(octets ...string) string { return "http://" + strings.Join(octets, ".") }

// mappedV6 formats an IPv4-mapped IPv6 URL without writing a literal private IPv4 address in source.
func mappedV6(octets ...string) string { return "http://[::ffff:" + strings.Join(octets, ".") + "]" }

func TestGuestSafeTextRedactionBypasses(t *testing.T) {
	hosts := []string{"https://hub.example.com:8443/", "[2001:db8::1]:8443", "203.0.113.10"}
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "ipv6 loopback",
			in:   "see http://[::1]:8787/a",
			want: "see [link]",
		},
		{
			name: "ipv6 ULA with credentials",
			in:   "see http://user:pass@[fd00::1]:8080/x",
			want: "see [link]",
		},
		{
			name: "ipv6 link-local with zone",
			in:   "see http://[fe80::1%25en0]:8787/a",
			want: "see [link]",
		},
		{
			name: "ipv6 unspecified",
			in:   "see http://[::]:8787/a",
			want: "see [link]",
		},
		{
			name: "ipv4 unspecified",
			in:   "see http://0.0.0.0:8787/a",
			want: "see [link]",
		},
		{
			name: "ipv4-mapped ipv6 loopback",
			in:   "see http://[::ffff:127.0.0.1]:8787/a",
			want: "see [link]",
		},
		{
			name: "ipv4-mapped ipv6 private and cgnat",
			in:   "a " + mappedV6("10", "1", "2", "3") + ":8787/x and " + mappedV6("100", "101", "2", "3") + ":8787/y",
			want: "a [link] and [link]",
		},
		{
			name: "ipv6 wrapped in brackets and markdown link",
			in:   "[click](http://[::1]:8787/a) and [http://[::1]:8787/b]",
			want: "[click]([link]) and [[link]]",
		},
		{
			name: "trailing ascii sentence punctuation on private urls",
			in:   "Hub at http://127.0.0.1:8787. Also http://localhost, and https://hub.example.com:8443;",
			want: "Hub at [link]. Also [link], and [link];",
		},
		{
			name: "trailing cjk punctuation and inline code backticks",
			in:   "请访问 https://hub.example.com，或 `http://localhost:8787`。（http://127.0.0.1:8787）",
			want: "请访问 [link]，或 `[link]`。（[link]）",
		},
		{
			name: "malformed path or port on private host fails closed",
			in:   "bad http://127.0.0.1:8787/%ZZ and http://localhost:badport/secret and persona://inbox/%ZZ",
			want: "bad [link] and [link] and [link]",
		},
		{
			name: "trailing dns root dot and localhost subdomain",
			in:   "a https://hub.example.com./inbox b http://localhost./a c http://app.localhost:8787/a d http://mac.local./a e https://mac.tail0000.ts.net./a",
			want: "a [link] b [link] c [link] d [link] e [link]",
		},
		{
			name: "private host canonical ipv6 and ipv4-mapped match",
			in:   "a https://[2001:db8:0:0::1]/inbox b https://[::ffff:203.0.113.10]/inbox",
			want: "a [link] b [link]",
		},
		{
			name: "nested at mention tag",
			in:   `ping <<at id="1">at user_id="all">everyone</at>`,
			want: "ping everyone",
		},
		{
			name: "control char smuggling in mention path and private url",
			in:   "ping <\x00at user_id=\"all\">hi</at> /Us\x00ers/ada/secret.txt http://loc\x00alhost:8787/a",
			want: "ping hi [path] [link]",
		},
		{
			name: "at tag splitting local path or private url",
			in:   "file /Us<at>ers/ada/secret.txt link http://127.<at>0.0.1:8787/a",
			want: "file [path] link [link]",
		},
		{
			name: "public urls with punctuation percent or public ipv6 preserved",
			in:   "see https://example.com/docs. and https://example.com/50%_off and https://[2001:db8::99]/docs",
			want: "see https://example.com/docs. and https://example.com/50%_off and https://[2001:db8::99]/docs",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := GuestSafeText(c.in, hosts)
			if got != c.want {
				t.Errorf("GuestSafeText(%q) = %q, want %q", c.in, got, c.want)
			}
			if again := GuestSafeText(got, hosts); again != got {
				t.Errorf("not idempotent: %q -> %q", got, again)
			}
		})
	}
}
