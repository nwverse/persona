package demo

// A skill's programs share 8 MB, and net/http alone takes a fifth of it. This program needs very little of HTTP:
// fetch a file whose hash is known, and show a folder to its own browser.

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// fetcher gets files over HTTPS, through HTTPS_PROXY when it is set. roots is nil outside tests.
type fetcher struct{ roots *x509.CertPool }

var errNetwork = errors.New("network")

type response struct {
	status int
	length int64
	body   io.Reader
	conn   net.Conn
}

func (f fetcher) get(ctx context.Context, raw string) (*response, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return nil, fmt.Errorf("not an https address: %s", raw)
	}
	addr := u.Host
	if u.Port() == "" {
		addr = net.JoinHostPort(u.Hostname(), "443")
	}
	conn, err := dial(ctx, addr)
	if err != nil {
		return nil, errors.Join(errNetwork, err)
	}
	secure := tls.Client(conn, &tls.Config{ServerName: u.Hostname(), RootCAs: f.roots, NextProtos: []string{"http/1.1"}})
	if err := secure.HandshakeContext(ctx); err != nil {
		conn.Close()
		return nil, errors.Join(errNetwork, err)
	}
	fmt.Fprintf(secure, "GET %s HTTP/1.1\r\nHost: %s\r\nUser-Agent: demo-recorder\r\nAccept: */*\r\nConnection: close\r\n\r\n", u.RequestURI(), u.Host)
	br := bufio.NewReader(secure)
	status, head, err := readHead(br)
	if err != nil {
		conn.Close()
		return nil, errors.Join(errNetwork, err)
	}
	length, err := strconv.ParseInt(head["content-length"], 10, 64)
	if status == 200 && err != nil {
		conn.Close()
		return nil, errors.New("the server did not say how long the file is")
	}
	return &response{status, length, io.LimitReader(br, length), secure}, nil
}

func dial(ctx context.Context, addr string) (net.Conn, error) {
	d := net.Dialer{Timeout: 20 * time.Second}
	env := os.Getenv("HTTPS_PROXY")
	if env == "" {
		env = os.Getenv("https_proxy")
	}
	if env == "" {
		return d.DialContext(ctx, "tcp", addr)
	}
	if !strings.Contains(env, "://") {
		env = "http://" + env
	}
	p, err := url.Parse(env)
	if err != nil || p.Scheme != "http" {
		return nil, errors.New("HTTPS_PROXY must be an http:// address")
	}
	host := p.Host
	if p.Port() == "" {
		host = net.JoinHostPort(p.Hostname(), "80")
	}
	conn, err := d.DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, err
	}
	auth := ""
	if p.User != nil {
		pass, _ := p.User.Password()
		auth = "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(p.User.Username()+":"+pass)) + "\r\n"
	}
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n%s\r\n", addr, addr, auth)
	br := bufio.NewReader(conn)
	status, _, err := readHead(br)
	if err == nil && (status != 200 || br.Buffered() > 0) {
		err = fmt.Errorf("the proxy answered %d", status)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	conn.SetDeadline(time.Time{})
	return conn, nil
}

// readHead reads a start line and headers, 64 KB at most. For a response it returns the status.
func readHead(br *bufio.Reader) (int, map[string]string, error) {
	line, head, err := readLines(br)
	if err != nil {
		return 0, nil, err
	}
	parts := strings.SplitN(line, " ", 3)
	if len(parts) < 2 || !strings.HasPrefix(parts[0], "HTTP/1.") {
		return 0, nil, errors.New("not an HTTP answer")
	}
	status, err := strconv.Atoi(parts[1])
	return status, head, err
}

func readLines(br *bufio.Reader) (string, map[string]string, error) {
	first, head := "", map[string]string{}
	for total := 0; ; {
		raw, err := br.ReadSlice('\n')
		if total += len(raw); err != nil || total > 64<<10 {
			return "", nil, errors.Join(errors.New("bad HTTP header"), err)
		}
		line := strings.TrimRight(string(raw), "\r\n")
		switch {
		case first == "":
			first = line
		case line == "":
			return first, head, nil
		default:
			k, v, _ := strings.Cut(line, ":")
			head[strings.ToLower(k)] = strings.TrimSpace(v)
		}
	}
}

var hiddenRE = regexp.MustCompile(`(^|/)\.[^/]`)

var mimeTypes = map[string]string{".html": "text/html; charset=utf-8", ".htm": "text/html; charset=utf-8", ".css": "text/css; charset=utf-8",
	".js": "text/javascript; charset=utf-8", ".mjs": "text/javascript; charset=utf-8", ".json": "application/json", ".svg": "image/svg+xml",
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp", ".ico": "image/x-icon",
	".woff2": "font/woff2", ".woff": "font/woff", ".ttf": "font/ttf", ".otf": "font/otf", ".wasm": "application/wasm",
	".mp4": "video/mp4", ".webm": "video/webm", ".txt": "text/plain; charset=utf-8", ".pdf": "application/pdf"}

// serveDir gives a directory a loopback address of its own. Hidden files stay out, and so do links that leave it.
func serveDir(dir string) (string, func(), error) {
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", nil, err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return "", nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", nil, err
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		root.Close()
		return "", nil, err
	}
	host := l.Addr().String()
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(time.Minute))
				answer(conn, root.FS(), dir, host)
			}()
		}
	}()
	return "http://" + host, func() { l.Close(); root.Close() }, nil
}

func answer(conn net.Conn, files fs.FS, dir, host string) {
	line, head, err := readLines(bufio.NewReader(conn))
	if err != nil {
		return
	}
	send := func(status, kind string, body []byte) {
		fmt.Fprintf(conn, "HTTP/1.1 %s\r\nContent-Type: %s\r\nContent-Length: %d\r\nCache-Control: no-store\r\nConnection: close\r\n\r\n", status, kind, len(body))
		if !strings.HasPrefix(line, "HEAD ") {
			conn.Write(body)
		}
	}
	parts := strings.Split(line, " ")
	if len(parts) != 3 || parts[0] != "GET" && parts[0] != "HEAD" {
		send("405 Method Not Allowed", "text/plain", []byte("405"))
		return
	}
	u, err := url.ParseRequestURI(parts[1])
	// Another site whose name points at this address must not read the folder.
	if err != nil || head["host"] != host || hiddenRE.MatchString(u.Path) {
		send("404 Not Found", "text/plain", []byte("404"))
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+u.Path), "/")
	if name == "" {
		name = "."
	}
	if st, err := fs.Stat(files, name); err == nil && st.IsDir() {
		if !strings.HasSuffix(u.Path, "/") {
			fmt.Fprintf(conn, "HTTP/1.1 301 Moved Permanently\r\nLocation: http://%s%s/\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", host, (&url.URL{Path: "/" + name}).EscapedPath())
			return
		}
		name = path.Join(name, "index.html")
	}
	// A link inside the folder must not lead to a hidden file either.
	if real, err := filepath.EvalSymlinks(filepath.Join(dir, name)); err == nil {
		if rel, err := filepath.Rel(dir, real); err != nil || hiddenRE.MatchString(filepath.ToSlash(rel)) {
			send("404 Not Found", "text/plain", []byte("404"))
			return
		}
	}
	body, err := fs.ReadFile(files, name)
	if err != nil {
		send("404 Not Found", "text/plain", []byte("404"))
		return
	}
	kind := mimeTypes[strings.ToLower(path.Ext(name))]
	if kind == "" {
		kind = "application/octet-stream"
	}
	send("200 OK", kind, body)
}
