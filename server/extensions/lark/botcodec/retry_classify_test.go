package botcodec

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"pgregory.net/rapid"
)

func TestSanitizeEmojiTypeAndInvalidEmojiTypeMessage(t *testing.T) {
	if got := SanitizeEmojiType("  thumbsup\r\ninjected\x00\u2028\u2029  "); got != "thumbsupinjected" {
		t.Fatalf("SanitizeEmojiType = %q, want %q", got, "thumbsupinjected")
	}
	for _, raw := range []string{"", "   ", "\r\n\t\x00\u2028\u2029"} {
		if got := SanitizeEmojiType(raw); got != "" {
			t.Fatalf("SanitizeEmojiType(%q) = %q, want empty", raw, got)
		}
		msg := InvalidEmojiTypeMessage(raw)
		if !strings.Contains(msg, "empty") || !strings.Contains(msg, "case-sensitive") || !strings.Contains(msg, "THUMBSUP") {
			t.Fatalf("InvalidEmojiTypeMessage(%q) = %q", raw, msg)
		}
	}
	msg := InvalidEmojiTypeMessage("thumbsup\r\n")
	if !strings.Contains(msg, `"thumbsup"`) || !strings.Contains(msg, "case-sensitive") || !strings.Contains(msg, "THUMBSUP") {
		t.Fatalf("InvalidEmojiTypeMessage(thumbsup) = %q", msg)
	}
	long := strings.Repeat("中", MaxEmojiTypeRunes+20)
	clipped := SanitizeEmojiType(long)
	if !utf8.ValidString(clipped) || utf8.RuneCountInString(clipped) != MaxEmojiTypeRunes {
		t.Fatalf("clipped len=%d valid=%v", utf8.RuneCountInString(clipped), utf8.ValidString(clipped))
	}
}

func TestRapidSanitizeEmojiTypeAndTruncateUTF8Bytes(t *testing.T) {
	controlPieces := []string{"\r", "\n", "\r\n", "\t", "\x00", "\x07", "\x1f", "\x7f", "\u0085", "\u2028", "\u2029"}
	normalPieces := []string{"a", "Z", "_", "0", " ", "👍", "中", "\"", "\\", "THUMBSUP", "thumbsup"}

	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(0, 300).Draw(rt, "count")
		var sb strings.Builder
		for i := range count {
			if rapid.Bool().Draw(rt, fmt.Sprintf("ctrl_%d", i)) {
				sb.WriteString(rapid.SampledFrom(controlPieces).Draw(rt, fmt.Sprintf("c_%d", i)))
			} else {
				sb.WriteString(rapid.SampledFrom(normalPieces).Draw(rt, fmt.Sprintf("n_%d", i)))
			}
		}
		if rapid.Bool().Draw(rt, "badUTF8") {
			sb.WriteString("\xff\xfe")
		}
		raw := sb.String()

		got := SanitizeEmojiType(raw)
		if !utf8.ValidString(got) {
			rt.Fatalf("SanitizeEmojiType invalid UTF-8: %q", got)
		}
		if n := utf8.RuneCountInString(got); n > MaxEmojiTypeRunes {
			rt.Fatalf("SanitizeEmojiType rune count %d > %d", n, MaxEmojiTypeRunes)
		}
		if got != strings.TrimSpace(got) {
			rt.Fatalf("SanitizeEmojiType untrimmed whitespace: %q", got)
		}
		for _, r := range got {
			if r < 0x20 || r == 0x7f || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
				rt.Fatalf("SanitizeEmojiType retained control rune %U in %q", r, got)
			}
		}

		msg := InvalidEmojiTypeMessage(raw)
		if !utf8.ValidString(msg) || !strings.Contains(msg, "case-sensitive") || !strings.Contains(msg, "THUMBSUP") {
			rt.Fatalf("InvalidEmojiTypeMessage invalid: %q", msg)
		}

		// Valid UTF-8 input stays valid UTF-8 and <= limit bytes when truncated.
		validSrc := strings.ToValidUTF8(raw, "")
		limit := rapid.IntRange(-5, len(validSrc)+16).Draw(rt, "limit")
		trunc := TruncateUTF8Bytes(validSrc, limit)
		if limit <= 0 {
			if trunc != "" {
				rt.Fatalf("TruncateUTF8Bytes(s, %d) = %q, want empty", limit, trunc)
			}
			return
		}
		if len(trunc) > limit || !utf8.ValidString(trunc) || !strings.HasPrefix(validSrc, trunc) {
			rt.Fatalf("TruncateUTF8Bytes invalid for limit=%d: len=%d valid=%v", limit, len(trunc), utf8.ValidString(trunc))
		}
	})
}

