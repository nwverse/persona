package exttranscribe

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/extwire"
)

var (
	usableInfo = extwire.TranscriptionInfo{Protocol: 1, Features: []string{extwire.TranscriptionLive, extwire.TranscriptionReplay}}
	errOffline = errors.New("offline")
	builtIn    = Choice{Key: "|", Chosen: true}
	another    = Choice{Key: "example/text|example@1", Ref: "example/text", Chosen: true}
)

// readinessFixture is a Ready with the contributions it asks, the owner's choices, the recording extension, and how often
// the pages were told.
type readinessFixture struct {
	r     Ready
	trans *fakeTranscribers

	mu        sync.Mutex
	choices   Choices
	unread    bool
	none      bool
	recording bool
	told      int
	onTell    func()
}

func newReadinessFixture() *readinessFixture {
	return &readinessFixture{trans: &fakeTranscribers{info: usableInfo}, choices: Choices{builtIn, builtIn}, recording: true}
}

func (f *readinessFixture) source() Source {
	return Source{
		Transcribers: func() Transcribers {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.none {
				return nil
			}
			return f.trans
		},
		Choices: func(context.Context) (Choices, bool) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.unread {
				return Choices{}, false
			}
			return f.choices, true
		},
		Recording: func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.recording
		},
		Timeout: testInfoTimeout,
		Tell: func() {
			f.mu.Lock()
			f.told++
			then := f.onTell
			f.mu.Unlock()
			if then != nil {
				then()
			}
		},
	}
}

func (f *readinessFixture) refresh(ctx context.Context) bool {
	return f.r.RefreshMeeting(ctx, f.source())
}

// read is a page's read of both answers.
func (f *readinessFixture) read(ctx context.Context) (meeting, dictation bool) {
	src := f.source()
	now, _ := src.Choices(ctx)
	return f.r.Read(ctx, src, now)
}

func (f *readinessFixture) set(info extwire.TranscriptionInfo, err error) {
	f.trans.mu.Lock()
	f.trans.info, f.trans.infoErr = info, err
	f.trans.mu.Unlock()
}

func (f *readinessFixture) choose(now Choices) {
	f.mu.Lock()
	f.choices = now
	f.mu.Unlock()
	f.r.Choose(now)
}

func (f *readinessFixture) record(on bool) {
	f.mu.Lock()
	f.recording = on
	f.mu.Unlock()
	f.r.Changed()
}

func (f *readinessFixture) asks() int {
	f.trans.mu.Lock()
	defer f.trans.mu.Unlock()
	return len(f.trans.asked)
}

func (f *readinessFixture) tells() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.told
}

// loop runs the loop in a synctest bubble until the test's body returns.
func (f *readinessFixture) loop(t *testing.T) (ctx context.Context, stop func()) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.r.Loop(ctx, f.source()) }()
	synctest.Wait()
	return ctx, func() { cancel(); <-done }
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
		{"unavailable", func(f *readinessFixture) { f.trans.infoErr = errOffline }, false},
		{"setup", func(f *readinessFixture) { f.trans.info.Setup = extwire.TSetupLiveUpstream }, false},
		{"protocol", func(f *readinessFixture) { f.trans.info.Protocol = 2 }, false},
		{"no live", func(f *readinessFixture) { f.trans.info.Features = []string{extwire.TranscriptionReplay} }, false},
		{"another installation than the one named", func(f *readinessFixture) { f.choices.Meetings.Chosen = false }, false},
		{"settings unread", func(f *readinessFixture) { f.unread = true }, false},
		{"no transcribers", func(f *readinessFixture) { f.none = true }, false},
		{"recording is off", func(f *readinessFixture) { f.recording = false }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReadinessFixture()
			tc.set(f)
			if got := f.refresh(t.Context()); got != tc.want || f.r.CachedMeeting(f.source()) != tc.want {
				t.Fatalf("ready = %v, want %v", got, tc.want)
			}
		})
	}
}

