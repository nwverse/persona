package demo

import (
	"net"
	"net/url"
	"regexp"
	"strings"
)

// policy decides which pages may be shown: this computer's own addresses and what the script names.
type policy struct{ allow []string }

var hostRE = regexp.MustCompile(`^(\*\.)?[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:\d{1,5})?$`)

func checkAllowEntry(a string) error {
	low := strings.ToLower(a)
	if !hostRE.MatchString(low) || (strings.HasPrefix(low, "*.") && !strings.Contains(low[2:], ".")) {
		return fail(exitScript, "script_invalid", "allow 里的 %q 不对：只写域名，比如 example.com、example.com:8080 或 *.example.com", a)
	}
	return nil
}

func checkOpenURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fail(exitScript, "script_invalid", "open 的地址要以 http:// 或 https:// 开头：%s", raw).
			hint("本机的网页文件请用 serve 写文件夹，再 open \"/index.html\"")
	}
	if u.User != nil {
		return fail(exitScript, "script_invalid", "open 的地址里不要写用户名和密码")
	}
	return nil
}

func newPolicy(s *Script) *policy {
	p := &policy{}
	for _, a := range s.Allow {
		p.allow = append(p.allow, strings.ToLower(a))
	}
	for _, st := range s.Steps {
		if st.Kind != "open" {
			continue
		}
		if u, err := url.Parse(st.Target); err == nil && u.Host != "" {
			p.allow = append(p.allow, strings.ToLower(u.Host))
		}
	}
	return p
}

func isLoopback(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// allowed reports whether a document at raw may load. Documents without an address of their own (about:blank,
// blob:, data:) come from a page that was already allowed.
func (p *policy) allowed(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch u.Scheme {
	case "about", "blob", "data":
		return true
	case "http", "https":
	default:
		return false
	}
	host, port := strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), u.Port()
	if isLoopback(host) {
		return true
	}
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	for _, a := range p.allow {
		name, want := a, ""
		if h, pt, err := net.SplitHostPort(a); err == nil {
			name, want = h, pt
		}
		if want == "" && port != "80" && port != "443" || want != "" && want != port {
			continue
		}
		if suffix, ok := strings.CutPrefix(name, "*"); ok {
			if strings.HasSuffix(host, suffix) {
				return true
			}
		} else if name == host {
			return true
		}
	}
	return false
}
