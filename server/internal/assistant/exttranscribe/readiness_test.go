package exttranscribe

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
)

var usableInfo = extwire.TranscriptionInfo{Protocol: 1, Features: []string{extwire.TranscriptionLive, extwire.TranscriptionReplay}}

// readinessFixture is a Readiness with the contribution it asks, the owner's choice, and how often pages were told.
type readinessFixture struct {
	c      Readiness
	trans  *fakeTranscribers
	mu     sync.Mutex
	choice Choice
	unread bool
	none   bool
	told   int
}

func newReadinessFixture() *readinessFixture {
	return &readinessFixture{trans: &fakeTranscribers{info: usableInfo}, choice: Choice{Key: "|", Chosen: true}}
}

func (f *readinessFixture) asker() Asker {
	return Asker{
		Transcribers: func() Transcribers {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.none {
				return nil
			}
			return f.trans
		},
		Choice: func(context.Context) (Choice, bool) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.choice, !f.unread
		},
		Timeout: testInfoTimeout,
		Announce: func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.told++
		},
	}
}

func (f *readinessFixture) set(info extwire.TranscriptionInfo, err error) {
	f.trans.mu.Lock()
	f.trans.info, f.trans.infoErr = info, err
	f.trans.mu.Unlock()
}

func (f *readinessFixture) asks() int {
	f.trans.mu.Lock()
	defer f.trans.mu.Unlock()
	return len(f.trans.asked)
}

func (f *readinessFixture) announced() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.told
}

// pass moves a synctest bubble's clock on by d and lets everything due by then run.
func pass(d time.Duration) {
	<-time.After(d)
	synctest.Wait()
}

func TestReadinessTakesOnlyAContributionThatTranscribesLive(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*readinessFixture)
		want bool
	}{
		{"usable", func(*readinessFixture) {}, true},
		{"live without replay", func(f *readinessFixture) { f.trans.info.Features = []string{extwire.TranscriptionLive} }, true},
		{"unavailable", func(f *readinessFixture) { f.trans.infoErr = errors.New("offline") }, false},
		{"setup", func(f *readinessFixture) { f.trans.info.Setup = extwire.TSetupLiveUpstream }, false},
		{"protocol", func(f *readinessFixture) { f.trans.info.Protocol = 2 }, false},
		{"no live", func(f *readinessFixture) { f.trans.info.Features = []string{extwire.TranscriptionReplay} }, false},
		{"another installation than the one named", func(f *readinessFixture) { f.choice.Chosen = false }, false},
		{"settings unread", func(f *readinessFixture) { f.unread = true }, false},
		{"no transcribers", func(f *readinessFixture) { f.none = true }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReadinessFixture()
			tc.set(f)
			if got := f.c.Refresh(t.Context(), f.asker()); got != tc.want || f.c.Cached() != tc.want {
				t.Fatalf("ready = %v, cached %v, want %v", got, f.c.Cached(), tc.want)
			}
		})
	}
}

// The answer stands for readinessFresh, whichever it is; a change of the registry has it asked again at once.
func TestReadinessAnswerStands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newReadinessFixture()
		check := func(when string, want bool, asks int) {
			t.Helper()
			if got := f.c.Refresh(t.Context(), f.asker()); got != want || f.asks() != asks {
				t.Fatalf("%s: ready = %v after %d asks, want %v after %d", when, got, f.asks(), want, asks)
			}
		}
		check("first", true, 1)
		f.set(usableInfo, errors.New("offline"))
		pass(readinessFresh - time.Second)
		check("still fresh", true, 1)
		f.c.Changed()
		if !f.c.Cached() {
			t.Fatal("the answer did not stand until it was asked again")
		}
		check("changed", false, 2)
		f.set(usableInfo, nil)
		check("fresh again", false, 2)
		pass(readinessFresh)
		check("expired", true, 3)
		f.c.Choose("|")
		check("the same choice", true, 3)
		f.c.Reset()
		if f.c.Cached() {
			t.Fatal("the answer outlived the transcribers it was of")
		}
		check("other transcribers", true, 4)
	})
}

// An ask of the choice before never answers for the one after.
func TestReadinessDiscardsTheOldChoicesAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newReadinessFixture()
		release := make(chan struct{})
		f.trans.answer = func(ref string) (extwire.TranscriptionInfo, error) {
			if ref != "" {
				return extwire.TranscriptionInfo{}, errors.New("offline")
			}
			<-release
			return usableInfo, nil
		}
		go f.c.Refresh(t.Context(), f.asker())
		synctest.Wait()
		f.mu.Lock()
		f.choice = Choice{Key: "example/text|", Ref: "example/text", Chosen: true}
		f.mu.Unlock()
		f.c.Choose("example/text|")
		waited := make(chan bool, 1)
		go func() { waited <- f.c.Await(t.Context(), f.asker()) }()
		synctest.Wait()
		if len(waited) != 0 || f.c.Cached() {
			t.Fatal("the choice after has an answer before it was asked")
		}
		close(release)
		if <-waited {
			t.Fatal("the old choice's answer was published")
		}
		if got := f.trans.asked; !slices.Equal(got, []string{"", "example/text"}) {
			t.Fatalf("asked %q", got)
		}
	})
}

