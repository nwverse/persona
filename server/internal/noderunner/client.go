package noderunner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
)

// Client serializes writes. The owner reads Events and persists its last applied
// sequence, then uses that cursor when dialing a replacement control connection.
type Client struct {
	conn   net.Conn // guarded by connMu: Reattach replaces it
	scan   *bufio.Scanner
	mu     sync.Mutex // one write at a time
	connMu sync.Mutex
	closed bool              // guarded by connMu
	ready  runnerproto.Event // the host's ready answer: its output and input watermarks
}

func Dial(ctx context.Context, m runnerproto.Metadata, last uint64) (*Client, error) {
	return dialHandshake(ctx, m, m.Handshake(last))
}

// dialControl attaches without replaying journal history so shutdown commands are never blocked
// by evicted or large journals. If a pre-upgrade runner ignores NoReplay and rejects cursor 0
// with ErrReplayGap, it retries with a retained cursor from the events directory.
func dialControl(ctx context.Context, m runnerproto.Metadata) (*Client, error) {
	hs := m.Handshake(0)
	hs.NoReplay = true
	c, err := dialHandshake(ctx, m, hs)
	if err == nil || !strings.Contains(err.Error(), ErrReplayGap.Error()) {
		return c, err
	}
	eventsDir := filepath.Join(filepath.Dir(m.Socket), m.Conv+".events")
	seq, ok := latestJournalSeq(eventsDir)
	if !ok {
		return nil, err
	}
	return Dial(ctx, m, seq)
}

func dialHandshake(ctx context.Context, m runnerproto.Metadata, hs runnerproto.Handshake) (*Client, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", m.Socket)
	if err != nil {
		return nil, err
	}
	client := &Client{conn: c, scan: bufio.NewScanner(c)}
	client.scan.Buffer(make([]byte, 4096), maxFrame)
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if err = json.NewEncoder(c).Encode(hs); err == nil {
		var e runnerproto.Event
		e, err = client.Next()
		if err == nil && e.Type != runnerproto.EventReady {
			err = errors.New(e.Message)
		}
		client.ready = e
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	_ = c.SetDeadline(time.Time{})
	return client, nil
}

// latestJournalSeq returns a retained sequence cursor from the newest segment in eventsDir
// for dialing a pre-upgrade runner that requires a non-evicted LastSeq.
func latestJournalSeq(eventsDir string) (uint64, bool) {
	entries, err := os.ReadDir(eventsDir)
	if err != nil {
		return 0, false
	}
	var latest string
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, ".jsonl") && name > latest {
			latest = name
		}
	}
	if latest == "" {
		return 0, false
	}
	if f, err := os.Open(filepath.Join(eventsDir, latest)); err == nil {
		var lastSeq uint64
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 4096), maxFrame)
		for sc.Scan() {
			var ev runnerproto.Event
			if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.Seq > lastSeq {
				lastSeq = ev.Seq
			}
		}
		_ = f.Close()
		if lastSeq > 0 {
			return lastSeq, true
		}
	}
	first, err := strconv.ParseUint(strings.TrimSuffix(latest, ".jsonl"), 10, 64)
	if err != nil || first == 0 {
		return 0, false
	}
	return first - 1, true
}
func (c *Client) Send(r runnerproto.Request) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.connMu.Lock()
	conn := c.conn
	c.connMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return json.NewEncoder(conn).Encode(r)
}
func (c *Client) Next() (runnerproto.Event, error) {
	var e runnerproto.Event
	if !c.scan.Scan() {
		if err := c.scan.Err(); err != nil {
			return e, err
		}
		return e, errors.New("runner connection closed")
	}
	err := json.Unmarshal(c.scan.Bytes(), &e)
	return e, err
}
func (c *Client) Close() error {
	c.connMu.Lock()
	defer c.connMu.Unlock()
	c.closed = true
	return c.conn.Close()
}

// Reattach replaces a lost control connection with a new one to the same runner m, which sends its output again from
// after last. It returns the last numbered input the host wrote to the child, and fails once Close was called. Only
// the goroutine that reads Next may call it.
func (c *Client) Reattach(ctx context.Context, m runnerproto.Metadata, last uint64) (uint64, error) {
	next, err := Dial(ctx, m, last)
	if err != nil {
		return 0, err
	}
	c.connMu.Lock()
	defer c.connMu.Unlock()
	if c.closed {
		_ = next.Close()
		return 0, net.ErrClosed
	}
	_ = c.conn.Close()
	c.conn, c.scan = next.conn, next.scan
	return next.InSeq(), nil
}

// InSeq is the last numbered input the host had written to the child when this client attached (0 from a host that
// predates input sequences): a controller numbers its next input above it.
func (c *Client) InSeq() uint64 { return c.ready.InSeq }