// Dictation needs no recording; a meeting does. Each has its own contribution's answer.
func TestReadinessOfMeetingsAndDictation(t *testing.T) {
	for _, recording := range []bool{false, true} {
		for _, own := range []bool{false, true} {
			t.Run(fmt.Sprintf("recording %v, dictation's own %v", recording, own), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					f := newReadinessFixture()
					f.recording = recording
					if own {
						f.choices.Dictation = another
					}
					ctx, stop := f.loop(t)
					defer stop()
					check := func(when string, meeting, dictation bool) {
						t.Helper()
						if m, d := f.read(ctx); m != meeting || d != dictation {
							t.Fatalf("%s: meeting %v, dictation %v; want %v, %v", when, m, d, meeting, dictation)
						}
					}
					check("usable", recording, true)
					f.trans.mu.Lock()
					f.trans.answer = func(ref string) (extwire.TranscriptionInfo, error) {
						if ref == "" {
							return extwire.TranscriptionInfo{}, errOffline
						}
						return usableInfo, nil
					}
					f.trans.mu.Unlock()
					f.r.Changed()
					synctest.Wait()
					check("the meetings' contribution broke", false, own)
				})
			})
		}
	}
}

// The answer stands for readinessFresh, whichever it is; a change has it asked again at once.
func TestReadinessAnswerStands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newReadinessFixture()
		check := func(when string, want bool, asks int) {
			t.Helper()
			if got := f.refresh(t.Context()); got != want || f.asks() != asks {
				t.Fatalf("%s: ready = %v after %d asks, want %v after %d", when, got, f.asks(), want, asks)
			}
		}
		check("first", true, 1)
		f.set(usableInfo, errOffline)
		pass(readinessFresh - time.Second)
		check("still fresh", true, 1)
		f.r.Changed()
		if !f.r.CachedMeeting(f.source()) {
			t.Fatal("the answer did not stand until it was asked again")
		}
		check("changed", false, 2)
		f.set(usableInfo, nil)
		check("fresh again", false, 2)
		pass(readinessFresh)
		check("expired", true, 3)
		f.r.Choose(f.choices)
		check("the same choice", true, 3)
		f.r.Reset()
		if f.r.CachedMeeting(f.source()) {
			t.Fatal("the answer outlived the transcribers it was of")
		}
		check("other transcribers", true, 4)
	})
}

// Dictation that names the meetings' contribution shares its answer. When the meetings' choice moves on, dictation's own is
// asked at once.
func TestReadinessWhenTheTwoChoicesPart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newReadinessFixture()
		f.choices = Choices{another, another}
		ctx, stop := f.loop(t)
		defer stop()
		if f.asks() != 1 {
			t.Fatalf("one contribution was asked %d times", f.asks())
		}
		f.choose(Choices{builtIn, another})
		synctest.Wait()
		if _, dictation := f.read(ctx); !dictation || f.asks() != 3 {
			t.Fatalf("dictation %v after %d asks", dictation, f.asks())
		}
	})
}

// An ask of the choice before never answers for the one after.
func TestReadinessDiscardsTheOldChoicesAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newReadinessFixture()
		release := make(chan struct{})
		f.trans.answer = func(ref string) (extwire.TranscriptionInfo, error) {
			if ref != "" {
				return extwire.TranscriptionInfo{}, errOffline
			}
			<-release
			return usableInfo, nil
		}
		go f.refresh(t.Context())
		synctest.Wait()
		f.choose(Choices{another, another})
		waited := make(chan bool, 1)
		go func() { waited <- f.r.AwaitMeeting(t.Context(), f.source()) }()
		synctest.Wait()
		if len(waited) != 0 || f.r.CachedMeeting(f.source()) {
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
		go func() { done <- f.refresh(t.Context()) }()
		synctest.Wait()
		f.r.Changed()
		close(release)
		if !<-done || f.asks() != 2 {
			t.Fatalf("not ready after %d asks", f.asks())
		}
	})
}

// An ask given up is not an answer.
func TestReadinessPublishesNothingOnceItsContextEnds(t *testing.T) {
	f := newReadinessFixture()
	if !f.refresh(t.Context()) {
		t.Fatal("not ready")
	}
	ctx, cancel := context.WithCancel(t.Context())
	f.trans.answer = func(string) (extwire.TranscriptionInfo, error) {
		cancel()
		return extwire.TranscriptionInfo{}, ctx.Err()
	}
	f.r.Changed()
	if !f.refresh(ctx) {
		t.Fatal("an ask given up was published")
	}
}