// What changes during an ask is asked again: the answer in flight may be from before it.
func TestReadinessAsksAgainAfterAChangeDuringAnAsk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newReadinessFixture()
		release := make(chan struct{})
		f.trans.answer = func(string) (extwire.TranscriptionInfo, error) {
			if f.asks() > 1 {
				return usableInfo, nil
			}
			<-release
			return extwire.TranscriptionInfo{}, errors.New("starting") // as it was when the ask began
		}
		done := make(chan bool, 1)
		go func() { done <- f.c.Refresh(t.Context(), f.asker()) }()
		synctest.Wait()
		f.c.Changed()
		close(release)
		if !<-done || f.asks() != 2 {
			t.Fatalf("ready = %v after %d asks", f.c.Cached(), f.asks())
		}
	})
}

// An ask given up is not an answer.
func TestReadinessPublishesNothingOnceItsContextEnds(t *testing.T) {
	f := newReadinessFixture()
	if !f.c.Refresh(t.Context(), f.asker()) {
		t.Fatal("not ready")
	}
	ctx, cancel := context.WithCancel(t.Context())
	f.trans.answer = func(string) (extwire.TranscriptionInfo, error) {
		cancel()
		return extwire.TranscriptionInfo{}, ctx.Err()
	}
	f.c.Changed()
	if !f.c.Refresh(ctx, f.asker()) || f.announced() != 1 {
		t.Fatalf("ready = %v, told %d times", f.c.Cached(), f.announced())
	}
}

// Several pages open at once make one ask, and no other for readinessFresh.
func TestReadinessLooksOfManyPagesAskOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newReadinessFixture()
		release := make(chan struct{})
		f.trans.answer = func(string) (extwire.TranscriptionInfo, error) {
			<-release
			return usableInfo, nil
		}
		look := func(when string, asks int) {
			t.Helper()
			for range 5 {
				go f.c.Look(t.Context(), f.asker())
			}
			synctest.Wait()
			if f.asks() != asks {
				t.Fatalf("%s: %d asks, want %d", when, f.asks(), asks)
			}
		}
		look("together", 1)
		look("while the ask is in flight", 1)
		close(release)
		look("once it is answered", 1)
		pass(readinessFresh - time.Second)
		look("within 30 seconds", 1)
		pass(time.Second)
		look("after 30 seconds", 2)
	})
}

// How often the contribution is asked with nobody looking, and that a page left open learns of a change.
func TestReadinessLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newReadinessFixture()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); f.c.Loop(ctx, f.asker()) }()
		check := func(when string, wait time.Duration, ready bool, asks, told int) {
			t.Helper()
			pass(wait)
			if f.c.Cached() != ready || f.asks() != asks || f.announced() != told {
				t.Fatalf("%s: ready = %v, %d asks, told %d times; want %v, %d, %d", when, f.c.Cached(), f.asks(), f.announced(), ready, asks, told)
			}
		}
		check("at the start", 0, true, 1, 1)
		check("an hour with nobody looking", time.Hour, true, 7, 1) // once in ten minutes
		f.set(usableInfo, errors.New("offline"))
		f.c.Look(ctx, f.asker()) // fresh: the loop has just asked
		check("the service broke", 0, true, 7, 1)
		pass(readinessFresh)
		if !f.c.Look(ctx, f.asker()) {
			t.Fatal("a look waited for the answer")
		}
		check("a look at an answer that is not fresh", 0, false, 8, 2)
		// Broken, it is asked after 30 seconds, then after as long as it has been broken.
		check("broken for 30 seconds", readinessFresh, false, 9, 2)
		check("broken for a minute", readinessFresh, false, 10, 2)
		check("broken for two minutes", time.Minute, false, 11, 2)
		f.set(usableInfo, nil)
		check("not asked yet", 2*time.Minute-time.Second, false, 11, 2)
		check("it came back", time.Second, true, 12, 3)
		f.c.Changed()
		check("the extensions changed", 0, true, 13, 3)
		cancel()
		<-done
	})
}

// A service that never answers is asked at most every ten minutes.
func TestReadinessLoopOfAServiceNeverSetUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newReadinessFixture()
		f.trans.info.Setup = extwire.TSetupLiveUpstream
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); f.c.Loop(ctx, f.asker()) }()
		pass(time.Hour)
		first := f.asks()
		pass(24 * time.Hour)
		if day := f.asks() - first; first > 12 || day != 144 || f.announced() != 0 {
			t.Fatalf("%d asks in the first hour, %d in the next day, told %d times", first, day, f.announced())
		}
		cancel()
		<-done
	})
}
