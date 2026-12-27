package cindy

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentjson"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestReadCindySQLiteMessagesReturnsNewest500InOrder(t *testing.T) {
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 not available in PATH")
	}
	dbPath := filepath.Join(t.TempDir(), "cindy.db")

	var sql strings.Builder
	sql.WriteString(`CREATE TABLE messages (
		id TEXT,
		session_id TEXT,
		role TEXT,
		content TEXT,
		tool_use_id TEXT,
		created_at INTEGER,
		rewind_at INTEGER
	);
	BEGIN TRANSACTION;`)
	const total = 520
	for i := 1; i <= total; i++ {
		fmt.Fprintf(&sql,
			"INSERT INTO messages (id, session_id, role, content, tool_use_id, created_at, rewind_at) VALUES ('m-%03d', 'sess-1', 'user', 'msg-%03d', '', %d, NULL);\n",
			i, i, 1700000000000+int64(i)*1000,
		)
	}
	// Also add a rewound newest row and another session's row that must be excluded.
	sql.WriteString("INSERT INTO messages (id, session_id, role, content, tool_use_id, created_at, rewind_at) VALUES ('rewound', 'sess-1', 'user', 'dropped', '', 1700009999000, 1700009999500);\n")
	sql.WriteString("INSERT INTO messages (id, session_id, role, content, tool_use_id, created_at, rewind_at) VALUES ('other', 'sess-2', 'user', 'other', '', 1700009999000, NULL);\n")
	sql.WriteString("COMMIT;\n")

	cmd := exec.CommandContext(context.Background(), sqlite, dbPath)
	cmd.Stdin = strings.NewReader(sql.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seed sqlite db: %v: %s", err, out)
	}

	rows, err := readCindySQLiteMessages(context.Background(), dbPath, "sess-1")
	if err != nil {
		t.Fatalf("readCindySQLiteMessages: %v", err)
	}
	if len(rows) != 500 {
		t.Fatalf("len(rows) = %d, want 500", len(rows))
	}
	if rows[0].ID != "m-021" || rows[len(rows)-1].ID != "m-520" {
		t.Fatalf("got window [%s .. %s], want [m-021 .. m-520]", rows[0].ID, rows[len(rows)-1].ID)
	}
}

func TestCindySessionItemsToSeqAndNonNilEmptyPage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/sessions/messages" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"messages": []cindyMessageRow{
				{ID: "sys-1", Role: "system", Content: "ignored", CreatedAt: json.RawMessage(`1700000001000`)},
				{ID: "u-1", Role: "user", Content: `{"text":"."}`, CreatedAt: json.RawMessage(`1700000002000`)},
				{ID: "a-1", Role: "assistant", Content: "\xef\xbb\xbf" + `{"text":"/"}`, CreatedAt: json.RawMessage(`1700000003000`)},
			},
		})
	}))
	defer srv.Close()

	b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
	b.http = srv.Client()

	raw, err := b.sessionItems(context.Background(), "cindy-1", 50, nil)
	if err != nil {
		t.Fatalf("sessionItems: %v", err)
	}
	page := raw.(agentjson.Object)
	items := page["items"].([]proto.Item)
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(items))
	}
	if items[0].Seq != 2 || items[1].Seq != 3 {
		t.Fatalf("seqs = [%d, %d], want [2, 3]", items[0].Seq, items[1].Seq)
	}
	if page["to_seq"] != 3 {
		t.Fatalf("to_seq = %v, want 3 (must cover skipped leading system role)", page["to_seq"])
	}
	if items[0].Text != "." || items[1].Text != "/" {
		t.Fatalf("texts = [%q, %q], want [\".\", \"/\"]", items[0].Text, items[1].Text)
	}

	// An empty beforeSeq page must encode "items" as [] rather than JSON null.
	before := 1
	emptyRaw, err := b.sessionItems(context.Background(), "cindy-1", 50, &before)
	if err != nil {
		t.Fatalf("sessionItems empty page: %v", err)
	}
	encoded, err := json.Marshal(emptyRaw)
	if err != nil {
		t.Fatalf("marshal empty page: %v", err)
	}
	if !strings.Contains(string(encoded), `"items":[]`) {
		t.Fatalf("empty beforeSeq page marshaled as %s, want \"items\":[]", encoded)
	}
}