// Several pages open at once make one ask, and no other for readinessFresh. A read of an old answer has the new one, unless
// the contribution takes long: then it waits readinessWait.
func TestReadinessReadsOfManyPagesAskOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newReadinessFixture()
		f.choices.Dictation = another
		release := make(chan struct{})
		f.trans.answer = func(string) (extwire.TranscriptionInfo, error) {
			<-release
			return usableInfo, nil
		}
		read := func(when string, asks int, atMost time.Duration) {
			t.Helper()
			begun := time.Now()
			var pages sync.WaitGroup
			for range 5 {
				pages.Go(func() { f.read(t.Context()) })
			}
			pages.Wait()
			if took := time.Since(begun); f.asks() != asks || took > atMost {
				t.Fatalf("%s: %d asks in %v, want %d in %v", when, f.asks(), took, asks, atMost)
			}
		}
		read("together, both contributions hang", 2, readinessWait) // one ask of each
		read("while the asks are in flight", 2, 0)
		close(release)
		synctest.Wait()
		read("once they are answered", 2, 0)
		pass(readinessFresh - time.Second)
		read("within 30 seconds", 2, 0)
		f.trans.mu.Lock()
		f.trans.answer, f.trans.infoErr = nil, errOffline
		f.trans.mu.Unlock()
		pass(time.Second)
		if meeting, dictation := f.read(t.Context()); meeting || dictation {
			t.Fatal("the read after 30 seconds has the old answer")
		}
		read("after 30 seconds", 4, 0)
	})
}

// How often a contribution is asked with nobody reading, and when a page left open is told.
func TestReadinessLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newReadinessFixture()
		ctx, stop := f.loop(t)
		defer stop()
		check := func(when string, wait time.Duration, ready bool, asks, told int) {
			t.Helper()
			pass(wait)
			if got := f.r.CachedMeeting(f.source()); got != ready || f.asks() != asks || f.tells() != told {
				t.Fatalf("%s: ready = %v, %d asks, told %d times; want %v, %d, %d", when, got, f.asks(), f.tells(), ready, asks, told)
			}
		}
		check("at the start", 0, true, 1, 0)
		check("an hour with nobody reading", time.Hour, true, 7, 0) // once in ten minutes
		f.read(ctx)                                                 // fresh: the loop has just asked
		f.set(usableInfo, errOffline)
		check("a page has read, the contribution broke", 10*time.Minute-time.Second, true, 7, 0)
		check("the loop finds it", time.Second, false, 8, 1)
		f.read(ctx)
		// Broken, it is asked after a second, then after as long as it has been broken.
		check("broken for a minute", time.Minute, false, 14, 1) // 1, 2, 4, 8, 16 and 32 seconds
		f.set(usableInfo, nil)
		check("not asked yet", 3*time.Second, false, 14, 1)
		check("it came back", time.Second, true, 15, 2)
		f.read(ctx)
		f.r.Changed()
		check("the extensions changed", 0, true, 16, 2)
		f.record(false)
		check("recording stopped", 0, false, 17, 3)
		f.read(ctx)
		f.record(true)
		check("recording runs again", 0, true, 18, 4)
		pass(readinessFresh)
		f.set(usableInfo, errOffline)
		if ready, _ := f.read(ctx); ready {
			t.Fatal("a page has an old answer")
		}
		f.set(usableInfo, nil)
		check("a page found it broken, and it came back", time.Second, true, 20, 6)
	})
}

// A contribution that never can is asked at most every ten minutes, and nobody is told anything.
func TestReadinessLoopOfAContributionNeverSetUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newReadinessFixture()
		f.trans.info.Setup = extwire.TSetupLiveUpstream
		ctx, stop := f.loop(t)
		defer stop()
		f.read(ctx)
		pass(time.Hour)
		first := f.asks()
		pass(24 * time.Hour)
		if day := f.asks() - first; first > 17 || day != 144 || f.tells() != 0 {
			t.Fatalf("%d asks in the first hour, %d in the next day, told %d times", first, day, f.tells())
		}
	})
}

