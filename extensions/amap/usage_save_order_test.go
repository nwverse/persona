package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func readPersistedUsage(t *testing.T, path string) usage {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read usage file: %v", err)
	}
	var got usage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal usage file: %v", err)
	}
	return got
}

func TestUsageSaveNeverOverwritesNewerSnapshot(t *testing.T) {
	const (
		rounds     = 6
		concurrent = 24
	)
	for round := range rounds {
		dir := filepath.Join(t.TempDir(), "data")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		clock := newClock()
		c := newClient(testKey, dir, func(string, ...any) {})
		c.now = clock.now
		c.load()

		until := nextMidnight(clock.now())
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range concurrent {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				c.count(groupSearch)
				if idx == concurrent/2 {
					c.block(groupSearch, until, "DAILY_QUERY_OVER_LIMIT")
				}
			}(i)
		}
		close(start)
		wg.Wait()

		got := readPersistedUsage(t, c.file)
		if got.Counts[groupSearch] != concurrent {
			t.Fatalf("round %d: persisted search count = %d, want %d (older snapshot overwrote newer write)",
				round, got.Counts[groupSearch], concurrent)
		}
		if gotUntil, ok := got.Blocked[groupSearch]; !ok || !gotUntil.Equal(until) {
			t.Fatalf("round %d: persisted search quota block = (%v, %v), want %v",
				round, gotUntil, ok, until)
		}
	}
}

func TestUsageSaveOlderGenerationCannotClobberNewerClient(t *testing.T) {
	const rounds = 6
	keyA := strings.Repeat("a", 32)
	keyB := strings.Repeat("b", 32)

	for round := range rounds {
		dir := filepath.Join(t.TempDir(), "data")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		clock := newClock()
		a := newApp()
		a.probe = false
		a.logf = func(string, ...any) {}
		a.tune = func(c *client) {
			c.now = clock.now
		}
		initWith := func(key string) *client {
			in := &ext.Init{InitializeParams: wire.InitializeParams{
				Secrets: map[string]string{keySecret: key},
				Config:  json.RawMessage(`{}`),
				Extension: &wire.ExtensionInfo{
					DataDir: dir,
				},
			}}
			if _, err := a.init(context.Background(), in, nil); err != nil {
				t.Fatalf("round %d init: %v", round, err)
			}
			cl, _ := a.snapshot()
			return cl
		}

		oldCl := initWith(keyA)
		const oldWriters = 12
		start := make(chan struct{})
		var oldWG sync.WaitGroup
		for range oldWriters {
			oldWG.Add(1)
			go func() {
				defer oldWG.Done()
				<-start
				oldCl.count(groupSearch)
			}()
		}

		close(start)
		newCl := initWith(keyB)
		newCl.count(groupLBS)
		oldWG.Wait()

		got := readPersistedUsage(t, newCl.file)
		if got.Key != fingerprint(keyB) {
			t.Fatalf("round %d: persisted usage key = %q, want new generation %q (old generation clobbered disk)",
				round, got.Key, fingerprint(keyB))
		}
		if got.Counts[groupLBS] != 1 {
			t.Fatalf("round %d: persisted lbs count = %d, want 1", round, got.Counts[groupLBS])
		}
	}
}

func TestUsageSaveWithNilLogfDoesNotPanicOnError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permissions")
	}
	dir := filepath.Join(t.TempDir(), "locked")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c := &client{
		file: filepath.Join(dir, "usage.json"),
		logf: nil,
		now:  time.Now,
		usage: usage{
			Month:  "2026-12",
			Key:    "fingerprint",
			Counts: map[group]int{groupSearch: 1},
		},
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	c.save()
}
