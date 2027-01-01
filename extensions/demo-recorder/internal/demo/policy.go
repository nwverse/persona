package demo

import (
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// policy decides which pages may be shown: what the script names and, when it names no outside site, every address of
// this computer. An outside page could otherwise embed a local service and have it recorded.
type policy struct {
	allow   []string
	outside bool
}

var hostRE = regexp.MustCompile(`^(\*\.)?[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:\d{1,5})?$`)

func checkAllowEntry(a string) error {
	low := strings.ToLower(a)
	if !hostRE.MatchString(low) || (strings.HasPrefix(low, "*.") && !strings.Contains(low[2:], ".")) {
		return fail(exitScript, "script_invalid", "allow 里的 「%s」不对：只写域名，比如 example.com、example.com:8080 或 *.example.com", showURL(a))
	}
	return nil
}

func checkOpenURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fail(exitScript, "script_invalid", "open 的地址要以 http:// 或 https:// 开头：%s", showURL(raw)).
			hint("本机的网页文件请用 serve 写文件夹，再 open \"/index.html\"")
	}
	if u.User != nil {
		return fail(exitScript, "script_invalid", "open 的地址里不要写用户名和密码")
	}
	for _, r := range u.Hostname() {
		if r > 127 {
			return fail(exitScript, "script_invalid", "open 里的域名请写成 xn-- 开头的形式（浏览器地址栏复制出来就是）")
		}
	}
	return nil
}

func newPolicy(s *Script) *policy {
	p := &policy{}
	for _, a := range s.Allow {
		p.add(a)
	}
	for _, st := range s.Steps {
		if st.Kind != "open" {
			continue
		}
		if u, err := url.Parse(st.Target); err == nil && u.Host != "" {
			p.add(u.Host)
		}
	}
	return p
}

func (p *policy) add(entry string) {
	host, port := entry, ""
	if h, pt, err := net.SplitHostPort(entry); err == nil {
		host, port = h, pt
	}
	host = plainHost(host)
	p.outside = p.outside || !isLoopback(host)
	if port != "" {
		host = net.JoinHostPort(host, port)
	}
	p.allow = append(p.allow, host)
}

// plainHost writes a host the way the browser reports it: lower case, no final dot, and 2130706433 or 0x7f.1 as
// 127.0.0.1. Without this a script's own address would be refused as one it does not name.
func plainHost(host string) string {
	host = strings.Trim(strings.TrimSuffix(strings.ToLower(host), "."), "[]")
	parts := strings.Split(host, ".")
	if len(parts) > 4 {
		return host
	}
	var ip uint64
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 0, 64) // 0x is hexadecimal and a leading 0 octal, as in browsers
		last := i == len(parts)-1
		if err != nil || strings.ContainsAny(part, "_ob") && !strings.HasPrefix(part, "0x") || !last && n > 255 || last && n >= 1<<(8*(4-i)) {
			return host
		}
		if last {
			ip |= n
		} else {
			ip |= n << (8 * (3 - i))
		}
	}
	return net.IPv4(byte(ip>>24), byte(ip>>16), byte(ip>>8), byte(ip)).String()
}

func isLoopback(host string) bool {
	host = plainHost(host)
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
	host, port := plainHost(u.Hostname()), u.Port()
	local := isLoopback(host)
	if local && !p.outside {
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
		if want == "" && !local && port != "80" && port != "443" || want != "" && want != port {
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