func TestUnwrapCindyMessageContentDotSlashAndBOM(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "dot text", raw: `{"text":"."}`, want: "."},
		{name: "slash text", raw: `{"text":"/"}`, want: "/"},
		{name: "slash message fallback", raw: `{"text":"","message":"/"}`, want: "/"},
		{name: "bom object", raw: "\xef\xbb\xbf" + `{"text":"hello"}`, want: "hello"},
		{name: "bom parts array", raw: "\xef\xbb\xbf" + `[{"type":"text","text":"a"},{"type":"text","text":"b"}]`, want: "a\nb"},
		{name: "plain text preserved", raw: "plain text", want: "plain text"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := unwrapCindyMessageContent(tc.raw); got != tc.want {
				t.Fatalf("unwrapCindyMessageContent(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestParseCindyTimeNormalizesEpochsAndStrings(t *testing.T) {
	const fallback = int64(1700000000123)
	cases := []struct {
		name       string
		raw        json.RawMessage
		fallbackMs int64
		wantMs     int64
	}{
		{name: "unix seconds int", raw: json.RawMessage(`1700000000`), fallbackMs: fallback, wantMs: 1700000000000},
		{name: "unix millis int", raw: json.RawMessage(`1700000000123`), fallbackMs: fallback, wantMs: 1700000000123},
		{name: "unix float seconds", raw: json.RawMessage(`1700000000.5`), fallbackMs: fallback, wantMs: 1700000000500},
		{name: "unix float millis", raw: json.RawMessage(`1700000000123.0`), fallbackMs: fallback, wantMs: 1700000000123},
		{name: "numeric string seconds", raw: json.RawMessage(`"1700000000"`), fallbackMs: fallback, wantMs: 1700000000000},
		{name: "numeric string millis", raw: json.RawMessage(`" 1700000000456 "`), fallbackMs: fallback, wantMs: 1700000000456},
		{name: "padded rfc3339", raw: json.RawMessage(`" 2023-11-14T22:13:20.789Z "`), fallbackMs: fallback, wantMs: 1700000000789},
		{name: "huge float falls back", raw: json.RawMessage(`1e20`), fallbackMs: fallback, wantMs: fallback},
		{name: "huge int falls back", raw: json.RawMessage(`9223372036854775807`), fallbackMs: fallback, wantMs: fallback},
		{name: "fallback unix seconds normalized", raw: json.RawMessage(`null`), fallbackMs: 1700000005, wantMs: 1700000005000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotTime, gotMs := parseCindyTime(tc.raw, tc.fallbackMs)
			if gotMs != tc.wantMs || !gotTime.Equal(time.UnixMilli(tc.wantMs).UTC()) {
				t.Fatalf("parseCindyTime(%s, %d) = (%v, %d), want (%v, %d)",
					tc.raw, tc.fallbackMs, gotTime, gotMs, time.UnixMilli(tc.wantMs).UTC(), tc.wantMs)
			}
		})
	}

	// Out-of-range fallback must fall back to current UTC time rather than returning an extreme year.
	before := time.Now().UTC().Add(-time.Second)
	gotTime, gotMs := parseCindyTime(json.RawMessage(`"not-a-date"`), math.MaxInt64)
	after := time.Now().UTC().Add(time.Second)
	if gotTime.Before(before) || gotTime.After(after) || gotMs != gotTime.UnixMilli() {
		t.Fatalf("out-of-range fallback returned (%v, %d), expected current time", gotTime, gotMs)
	}
}

func TestCindySessionHelpersProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Property 1: JSON object message content unwraps any non-empty text verbatim (including "." and "/"),
		// with or without a leading UTF-8 BOM.
		text := rapid.OneOf(
			rapid.SampledFrom([]string{".", "/", "..", "//", "hello", "line1\nline2"}),
			rapid.StringMatching(`[^\x00]{1,40}`),
		).Draw(rt, "text")
		payload, err := json.Marshal(map[string]string{"text": text})
		if err != nil {
			rt.Fatalf("marshal: %v", err)
		}
		prefix := ""
		if rapid.Bool().Draw(rt, "bom") {
			prefix = "\xef\xbb\xbf"
		}
		if got := unwrapCindyMessageContent(prefix + string(payload)); got != text {
			rt.Fatalf("unwrapCindyMessageContent(%q) = %q, want %q", prefix+string(payload), got, text)
		}

		// Property 2: Valid epoch seconds (1..99_999_999_999) and milliseconds (100_000_000_000..maxCindyEpochMs)
		// parse identically whether encoded as JSON number or numeric string.
		if rapid.Bool().Draw(rt, "seconds") {
			sec := rapid.Int64Range(1, 99_999_999_999).Draw(rt, "sec")
			wantMs := sec * 1000
			numRaw := json.RawMessage(strconv.FormatInt(sec, 10))
			strRaw, _ := json.Marshal(strconv.FormatInt(sec, 10))
			tNum, msNum := parseCindyTime(numRaw, 0)
			tStr, msStr := parseCindyTime(strRaw, 0)
			if msNum != wantMs || msStr != wantMs || !tNum.Equal(tStr) {
				rt.Fatalf("sec=%d: num=(%v,%d) str=(%v,%d) want=%d", sec, tNum, msNum, tStr, msStr, wantMs)
			}
		} else {
			ms := rapid.Int64Range(100_000_000_000, 8_640_000_000_000_000).Draw(rt, "ms")
			numRaw := json.RawMessage(strconv.FormatInt(ms, 10))
			strRaw, _ := json.Marshal(strconv.FormatInt(ms, 10))
			tNum, msNum := parseCindyTime(numRaw, 0)
			tStr, msStr := parseCindyTime(strRaw, 0)
			if msNum != ms || msStr != ms || !tNum.Equal(tStr) {
				rt.Fatalf("ms=%d: num=(%v,%d) str=(%v,%d)", ms, tNum, msNum, tStr, msStr)
			}
		}
	})
}