type codedError int

func (e codedError) Error() string { return fmt.Sprintf("feishu code %d", int(e)) }

func TestCardKitCallWithSeqRetry(t *testing.T) {
	errCode := func(err error) int {
		var ce codedError
		if errors.As(err, &ce) {
			return int(ce)
		}
		return 0
	}

	t.Run("retries_once_on_200810_and_300317", func(t *testing.T) {
		for _, code := range []int{200810, 300317} {
			var seq int64
			var seen []int64
			err := CardKitCallWithSeqRetry(
				context.Background(),
				func() int64 { seq = NextCardKitSeq(seq, 100); return seq },
				func(s int64) error {
					seen = append(seen, s)
					if len(seen) == 1 {
						return codedError(code)
					}
					return nil
				},
				errCode,
			)
			if err != nil || len(seen) != 2 || seen[1] <= seen[0] {
				t.Fatalf("code=%d err=%v seen=%v, want nil with 2 strictly increasing seqs", code, err, seen)
			}
		}
	})

	t.Run("double_conflict_stops_at_two_attempts", func(t *testing.T) {
		var seq int64
		var calls int
		err := CardKitCallWithSeqRetry(
			context.Background(),
			func() int64 { seq = NextCardKitSeq(seq, 10); return seq },
			func(int64) error {
				calls++
				return codedError(300317)
			},
			errCode,
		)
		if errCode(err) != 300317 || calls != 2 {
			t.Fatalf("err=%v calls=%d, want 300317 with 2 calls", err, calls)
		}
	})

	t.Run("non_sequence_error_passes_through_without_retry", func(t *testing.T) {
		var seq int64
		var calls int
		want := codedError(300309)
		err := CardKitCallWithSeqRetry(
			context.Background(),
			func() int64 { seq = NextCardKitSeq(seq, 10); return seq },
			func(int64) error {
				calls++
				return want
			},
			errCode,
		)
		if !errors.Is(err, want) || calls != 1 {
			t.Fatalf("err=%v calls=%d, want %v with 1 call", err, calls, want)
		}
	})

	t.Run("canceled_context_does_not_retry", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var seq int64
		var calls int
		err := CardKitCallWithSeqRetry(
			ctx,
			func() int64 { seq = NextCardKitSeq(seq, 10); return seq },
			func(int64) error {
				calls++
				cancel()
				return codedError(200810)
			},
			errCode,
		)
		if errCode(err) != 200810 || calls != 1 {
			t.Fatalf("err=%v calls=%d, want 200810 with 1 call", err, calls)
		}
	})
}

func TestRapidCardKitCallWithSeqRetry(t *testing.T) {
	codes := []int{0, 200810, 300317, 300309, 99991400, 99991500, 230031}
	errCode := func(err error) int {
		var ce codedError
		if errors.As(err, &ce) {
			return int(ce)
		}
		return 0
	}

	rapid.Check(t, func(rt *rapid.T) {
		first := rapid.SampledFrom(codes).Draw(rt, "first")
		second := rapid.SampledFrom(codes).Draw(rt, "second")
		cancelAfterFirst := rapid.Bool().Draw(rt, "cancelAfterFirst")

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var seq int64
		var seen []int64
		err := CardKitCallWithSeqRetry(
			ctx,
			func() int64 {
				nowMS := rapid.Int64Range(-10, 50).Draw(rt, fmt.Sprintf("now_%d", len(seen)))
				seq = NextCardKitSeq(seq, nowMS)
				return seq
			},
			func(s int64) error {
				seen = append(seen, s)
				c := first
				if len(seen) > 1 {
					c = second
				} else if cancelAfterFirst {
					cancel()
				}
				if c == 0 {
					return nil
				}
				return codedError(c)
			},
			errCode,
		)

		wantRetry := CardKitSequenceCode(first) && !cancelAfterFirst
		wantCalls := 1
		if wantRetry {
			wantCalls = 2
		}
		if len(seen) != wantCalls {
			rt.Fatalf("first=%d second=%d cancel=%v: calls=%d, want %d", first, second, cancelAfterFirst, len(seen), wantCalls)
		}
		if len(seen) == 2 && seen[1] <= seen[0] {
			rt.Fatalf("sequences not strictly increasing: %v", seen)
		}
		wantCode := first
		if wantRetry {
			wantCode = second
		}
		if errCode(err) != wantCode {
			rt.Fatalf("got code %d, want %d (err=%v)", errCode(err), wantCode, err)
		}
	})
}
