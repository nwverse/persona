package daemonalert

import (
	"testing"
	"time"
)

func TestReserveRefusalsNeverAmplifyWindows(t *testing.T) {
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	var b Book
	for i := 0; i < PairMax; i++ {
		if _, _, limited := b.Reserve("noisy", "target", now); limited {
			t.Fatalf("setup reservation %d limited", i)
		}
	}
	for i := 0; i < 12; i++ {
		if _, _, limited := b.Reserve("noisy", "target", now); !limited {
			t.Fatalf("rejected pair call %d was accepted", i)
		}
	}
	b.mu.Lock()
	globalLen, pairLen := len(b.global), len(b.pair[pairKey{"noisy", "target"}])
	b.mu.Unlock()
	if globalLen != PairMax || pairLen != PairMax {
		t.Fatalf("rejected calls amplified windows: global=%d pair=%d, want %d", globalLen, pairLen, PairMax)
	}

	var global Book
	for i := 0; i < GlobalMax; i++ {
		if _, _, limited := global.Reserve("source", "target-"+string(rune('a'+i)), now); limited {
			t.Fatalf("global setup %d limited", i)
		}
	}
	for i := 0; i < 8; i++ {
		if _, _, limited := global.Reserve("fresh", "fresh-target", now); !limited {
			t.Fatalf("global overflow call %d was accepted", i)
		}
	}
	global.mu.Lock()
	_, pairPresent := global.pair[pairKey{"fresh", "fresh-target"}]
	globalLen = len(global.global)
	global.mu.Unlock()
	if globalLen != GlobalMax || pairPresent {
		t.Fatalf("global refusal changed state: global=%d freshPairPresent=%v", globalLen, pairPresent)
	}
}

func TestReserveReapsExpiredPairKeys(t *testing.T) {
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	var b Book
	old := pairKey{source: "old", target: "old-target"}
	if _, _, limited := b.Reserve(old.source, old.target, now); limited {
		t.Fatal("setup limited")
	}
	later := now.Add(RateWindow + time.Second)
	if _, _, limited := b.Reserve("new", "new-target", later); limited {
		t.Fatal("new reservation limited after expiry")
	}
	b.mu.Lock()
	_, oldPresent := b.pair[old]
	newLen := len(b.pair[pairKey{"new", "new-target"}])
	b.mu.Unlock()
	if oldPresent || newLen != 1 || len(b.pair) != 1 {
		t.Fatalf("expired pair key survived: old=%v newLen=%d map=%d", oldPresent, newLen, len(b.pair))
	}
}
