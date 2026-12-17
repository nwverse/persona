package codexqueue

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PickLatestDB returns the highest-numbered queue_<N>.sqlite path inside home from directory
// entry names.
func PickLatestDB(home string, names []string) string {
	db, version := "", -1
	for _, name := range names {
		if !strings.HasPrefix(name, "queue_") || !strings.HasSuffix(name, ".sqlite") {
			continue
		}
		v, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, "queue_"), ".sqlite"))
		if err == nil && v > version {
			db, version = filepath.Join(home, name), v
		}
	}
	return db
}

// Row is one queued_items row as sqlite3 -json returns it.
type Row = row

type row struct {
	Thread  string `json:"thread_id"`
	Payload string `json:"payload_json"`
}

// DecodeRows projects queue payloads into per-thread display texts.
func DecodeRows(rows []Row) map[string][]string {
	out := map[string][]string{}
	for _, row := range rows {
		var payload struct {
			UserInput *struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
					Path string `json:"path"`
				} `json:"content"`
			} `json:"UserInput"`
		}
		if json.Unmarshal([]byte(row.Payload), &payload) != nil || payload.UserInput == nil {
			continue
		}
		var parts []string
		for _, input := range payload.UserInput.Content {
			switch input.Type {
			case "text":
				parts = append(parts, input.Text)
			case "localImage":
				parts = append(parts, "<attached_images>\n"+input.Path+"\n</attached_images>")
			}
		}
		out[row.Thread] = append(out[row.Thread], strings.Join(parts, "\n\n"))
	}
	return out
}

// Clone returns a deep copy of a per-thread queued prompt map.
func Clone(in map[string][]string) map[string][]string {
	if in == nil {
		return nil
	}
	out := make(map[string][]string, len(in))
	for k, v := range in {
		out[k] = append([]string(nil), v...)
	}
	return out
}

type nativeQueueEntry struct {
	sync.Mutex
	at    time.Time
	stamp string
	rows  map[string][]string
	err   error
}

// NativeCache caches decoded queue_*.sqlite rows per Codex home validated by file stamp.
type NativeCache struct {
	mu     sync.Mutex
	byHome map[string]*nativeQueueEntry
}

// NewNativeCache constructs an empty native queue cache.
func NewNativeCache() *NativeCache {
	return &NativeCache{byHome: map[string]*nativeQueueEntry{}}
}

// Delete removes cached state for home.
func (c *NativeCache) Delete(home string) {
	c.mu.Lock()
	delete(c.byHome, home)
	c.mu.Unlock()
}

// Read returns cached queued items for home when stamp is unchanged, or invokes query to
// populate a slice of queue rows.
func (c *NativeCache) Read(home, stamp string, retryTTL time.Duration, query func(into any) error) (map[string][]string, error) {
	c.mu.Lock()
	e := c.byHome[home]
	if e == nil {
		e = &nativeQueueEntry{}
		c.byHome[home] = e
	}
	c.mu.Unlock()

	e.Lock()
	defer e.Unlock()

	if stamp == e.stamp && (e.err == nil || time.Since(e.at) < retryTTL) {
		return Clone(e.rows), e.err
	}

	e.at, e.stamp = time.Now(), stamp
	var rows []Row
	err := query(&rows)
	e.err = err
	if err != nil {
		e.rows = nil
		return nil, err
	}
	out := DecodeRows(rows)
	e.rows = out
	return Clone(out), nil
}
