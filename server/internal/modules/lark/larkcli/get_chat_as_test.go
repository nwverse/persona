package larkcli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeFakeGetChatCLI(t *testing.T, logPath string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-lark-cli.sh")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "` + logPath + `"
chat=""
ident=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "--chat-id" ]; then chat="$arg"; fi
  if [ "$prev" = "--as" ]; then ident="$arg"; fi
  prev="$arg"
done
case "$ident:$chat" in
  bot:oc_example_not_in_chat)
    printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
    exit 1
    ;;
  bot:oc_example_transient)
    printf '%s\n' '{"error":{"type":"rate_limit","subtype":"rate_limited","message":"slow down"}}' >&2
    exit 4
    ;;
  *)
    printf '{"ok":true,"data":{"chat_id":"%s","name":"Example %s","chat_mode":"group","chat_type":"group"}}\n' "$chat" "$ident"
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestGetChatAsValidationClassificationAndBoundedCache(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "cli.log")
	bin := writeFakeGetChatCLI(t, logPath)

	var mu sync.Mutex
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	r := New(Config{
		Bin:     bin,
		Profile: "example",
		Timeout: 2 * time.Second,
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
	})

	// Rejects invalid identities without spawning CLI.
	for _, bad := range []string{"", "admin", "owner", "bot "} {
		if _, err := r.GetChatAs(context.Background(), bad, "oc_example_group"); !errors.Is(err, ErrInvalidIdentity) {
			t.Fatalf("GetChatAs(%q) err = %v, want ErrInvalidIdentity", bad, err)
		}
	}
	if _, err := r.GetChatAs(context.Background(), "bot", " "); err == nil {
		t.Fatal("expected error for blank chat_id")
	}

	// Success is cached within TTL and keyed by identity.
	chat, err := r.GetChatAs(context.Background(), "bot", "oc_example_group")
	if err != nil || chat.Name != "Example bot" || chat.ChatID != "oc_example_group" {
		t.Fatalf("GetChatAs(bot) = %+v, err=%v", chat, err)
	}
	chat2, err := r.GetChatAs(context.Background(), "bot", "oc_example_group")
	if err != nil || chat2.Name != "Example bot" {
		t.Fatalf("cached GetChatAs(bot) = %+v, err=%v", chat2, err)
	}
	userChat, err := r.GetChatAs(context.Background(), "user", "oc_example_group")
	if err != nil || userChat.Name != "Example user" {
		t.Fatalf("GetChatAs(user) = %+v, err=%v", userChat, err)
	}

	lines := func() int {
		b, err := os.ReadFile(logPath)
		if err != nil {
			return 0
		}
		trimmed := strings.TrimSpace(string(b))
		if trimmed == "" {
			return 0
		}
		return len(strings.Split(trimmed, "\n"))
	}
	if got := lines(); got != 2 {
		t.Fatalf("cli invocations = %d, want 2 (1 bot + 1 user, cached hit)", got)
	}

	// KindBotNotInChat is classified and cached within TTL.
	_, err = r.GetChatAs(context.Background(), "bot", "oc_example_not_in_chat")
	if KindOf(err) != KindBotNotInChat {
		t.Fatalf("GetChatAs(not in chat) kind = %v, err=%v, want KindBotNotInChat", KindOf(err), err)
	}
	_, err = r.GetChatAs(context.Background(), "bot", "oc_example_not_in_chat")
	if KindOf(err) != KindBotNotInChat {
		t.Fatalf("cached GetChatAs(not in chat) kind = %v, err=%v", KindOf(err), err)
	}
	if got := lines(); got != 3 {
		t.Fatalf("cli invocations after cached bot_not_in_chat = %d, want 3", got)
	}

	// Transient errors (rate_limited) are NOT cached.
	_, err = r.GetChatAs(context.Background(), "bot", "oc_example_transient")
	if KindOf(err) != KindRateLimited {
		t.Fatalf("GetChatAs(transient) kind = %v, err=%v", KindOf(err), err)
	}
	_, err = r.GetChatAs(context.Background(), "bot", "oc_example_transient")
	if KindOf(err) != KindRateLimited {
		t.Fatalf("second GetChatAs(transient) kind = %v, err=%v", KindOf(err), err)
	}
	if got := lines(); got != 5 {
		t.Fatalf("transient error must not be cached: invocations = %d, want 5", got)
	}

	// Advancing past TTL expires the cached entry.
	mu.Lock()
	now = now.Add(chatAsCacheTTL + time.Second)
	mu.Unlock()
	if _, err := r.GetChatAs(context.Background(), "bot", "oc_example_group"); err != nil {
		t.Fatal(err)
	}
	if got := lines(); got != 6 {
		t.Fatalf("expired entry should re-fetch: invocations = %d, want 6", got)
	}

	// invalidateAuth clears cached entries immediately.
	r.invalidateAuth()
	if _, err := r.GetChatAs(context.Background(), "bot", "oc_example_group"); err != nil {
		t.Fatal(err)
	}
	if got := lines(); got != 7 {
		t.Fatalf("invalidated entry should re-fetch: invocations = %d, want 7", got)
	}

	// Bounded cache evicts oldest entries at chatAsCacheLimit.
	r.cache.mu.Lock()
	gen := r.cache.authGen
	r.cache.mu.Unlock()
	base := time.Date(2026, 11, 30, 13, 0, 0, 0, time.UTC)
	for i := 0; i < chatAsCacheLimit+25; i++ {
		r.storeChatAs(fmt.Sprintf("example\x00bot\x00oc_example_%03d", i), gen, Chat{ChatID: fmt.Sprintf("oc_example_%03d", i)}, nil, base.Add(time.Duration(i)*time.Millisecond))
	}
	r.cache.mu.Lock()
	size := len(r.cache.chatAs)
	r.cache.mu.Unlock()
	if size > chatAsCacheLimit {
		t.Fatalf("chatAs cache grew to %d, want <= %d", size, chatAsCacheLimit)
	}
}