// Whatever happens in whichever order, the pages end up with what is so: at once after a change the assistant is told of,
// within the ten minutes else. And then nobody is told anything more.
func TestReadinessPagesEndUpRight(t *testing.T) {
	type step struct {
		Do    string
		Which int
		On    bool
		After time.Duration
	}
	all := []Choice{builtIn, another, {Key: "example/text|example@0", Ref: "example/text"}} // the last: no longer installed as named
	rapid.Check(t, func(rt *rapid.T) {
		steps := rapid.SliceOfN(rapid.Custom(func(rt *rapid.T) step {
			return step{
				Do:    rapid.SampledFrom([]string{"read", "read", "service", "service", "changed", "meetings", "dictation", "recording", "reset"}).Draw(rt, "do"),
				Which: rapid.IntRange(0, 2).Draw(rt, "which"),
				On:    rapid.Bool().Draw(rt, "on"),
				After: time.Duration(rapid.SampledFrom([]int{0, 0, 1, 300, 5_000, 31_000, 700_000}).Draw(rt, "after ms")) * time.Millisecond,
			}
		}), 1, 25).Draw(rt, "steps")
		slow := time.Duration(rapid.SampledFrom([]int{0, 0, 50, 500}).Draw(rt, "an answer takes ms")) * time.Millisecond
		signalled := rapid.Bool().Draw(rt, "ends with a change")
		var failed string
		synctest.Test(t, func(t *testing.T) {
			f := newReadinessFixture()
			up := map[string]bool{"": true, "example/text": true}
			f.trans.answer = func(ref string) (extwire.TranscriptionInfo, error) {
				f.trans.mu.Lock()
				ok := up[ref]
				f.trans.mu.Unlock()
				if slow > 0 {
					<-time.After(slow)
				}
				if !ok {
					return extwire.TranscriptionInfo{}, errOffline
				}
				return usableInfo, nil
			}
			ctx, stop := f.loop(t)
			defer stop()
			type seen struct{ meeting, dictation bool }
			var mu sync.Mutex
			pages, asked, shown := map[int]seen{}, map[int]int{}, map[int]int{} // a page is open from its first request on
			read := func(page int) {
				mu.Lock()
				asked[page]++
				request := asked[page]
				mu.Unlock()
				m, d := f.read(ctx)
				mu.Lock()
				defer mu.Unlock()
				if request > shown[page] { // the answer to a later request is not replaced by an earlier one's
					pages[page], shown[page] = seen{m, d}, request
				}
			}
			f.onTell = func() { // every open page reads again
				mu.Lock()
				defer mu.Unlock()
				for page := range asked {
					go read(page)
				}
			}
			for _, s := range steps {
				switch s.Do {
				case "read":
					read(s.Which)
				case "service":
					f.trans.mu.Lock()
					up[all[s.Which%2].Ref] = s.On
					f.trans.mu.Unlock()
				case "changed":
					f.r.Changed()
				case "meetings", "dictation":
					f.mu.Lock()
					now, followed := f.choices, f.choices.dictationFollows()
					f.mu.Unlock()
					if s.Do == "meetings" {
						now.Meetings = all[s.Which]
					}
					if s.Do == "dictation" {
						now.Dictation = all[s.Which]
					} else if followed {
						now.Dictation = now.Meetings
					}
					f.choose(now)
				case "recording":
					f.record(s.On)
				case "reset":
					f.r.Reset()
				}
				pass(s.After)
			}
			if signalled {
				f.r.Changed()
				pass(4 * time.Second) // the asks, and the reads they lead to
			} else {
				pass(readinessIdle + 4*time.Second)
			}
			now := f.choices
			can := func(c Choice) bool { return c.Chosen && up[c.Ref] }
			want := seen{f.recording && can(now.Meetings), can(now.Dictation)}
			mu.Lock()
			for page, got := range pages {
				if got != want {
					failed = fmt.Sprintf("page %d shows %+v, want %+v", page, got, want)
				}
			}
			mu.Unlock()
			told := f.tells()
			pass(2 * time.Hour)
			if failed == "" && f.tells() != told {
				failed = fmt.Sprintf("told %d more times with nothing changed", f.tells()-told)
			}
		})
		if failed != "" {
			rt.Fatal(failed)
		}
	})
}
