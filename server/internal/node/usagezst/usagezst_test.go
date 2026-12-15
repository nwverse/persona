package usagezst_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/nwverse/persona/server/internal/node/usagezst"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

func encodeZst(t testing.TB, raw string) []byte {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	return enc.EncodeAll([]byte(raw), nil)
}

func scanLines(r io.Reader, fn func([]byte) bool) int64 {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	var total int64
	for sc.Scan() {
		b := sc.Bytes()
		total += int64(len(b)) + 1
		if !fn(bytes.TrimSpace(b)) {
			break
		}
	}
	return total
}

func TestReadHeadAndHeadCwdStepBounded(t *testing.T) {
	dir := t.TempDir()
	ts := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	workDir := "/work/step-bounded"
	body := fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"instructions":%q,"cwd":%q}}`+"\n",
		ts.Format(time.RFC3339Nano), strings.Repeat("p", 80<<10), workDir)
	p := filepath.Join(dir, "rollout-head.jsonl.zst")
	if err := os.WriteFile(p, encodeZst(t, body), 0o600); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64<<10)
	gotTS, gotCwd := usagezst.ReadHead(context.Background(), p, os.Open, buf, nil, nil)
	if !gotTS.Equal(ts) {
		t.Fatalf("ReadHead ts = %v, want %v", gotTS, ts)
	}
	if gotCwd != "" {
		t.Fatalf("expected cwd past 64 KiB head to be empty, got %q", gotCwd)
	}
	if cwd := usagezst.HeadCwd(p, os.Open, 256<<10); cwd != workDir {
		t.Fatalf("HeadCwd = %q, want %q", cwd, workDir)
	}
}

func TestBackfillStateSinglePassAndBudgetFallback(t *testing.T) {
	dir := t.TempDir()
	w1 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	w2 := w1.Add(7 * 24 * time.Hour)
	w3 := w2.Add(7 * 24 * time.Hour)
	horizon := w3.Add(7 * 24 * time.Hour)

	var sb strings.Builder
	fmt.Fprintf(&sb, `{"timestamp":%q,"type":"turn_context","payload":{"model":"gpt-6-codex"}}`+"\n", w1.Add(time.Hour).Format(time.RFC3339Nano))
	for i, at := range []time.Time{w1.Add(time.Hour), w2.Add(time.Hour), w3.Add(time.Hour)} {
		fmt.Fprintf(&sb, `{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":%d},`+
			`"last_token_usage":{"input_tokens":100,"cached_input_tokens":50,"output_tokens":%d}}}}`+"\n",
			at.Format(time.RFC3339Nano), (i+1)*1000, (i+1)*10)
	}
	p := filepath.Join(dir, "rollout-multi.jsonl.zst")
	raw := encodeZst(t, sb.String())
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}

	var opens atomic.Int64
	open := func(name string) (*os.File, error) {
		opens.Add(1)
		return os.Open(name)
	}
	budget := usagezst.NewBackfillBudget(100)
	state := usagezst.NewBackfillState(budget)
	var outputs []int64
	for _, span := range [][2]time.Time{{w1, w2}, {w2, w3}, {w3, horizon}} {
		parser := tokenuse.CodexParser(tokenuse.Codex)
		if _, err := state.ScanSlice(context.Background(), p, st.Size(), open, nil, scanLines, parser.Line, func(r tokenuse.Record) {
			if !r.Time.Before(span[0]) && r.Time.Before(span[1]) {
				outputs = append(outputs, r.Tokens.Output)
			}
		}, span[0], span[1], horizon, 50); err != nil {
			t.Fatal(err)
		}
	}
	if opens.Load() != 1 {
		t.Fatalf("opens across 3 weeks = %d, want 1", opens.Load())
	}
	if len(outputs) != 3 || outputs[0] != 10 || outputs[1] != 20 || outputs[2] != 30 {
		t.Fatalf("outputs = %v, want [10 20 30]", outputs)
	}
	if budget.Used() != 0 {
		t.Fatalf("budget.Used() after draining all weeks = %d, want 0", budget.Used())
	}
}

func TestWindowCapDecompressionLimitAndPoolRecovery(t *testing.T) {
	dir := t.TempDir()
	// Valid RFC 8878 frame requesting a 64 MiB window (> MaxWindow 32 MiB).
	bigWindow := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x80, 0x01, 0x00, 0x00}
	bigPath := filepath.Join(dir, "rollout-big-window.jsonl.zst")
	if err := os.WriteFile(bigPath, bigWindow, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	r, closeR, err := usagezst.OpenFile(f)
	if err != nil {
		f.Close()
		t.Fatalf("OpenFile: %v", err)
	}
	_, readErr := io.ReadAll(r)
	closeR()
	f.Close()
	if !errors.Is(readErr, zstd.ErrWindowSizeExceeded) && !errors.Is(readErr, zstd.ErrDecoderSizeExceeded) {
		t.Fatalf("oversized window err = %v, want ErrWindowSizeExceeded or ErrDecoderSizeExceeded", readErr)
	}

	// Decompression bomb hits ErrLimitExceeded and does NOT mark BackfillState scanned.
	t.Cleanup(usagezst.SetLimitsForTest(16<<10, 2, 0))
	var bomb strings.Builder
	line := `{"timestamp":"2026-02-03T04:05:06Z","type":"response_item","payload":{"text":"` + strings.Repeat("x", 2000) + `"}}` + "\n"
	for bomb.Len() < 128<<10 {
		bomb.WriteString(line)
	}
	bombPath := filepath.Join(dir, "rollout-bomb.jsonl.zst")
	if err := os.WriteFile(bombPath, encodeZst(t, bomb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(bombPath)
	state := usagezst.NewBackfillState(usagezst.NewBackfillBudget(10))
	start := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(7 * 24 * time.Hour)
	parser := tokenuse.CodexParser(tokenuse.Codex)
	if _, err := state.ScanSlice(context.Background(), bombPath, st.Size(), os.Open, nil, scanLines, parser.Line, func(tokenuse.Record) {}, start, end, end, 50); !errors.Is(err, usagezst.ErrLimitExceeded) {
		t.Fatalf("bomb ScanSlice err = %v, want ErrLimitExceeded", err)
	}
	if state.Scanned() {
		t.Fatal("bomb ScanSlice marked state scanned")
	}

	// Pool recovers cleanly for a valid .jsonl.zst immediately afterwards.
	validPath := filepath.Join(dir, "rollout-ok.jsonl.zst")
	validLine := `{"timestamp":"2026-02-03T04:05:06Z","type":"session_meta","payload":{"cwd":"/work/ok"}}` + "\n"
	if err := os.WriteFile(validPath, encodeZst(t, validLine), 0o600); err != nil {
		t.Fatal(err)
	}
	if cwd := usagezst.HeadCwd(validPath, os.Open, 64<<10); cwd != "/work/ok" {
		t.Fatalf("HeadCwd after errors = %q, want /work/ok", cwd)
	}
}
