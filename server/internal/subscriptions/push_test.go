package subscriptions

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/subscriptions/shaping"
)

var phone = Actor{ID: "device:phone", Name: "Test iPhone"}

func (e *env) push(by Actor, items ...PushItem) PushResult {
	e.t.Helper()
	out, err := e.svc.Push(e.ctx, by, PushRequest{Items: items})
	if err != nil {
		e.t.Fatalf("push: %v", err)
	}
	return out
}

func TestAPushMakesTheDevicesSourceOffAndKeepsWhatIsNew(t *testing.T) {
	e := newEnv(t)
	a := PushItem{Key: "k1", Title: "Parcel arrives today", Body: "Between 2 and 4 pm.", App: "Example Post"}
	b := PushItem{Key: "k2", Title: "Bus delayed", Body: "Line 7 runs 10 minutes late.", App: "Example Transit"}
	out := e.push(phone, a, b)
	sub := out.Subscription
	if out.New != 2 || out.Count != 2 || !IsPush(sub) || sub.Source != phone.ID || sub.State != StateOff || sub.ToInbox || sub.ToKB {
		t.Fatalf("first push: %+v", out)
	}
	if sub.Label != "Shortcuts on Test iPhone" || sub.SourceName != "Test iPhone" || sub.RecipeOrigin != OriginPush || sub.NextRunAt != nil {
		t.Fatalf("the source: %+v", sub)
	}
	if items := e.store.Items(); len(items) != 2 || items[0].Sender != "Example Post" || items[0].Kind != "sub_notice" || items[0].UID != "push:k1" {
		t.Fatalf("held items: %+v", items)
	}
	// The same items again add nothing; a new one does. Each push is a run.
	if again := e.push(phone, a, b, PushItem{Key: "k3", Title: "Library book due"}); again.New != 1 || again.Count != 3 || again.Subscription.ID != sub.ID {
		t.Fatalf("second push: %+v", again)
	}
	_, runs, err := e.svc.Get(e.ctx, sub.ID)
	if err != nil || len(runs) != 2 || runs[0].Trigger != TriggerPush || runs[0].New != 1 || runs[1].New != 2 {
		t.Fatalf("runs: %+v %v", runs, err)
	}
	if len(e.audit) != 1 || e.audit[0] != "-shortcuts subscription_created device:phone" {
		t.Fatalf("audit: %v", e.audit)
	}
	// Another device has its own source.
	if other := e.push(Actor{ID: "device:pad", Name: "Test iPad"}, a); other.Subscription.ID == sub.ID || other.New != 1 {
		t.Fatalf("another device's push: %+v", other)
	}
	// No items: only the source, added by hand; again it is the same one.
	if hand := e.push(phone); hand.Subscription.ID != sub.ID || hand.Count != 0 {
		t.Fatalf("adding by hand: %+v", hand)
	}
	if src, err := e.svc.PushSource(e.ctx, phone.ID); err != nil || src == nil || src.ID != sub.ID {
		t.Fatalf("PushSource: %+v %v", src, err)
	}
	if none, _ := e.svc.PushSource(e.ctx, "device:watch"); none != nil {
		t.Fatalf("a device that never pushed has a source: %+v", none)
	}
}

func TestAnItemWithoutAKeyIsDedupedByItsContentWithinAMinute(t *testing.T) {
	e := newEnv(t)
	it := PushItem{Title: "Door opened", App: "Example Home"}
	if out := e.push(phone, it); out.New != 1 {
		t.Fatalf("first: %+v", out)
	}
	if out := e.push(phone, it); out.New != 0 {
		t.Fatalf("a shortcut that fired twice added it twice: %+v", out)
	}
	e.clock.advance(2 * time.Minute)
	if out := e.push(phone, it); out.New != 1 {
		t.Fatalf("the same words later are a new item: %+v", out)
	}
}

func TestPushedItemsAreCheckedAndCut(t *testing.T) {
	e := newEnv(t)
	future := e.clock.Now().Add(time.Hour)
	past := e.clock.Now().Add(-time.Hour)
	e.push(phone,
		PushItem{Key: "a", Body: "First line of the body\nSecond line", App: "  Example   Mail  ", Link: "javascript:alert(1)", Time: &future},
		PushItem{Key: "b", Title: strings.Repeat("t", 900), Body: strings.Repeat("b", 9000), Link: "https://example.com/item/1", Time: &past})
	items := e.store.Items()
	if a := items[0]; a.Title != "First line of the body" || a.Sender != "Example Mail" || a.Link != "" || !a.Time.Equal(e.clock.Now()) {
		t.Fatalf("a: %+v", a)
	}
	if b := items[1]; len([]rune(b.Title)) > shaping.TitleMax || len([]rune(b.Body)) > shaping.BodyMax || b.Link != "https://example.com/item/1" || !b.Time.Equal(past) {
		t.Fatalf("b: title %d body %d link %q time %v", len(b.Title), len(b.Body), b.Link, b.Time)
	}
	if _, err := e.svc.Push(e.ctx, phone, PushRequest{Items: []PushItem{{App: "Example", Body: "  "}}}); codeOf(err) != CodeBadRequest {
		t.Fatalf("an item with no words: %v", err)
	}
	many := make([]PushItem, pushItemsMost+1)
	for i := range many {
		many[i] = PushItem{Key: fmt.Sprint(i), Title: "x"}
	}
	if _, err := e.svc.Push(e.ctx, phone, PushRequest{Items: many}); codeOf(err) != CodeBadRequest {
		t.Fatalf("too many items a push: %v", err)
	}
	if _, err := e.svc.Push(e.ctx, Actor{}, PushRequest{}); codeOf(err) != CodeBadRequest {
		t.Fatalf("a push without a device: %v", err)
	}
}

func TestADeviceHasAnHourlyLimit(t *testing.T) {
	e := newEnv(t)
	n := 0
	for range pushPerHourMost / pushItemsMost {
		batch := make([]PushItem, pushItemsMost)
		for i := range batch {
			n++
			batch[i] = PushItem{Key: fmt.Sprint(n), Title: "x"}
		}
		e.push(phone, batch...)
	}
	_, err := e.svc.Push(e.ctx, phone, PushRequest{Items: []PushItem{{Key: "over", Title: "x"}}})
	var se *Error
	if !errors.As(err, &se) || se.Code != CodeRateLimited || se.RetryAfter <= 0 {
		t.Fatalf("over the hourly limit: %v", err)
	}
	e.clock.advance(time.Hour)
	e.push(phone, PushItem{Key: "later", Title: "x"})
}

func TestPushedItemsReachTheInboxOnceItIsOn(t *testing.T) {
	e := newEnv(t)
	sub := e.push(phone, PushItem{Key: "a", Title: "Alex", Body: "Lunch at noon?", App: "Example Chat"},
		PushItem{Key: "b", Title: "Alex", Body: "Or one o'clock.", App: "Example Chat"},
		PushItem{Key: "c", Title: "Parcel arrives today", App: "Example Post"}).Subscription
	if len(e.delivered) != 0 {
		t.Fatal("told the destinations while both are off")
	}
	e.clock.advance(time.Minute)
	e.patch(sub.ID, Patch{ToInbox: ptr(true)})
	if len(e.delivered) != 1 {
		t.Fatal("the Inbox was not told what the source holds")
	}
	// What came in the day before comes in now, one row a thread (the app and the title), with no pull.
	rows := e.rows(sub.ID)
	if len(rows) != 2 {
		t.Fatalf("rows: %+v", rows)
	}
	for _, r := range rows {
		if r.Label != sub.Label || r.Kind != "sub_notice" {
			t.Fatalf("row: %+v", r)
		}
	}
	e.clock.advance(time.Minute)
	e.push(phone, PushItem{Key: "d", Title: "Bus delayed", App: "Example Transit"})
	if len(e.delivered) != 2 || len(e.rows(sub.ID)) != 3 {
		t.Fatalf("a push while it is on: told %d, rows %+v", len(e.delivered), e.rows(sub.ID))
	}
	if calls := len(e.conn.calls); calls != 0 {
		t.Fatalf("a connector was called %d times", calls)
	}
}

func TestAPushSourceHasNoRecipeScheduleOrPull(t *testing.T) {
	e := newEnv(t)
	sub := e.push(phone, PushItem{Key: "a", Title: "x"}).Subscription
	sub = e.patch(sub.ID, Patch{ToKB: ptr(true), TriageRules: ptr("Everything is FYI."), FallbackTier: ptr("fyi"), Label: ptr("My phone")})
	if sub.Label != "My phone" || !sub.ToKB || sub.NextRunAt != nil || sub.State != StateOK {
		t.Fatalf("its switches, rules and label: %+v", sub)
	}
	r := pushRecipe
	for name, p := range map[string]Patch{"recipe": {Recipe: &r}, "interval": {IntervalSeconds: ptr(3600)}, "daily_at": {DailyAt: ptr("08:00")}} {
		p.Revision = sub.Revision
		if _, err := e.svc.Update(e.ctx, sub.ID, p, phone); codeOf(err) != CodePushSource {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := e.svc.RunNow(e.ctx, sub.ID, phone); codeOf(err) != CodePushSource {
		t.Fatalf("run now: %v", err)
	}
	if _, err := e.svc.DryRun(e.ctx, DryRunRequest{ID: sub.ID}); codeOf(err) != CodePushSource {
		t.Fatalf("dry run: %v", err)
	}
	if _, err := e.svc.Generate(e.ctx, GenerateRequest{ID: sub.ID}, phone); codeOf(err) != CodePushSource {
		t.Fatalf("drafting: %v", err)
	}
	e.clock.advance(24 * time.Hour)
	e.svc.RunDue(e.ctx)
	if got := e.get(sub.ID); len(got.Runs) != 1 || got.State != StateOK {
		t.Fatalf("the scheduler ran a push source: %+v", got.Runs)
	}
	// Deleting it with its data has the destinations forget it, as any subscription.
	if err := e.svc.Delete(e.ctx, sub.ID, true, phone); err != nil || len(e.forgot) != 1 || len(e.store.Items()) != 0 {
		t.Fatalf("delete: %v, forgot %d, items %d", err, len(e.forgot), len(e.store.Items()))
	}
}

type failingPushStore struct {
	*MemStore
	failSeen   error
	failCommit error
}

func (f *failingPushStore) SeenKeys(ctx context.Context, id string, uids []string) (map[string]bool, error) {
	if f.failSeen != nil {
		return nil, f.failSeen
	}
	return f.MemStore.SeenKeys(ctx, id, uids)
}

func (f *failingPushStore) CommitRun(ctx context.Context, c RunCommit) (RunCommit, error) {
	if f.failCommit != nil {
		return RunCommit{}, f.failCommit
	}
	return f.MemStore.CommitRun(ctx, c)
}

type lockCheckClock struct {
	mu       sync.Mutex
	pushMu   *sync.Mutex
	t        time.Time
	step     time.Duration
	unlocked int
}

func (c *lockCheckClock) Now() time.Time {
	if c.pushMu != nil && c.pushMu.TryLock() {
		c.pushMu.Unlock()
		c.mu.Lock()
		c.unlocked++
		c.mu.Unlock()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.t
	c.t = c.t.Add(c.step)
	return out
}

func (c *lockCheckClock) Sleep(context.Context, time.Duration) error { return nil }

func TestPushConcurrentCallsPreserveQuotaCharges(t *testing.T) {
	t0 := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	clock := &lockCheckClock{t: t0, step: time.Second}
	svc := New(Options{Store: NewMemStore(), Connectors: &fakeConns{}, Clock: clock})
	clock.pushMu = &svc.pushMu

	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for w := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			items := make([]PushItem, pushItemsMost)
			for i := range items {
				items[i] = PushItem{Key: fmt.Sprintf("w%d-%d", worker, i), Title: "x"}
			}
			_, err := svc.Push(context.Background(), phone, PushRequest{Items: items})
			errs <- err
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent push failed: %v", err)
		}
	}

	clock.mu.Lock()
	unlocked := clock.unlocked
	clock.mu.Unlock()
	if unlocked != 0 {
		t.Fatalf("Service.Push sampled clock %d time(s) without holding pushMu", unlocked)
	}

	svc.pushMu.Lock()
	got := len(svc.pushed[phone.ID])
	svc.pushMu.Unlock()
	if want := workers * pushItemsMost; got != want {
		t.Fatalf("concurrent pushes retained %d quota charges, want %d", got, want)
	}
}

func TestPushRateLimitClampsFutureTimestampsOnBackwardClockStep(t *testing.T) {
	e := newEnv(t)
	n := 0
	for range pushPerHourMost / pushItemsMost {
		batch := make([]PushItem, pushItemsMost)
		for i := range batch {
			n++
			batch[i] = PushItem{Key: fmt.Sprint(n), Title: "x"}
		}
		e.push(phone, batch...)
	}

	// Step wall clock backward by 2 hours: existing charges must stay enforced (clamped to now),
	// with RetryAfter bounded to at most 1 hour instead of 3 hours.
	e.clock.advance(-2 * time.Hour)
	_, err := e.svc.Push(e.ctx, phone, PushRequest{Items: []PushItem{{Key: "immediately-after-step-back", Title: "x"}}})
	var se *Error
	if !errors.As(err, &se) || se.Code != CodeRateLimited {
		t.Fatalf("immediate push after backward step = %v, want CodeRateLimited", err)
	}
	if se.RetryAfter <= 0 || se.RetryAfter > time.Hour.Seconds() {
		t.Fatalf("RetryAfter after backward step = %v, want in (0, 3600]", se.RetryAfter)
	}

	// Once 1 hour elapses from the stepped-back clock, clamped entries expire cleanly (no multi-hour lockout).
	e.clock.advance(time.Hour)
	out, err := e.svc.Push(e.ctx, phone, PushRequest{Items: []PushItem{{Key: "after-hour-expiry", Title: "x"}}})
	if err != nil || out.New != 1 {
		t.Fatalf("push 1h after backward step = (%+v, %v), want 1 new item and nil err", out, err)
	}

	// After the hour passes, an empty push prunes and deletes the device's empty map entry.
	e.clock.advance(time.Hour)
	if _, err := e.svc.Push(e.ctx, phone, PushRequest{}); err != nil {
		t.Fatalf("empty push after expiry: %v", err)
	}
	e.svc.pushMu.Lock()
	_, kept := e.svc.pushed[phone.ID]
	e.svc.pushMu.Unlock()
	if kept {
		t.Fatal("expected empty pushed entry to be deleted after pruning")
	}
}

func TestPushFailedStoreDoesNotChargeHourlyQuota(t *testing.T) {
	base := NewMemStore()
	fs := &failingPushStore{MemStore: base}
	clock := &fakeClock{t: time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)}
	svc := New(Options{Store: fs, Connectors: &fakeConns{}, Clock: clock})

	// Fill 290 of 300 hourly slots.
	n := 0
	for range 14 {
		batch := make([]PushItem, 20)
		for i := range batch {
			n++
			batch[i] = PushItem{Key: fmt.Sprint(n), Title: "x"}
		}
		if _, err := svc.Push(context.Background(), phone, PushRequest{Items: batch}); err != nil {
			t.Fatalf("seed batch: %v", err)
		}
	}
	ten := make([]PushItem, 10)
	for i := range ten {
		n++
		ten[i] = PushItem{Key: fmt.Sprint(n), Title: "x"}
	}
	if _, err := svc.Push(context.Background(), phone, PushRequest{Items: ten}); err != nil {
		t.Fatalf("seed 10: %v", err)
	}

	// Failing SeenKeys and failing CommitRun must not consume the remaining 10 slots.
	fs.failSeen = errors.New("db temporarily unavailable")
	if _, err := svc.Push(context.Background(), phone, PushRequest{Items: ten}); err == nil {
		t.Fatal("expected SeenKeys error")
	}
	fs.failSeen = nil
	fs.failCommit = errors.New("commit failed")
	if _, err := svc.Push(context.Background(), phone, PushRequest{Items: ten}); err == nil {
		t.Fatal("expected CommitRun error")
	}
	fs.failCommit = nil

	// The remaining 10 slots must still be available once storage recovers.
	final := make([]PushItem, 10)
	for i := range final {
		n++
		final[i] = PushItem{Key: fmt.Sprint(n), Title: "x"}
	}
	out, err := svc.Push(context.Background(), phone, PushRequest{Items: final})
	if err != nil || out.New != 10 {
		t.Fatalf("push after transient store failures = (%+v, %v), want 10 new items", out, err)
	}
}

func TestRapidPushHourlyQuotaInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		fs := &failingPushStore{MemStore: NewMemStore()}
		clock := &fakeClock{t: time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)}
		svc := New(Options{Store: fs, Connectors: &fakeConns{}, Clock: clock})

		var expected []time.Time
		seq := 0
		steps := rapid.IntRange(5, 35).Draw(rt, "steps")
		for range steps {
			delta := time.Duration(rapid.IntRange(-7200, 3900).Draw(rt, "delta_sec")) * time.Second
			clock.advance(delta)
			now := clock.Now().UTC()

			count := rapid.IntRange(0, pushItemsMost).Draw(rt, "count")
			failCommit := rapid.Bool().Draw(rt, "fail_commit")
			if failCommit {
				fs.failCommit = errors.New("commit failed")
			} else {
				fs.failCommit = nil
			}
			items := make([]PushItem, count)
			for i := range items {
				seq++
				items[i] = PushItem{Key: fmt.Sprintf("k-%d", seq), Title: "x"}
			}

			// Independent oracle: expire entries older than 1h and clamp future entries to now.
			kept := expected[:0]
			for _, ts := range expected {
				if now.Sub(ts) >= time.Hour {
					continue
				}
				if ts.After(now) {
					ts = now
				}
				kept = append(kept, ts)
			}
			expected = kept

			_, err := svc.Push(context.Background(), phone, PushRequest{Items: items})
			if len(expected)+count > pushPerHourMost {
				var se *Error
				if !errors.As(err, &se) || se.Code != CodeRateLimited {
					rt.Fatalf("expected rate limit (have=%d, add=%d), got err=%v", len(expected), count, err)
				}
				if se.RetryAfter <= 0 || se.RetryAfter > time.Hour.Seconds() {
					rt.Fatalf("RetryAfter=%v out of (0, 3600]", se.RetryAfter)
				}
			} else if count > 0 && failCommit {
				if err == nil {
					rt.Fatal("expected commit failure")
				}
			} else {
				if err != nil {
					rt.Fatalf("unexpected push error: %v", err)
				}
				for range count {
					expected = append(expected, now)
				}
			}

			svc.pushMu.Lock()
			got, exists := svc.pushed[phone.ID]
			gotCopy := append([]time.Time(nil), got...)
			svc.pushMu.Unlock()
			if len(expected) == 0 && exists {
				rt.Fatalf("expected empty pushed entry to be deleted, got len=%d", len(gotCopy))
			}
			if len(gotCopy) != len(expected) {
				rt.Fatalf("pushed count = %d, oracle wants %d", len(gotCopy), len(expected))
			}
			for i, ts := range gotCopy {
				if ts.After(now) || now.Sub(ts) >= time.Hour {
					rt.Fatalf("pushed[%d]=%v out of (now-1h, now] (now=%v)", i, ts, now)
				}
				if i > 0 && ts.Before(gotCopy[i-1]) {
					rt.Fatalf("pushed timestamps not monotonic at %d: %v < %v", i, ts, gotCopy[i-1])
				}
			}
		}
	})
}

func isLowerHex(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func TestPushLongKeysSharingPrefixAreNotMerged(t *testing.T) {
	e := newEnv(t)
	prefix128 := strings.Repeat("k", pushKeyMost)
	longA := prefix128 + "a"
	longB := prefix128 + "b"
	longC := prefix128 + "c"

	// Same-batch items whose explicit keys share a 128-rune prefix must both persist under
	// distinct, bounded "push-hash:<sha256>" UIDs rather than colliding on truncation.
	out := e.push(phone,
		PushItem{Key: longA, Title: "First alert", Body: "Body one", App: "Example"},
		PushItem{Key: longB, Title: "Second alert", Body: "Body two", App: "Example"},
	)
	if out.Count != 2 || out.New != 2 {
		t.Fatalf("same-batch long keys: count=%d new=%d, want 2 and 2", out.Count, out.New)
	}
	items := e.store.Items()
	if len(items) != 2 {
		t.Fatalf("stored items = %d, want 2", len(items))
	}
	uidA, uidB := items[0].UID, items[1].UID
	for name, uid := range map[string]string{"longA": uidA, "longB": uidB} {
		digest, ok := strings.CutPrefix(uid, "push-hash:")
		if !ok || len(digest) != 64 || !isLowerHex(digest) {
			t.Fatalf("%s UID = %q, want push-hash:<64 lowercase hex>", name, uid)
		}
	}
	if uidA == uidB {
		t.Fatalf("distinct long keys produced identical UID %q", uidA)
	}

	// Cross-batch long key with the same 128-rune prefix must also be treated as new.
	if out2 := e.push(phone, PushItem{Key: longC, Title: "Third alert", App: "Example"}); out2.Count != 1 || out2.New != 1 {
		t.Fatalf("cross-batch long key: count=%d new=%d, want 1 and 1", out2.Count, out2.New)
	}

	// Replaying an already-seen long key (exact or with surrounding whitespace, even with
	// different content) must deduplicate cleanly.
	if replay := e.push(phone,
		PushItem{Key: longA, Title: "First alert retry", App: "Example"},
		PushItem{Key: " \t" + longB + "\n ", Title: "Second alert retry", App: "Example"},
	); replay.Count != 2 || replay.New != 0 {
		t.Fatalf("long key replay: count=%d new=%d, want 2 and 0", replay.Count, replay.New)
	}

	// Exact 128-rune key keeps the legacy "push:<key>" UID and never collides with the
	// hashed 129-rune keys sharing the same prefix; whitespace is trimmed before counting.
	if exact := e.push(phone, PushItem{Key: prefix128, Title: "Exact 128", App: "Example"}); exact.Count != 1 || exact.New != 1 {
		t.Fatalf("exact 128-rune key: count=%d new=%d, want 1 and 1", exact.Count, exact.New)
	}
	if got := e.store.Items()[3].UID; got != "push:"+prefix128 {
		t.Fatalf("exact 128-rune UID = %q, want %q", got, "push:"+prefix128)
	}
	if padded := e.push(phone, PushItem{Key: "  " + prefix128 + "  ", Title: "Padded 128", App: "Example"}); padded.Count != 1 || padded.New != 0 {
		t.Fatalf("whitespace-padded 128-rune replay: count=%d new=%d, want 1 and 0", padded.Count, padded.New)
	}

	// Multi-byte UTF-8 boundary: 128 multi-byte runes (512 bytes) stay on the legacy "push:"
	// format, while 129 multi-byte runes sharing that 128-rune prefix hash distinctly.
	utf8_128 := strings.Repeat("\U0001f514", pushKeyMost)
	if m128 := e.push(phone, PushItem{Key: utf8_128, Title: "UTF-8 128", App: "Example"}); m128.Count != 1 || m128.New != 1 {
		t.Fatalf("128-rune UTF-8 key: count=%d new=%d, want 1 and 1", m128.Count, m128.New)
	}
	if got := e.store.Items()[4].UID; got != "push:"+utf8_128 {
		t.Fatalf("128-rune UTF-8 UID = %q, want legacy push:<key>", got)
	}
	utf8Long1, utf8Long2 := utf8_128+"\u7532", utf8_128+"\u4e59"
	if mLong := e.push(phone,
		PushItem{Key: utf8Long1, Title: "UTF-8 129 A", App: "Example"},
		PushItem{Key: utf8Long2, Title: "UTF-8 129 B", App: "Example"},
	); mLong.Count != 2 || mLong.New != 2 {
		t.Fatalf("129-rune UTF-8 keys: count=%d new=%d, want 2 and 2", mLong.Count, mLong.New)
	}
	if mReplay := e.push(phone, PushItem{Key: utf8Long1, Title: "UTF-8 129 A replay", App: "Example"}); mReplay.New != 0 {
		t.Fatalf("129-rune UTF-8 replay: new=%d, want 0", mReplay.New)
	}

	// Adversarial prefix-spoofing short keys cannot collide with hashed long keys because
	// "push:" and "push-hash:" are strictly disjoint prefixes.
	digestA := strings.TrimPrefix(uidA, "push-hash:")
	if spoof := e.push(phone,
		PushItem{Key: "-hash:" + digestA, Title: "Spoof dash-hash", App: "Example"},
		PushItem{Key: "push-hash:" + digestA, Title: "Spoof push-hash", App: "Example"},
	); spoof.Count != 2 || spoof.New != 2 {
		t.Fatalf("prefix-spoof short keys: count=%d new=%d, want 2 and 2", spoof.Count, spoof.New)
	}
	stored := e.store.Items()
	if got := stored[len(stored)-2].UID; got != "push:-hash:"+digestA {
		t.Fatalf("spoof dash-hash UID = %q", got)
	}
	if got := stored[len(stored)-1].UID; got != "push:push-hash:"+digestA {
		t.Fatalf("spoof push-hash UID = %q", got)
	}

	// Whitespace-only keys longer than 128 runes trim to empty and use the omitted-key
	// content-plus-minute hash rather than hashing whitespace under "push-hash:".
	blankLong := strings.Repeat(" ", pushKeyMost+16)
	if blank1 := e.push(phone, PushItem{Key: blankLong, Title: "Blank long key", App: "Example"}); blank1.New != 1 {
		t.Fatalf("first whitespace-only >128 key: new=%d, want 1", blank1.New)
	}
	blankUID := e.store.Items()[len(e.store.Items())-1].UID
	if suffix, ok := strings.CutPrefix(blankUID, "push:"); !ok || len(suffix) != 32 || !isLowerHex(suffix) {
		t.Fatalf("whitespace-only >128 key UID = %q, want push:<32 lowercase hex>", blankUID)
	}
	if blank2 := e.push(phone, PushItem{Key: "", Title: "Blank long key", App: "Example"}); blank2.New != 0 {
		t.Fatalf("omitted key matching whitespace-only >128 key in same minute: new=%d, want 0", blank2.New)
	}
	e.clock.advance(2 * time.Minute)
	if blank3 := e.push(phone, PushItem{Key: blankLong, Title: "Blank long key", App: "Example"}); blank3.New != 1 {
		t.Fatalf("whitespace-only >128 key in later minute: new=%d, want 1", blank3.New)
	}

	// End-to-end Inbox delivery: two long-key items with shared 128-rune prefix deliver as
	// distinct rows whose Last carries their hashed UIDs.
	e2 := newEnv(t)
	sub := e2.push(phone,
		PushItem{Key: longA, Title: "Inbox alert A", Body: "Alpha", App: "Example"},
		PushItem{Key: longB, Title: "Inbox alert B", Body: "Beta", App: "Example"},
	).Subscription
	e2.clock.advance(time.Minute)
	e2.patch(sub.ID, Patch{ToInbox: ptr(true)})
	rows := e2.rows(sub.ID)
	if len(rows) != 2 {
		t.Fatalf("inbox rows for two long-key items = %d (%+v), want 2", len(rows), rows)
	}
	if rows[0].Last != uidA || rows[1].Last != uidB {
		t.Fatalf("inbox row Last UIDs = [%q, %q], want [%q, %q]", rows[0].Last, rows[1].Last, uidA, uidB)
	}
}

func TestRapidPushKeyDedupInvariants(t *testing.T) {
	var (
		sameBatchLongPrefixPairs  int
		crossBatchLongPrefixPairs int
		longKeyReplays            int
		exact128Keys              int
		multibyteBoundaryKeys     int
		omittedKeyReplays         int
		prefixSpoofKeys           int
	)

	rapid.Check(t, func(rt *rapid.T) {
		store := NewMemStore()
		clock := &fakeClock{t: time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)}
		svc := New(Options{Store: store, Connectors: &fakeConns{}, Clock: clock})

		type omittedIdent struct {
			app, title, body, minute string
		}
		seenExplicit := map[string]bool{}
		seenOmitted := map[omittedIdent]bool{}
		uidToCanonical := map[string]string{}
		canonicalToUID := map[string]string{}
		var seenLongList []string
		var seenShortList []string
		seenLongPrefixes := map[string]map[string]bool{}
		var lastOmitted *PushItem

		asciiPrefix := strings.Repeat("p", pushKeyMost)
		utf8Prefix := strings.Repeat("\U0001f514", pushKeyMost)

		batches := rapid.IntRange(3, 12).Draw(rt, "batches")
		seq := 0
		var subID string
		for b := range batches {
			if b > 0 && rapid.Bool().Draw(rt, "advance_clock") {
				clock.advance(2 * time.Minute)
			}
			now := clock.Now().UTC()
			minuteKey := now.Truncate(time.Minute).Format(time.RFC3339)

			batchSize := rapid.IntRange(1, 6).Draw(rt, "batch_size")
			batch := make([]PushItem, batchSize)
			batchCanon := make([]string, batchSize)
			batchExplicitTrimmed := make([]string, batchSize)
			batchIsExplicit := make([]bool, batchSize)
			batchLongByPrefix := map[string]map[string]bool{}

			for i := range batchSize {
				seq++
				title := fmt.Sprintf("Title-%d", seq)
				body := fmt.Sprintf("Body-%d", seq)
				app := "RapidApp"

				mode := rapid.IntRange(0, 7).Draw(rt, "key_mode")
				var rawKey string
				switch mode {
				case 0: // Shared 128-rune ASCII prefix + short suffix (collides under truncation)
					suffix := rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "ascii_suffix")
					if rapid.Bool().Draw(rt, "embed_nul") {
						suffix = suffix + "\x00" + "z"
					}
					rawKey = asciiPrefix + suffix
				case 1: // Exact 128-rune ASCII boundary (optionally whitespace-padded)
					rawKey = asciiPrefix
					if rapid.Bool().Draw(rt, "pad_exact128") {
						rawKey = "  " + rawKey + "\t"
					}
				case 2: // Multi-byte UTF-8 128-rune or 129+-rune boundary
					if rapid.Bool().Draw(rt, "utf8_exact") {
						rawKey = utf8Prefix
					} else {
						tail := rapid.SampledFrom([]string{"\u7532", "\u4e59", "\u4e19", "\U0001f514", "a", "b"}).Draw(rt, "utf8_tail")
						rawKey = utf8Prefix + tail
					}
				case 3: // Short explicit key (1..64 runes)
					rawKey = rapid.StringMatching(`[A-Za-z0-9:_-]{1,32}`).Draw(rt, "short_key")
				case 4: // Adversarial prefix-spoofing short key (reusing a real seen long-key digest when available)
					tag := rapid.SampledFrom([]string{"-hash:", "push-hash:"}).Draw(rt, "spoof_tag")
					digestHex := strings.Repeat(rapid.SampledFrom([]string{"0", "a", "f"}).Draw(rt, "hex_ch"), 64)
					if len(seenLongList) > 0 {
						k := seenLongList[rapid.IntRange(0, len(seenLongList)-1).Draw(rt, "spoof_long_idx")]
						if uid, ok := canonicalToUID["explicit:"+k]; ok {
							digestHex = strings.TrimPrefix(uid, "push-hash:")
						}
					}
					rawKey = tag + digestHex
					prefixSpoofKeys++
				case 5: // Replay an existing long key (if any), optionally padded
					if len(seenLongList) > 0 {
						k := seenLongList[rapid.IntRange(0, len(seenLongList)-1).Draw(rt, "replay_long_idx")]
						rawKey = k
						if rapid.Bool().Draw(rt, "pad_replay_long") {
							rawKey = " " + rawKey + " \n"
						}
					} else {
						rawKey = asciiPrefix + rapid.StringMatching(`[a-z]{1,4}`).Draw(rt, "fallback_long")
					}
				case 6: // Replay an existing short key (if any)
					if len(seenShortList) > 0 {
						rawKey = seenShortList[rapid.IntRange(0, len(seenShortList)-1).Draw(rt, "replay_short_idx")]
					} else {
						rawKey = fmt.Sprintf("short-%d", seq)
					}
				case 7: // Empty or whitespace-only (including >128 spaces), fresh or replay
					rawKey = rapid.SampledFrom([]string{"", "   ", strings.Repeat(" ", pushKeyMost+10)}).Draw(rt, "blank_key")
					if lastOmitted != nil && rapid.Bool().Draw(rt, "replay_omitted") {
						title, body, app = lastOmitted.Title, lastOmitted.Body, lastOmitted.App
					}
				}

				if rapid.Bool().Draw(rt, "outer_ws") && strings.TrimSpace(rawKey) != "" {
					rawKey = " " + rawKey + " "
				}

				item := PushItem{Key: rawKey, Title: title, Body: body, App: app}
				batch[i] = item
				trimmed := strings.TrimSpace(rawKey)
				if trimmed == "" {
					lastOmitted = &item
					batchCanon[i] = fmt.Sprintf("omitted:%s\x00%s\x00%s\x00%s", app, title, body, minuteKey)
				} else {
					batchIsExplicit[i] = true
					batchExplicitTrimmed[i] = trimmed
					batchCanon[i] = "explicit:" + trimmed
					rCount := utf8.RuneCountInString(trimmed)
					if rCount == pushKeyMost {
						exact128Keys++
					}
					if strings.HasPrefix(trimmed, utf8Prefix) {
						multibyteBoundaryKeys++
					}
					if rCount > pushKeyMost {
						p128 := string([]rune(trimmed)[:pushKeyMost])
						if batchLongByPrefix[p128] == nil {
							batchLongByPrefix[p128] = map[string]bool{}
						}
						batchLongByPrefix[p128][trimmed] = true
						if len(batchLongByPrefix[p128]) >= 2 {
							sameBatchLongPrefixPairs++
						}
						if prev := seenLongPrefixes[p128]; len(prev) > 0 && !prev[trimmed] {
							crossBatchLongPrefixPairs++
						}
					}
				}
			}

			// Compute expected new items using the independent canonical-key oracle.
			beforeItems := len(store.Items())
			var expectedNewIndices []int
			batchSeenCanon := map[string]bool{}
			for i := range batchSize {
				canon := batchCanon[i]
				if batchSeenCanon[canon] {
					if batchIsExplicit[i] && utf8.RuneCountInString(batchExplicitTrimmed[i]) > pushKeyMost {
						longKeyReplays++
					} else if !batchIsExplicit[i] {
						omittedKeyReplays++
					}
					continue
				}
				alreadySeen := false
				if batchIsExplicit[i] {
					alreadySeen = seenExplicit[batchExplicitTrimmed[i]]
					if alreadySeen && utf8.RuneCountInString(batchExplicitTrimmed[i]) > pushKeyMost {
						longKeyReplays++
					}
				} else {
					oid := omittedIdent{app: batch[i].App, title: batch[i].Title, body: batch[i].Body, minute: minuteKey}
					alreadySeen = seenOmitted[oid]
					if alreadySeen {
						omittedKeyReplays++
					}
				}
				batchSeenCanon[canon] = true
				if !alreadySeen {
					expectedNewIndices = append(expectedNewIndices, i)
				}
			}

			out, err := svc.Push(context.Background(), phone, PushRequest{Items: batch})
			if err != nil {
				rt.Fatalf("batch %d push failed: %v", b, err)
			}
			subID = out.Subscription.ID
			if out.Count != batchSize || out.New != len(expectedNewIndices) {
				rt.Fatalf("batch %d: got count=%d new=%d, oracle wants count=%d new=%d",
					b, out.Count, out.New, batchSize, len(expectedNewIndices))
			}

			// Update oracle state and verify stored UIDs match format, bounds, and injectivity.
			allItems := store.Items()
			if len(allItems) != beforeItems+len(expectedNewIndices) {
				rt.Fatalf("batch %d: stored items=%d, want %d", b, len(allItems), beforeItems+len(expectedNewIndices))
			}
			for j, idx := range expectedNewIndices {
				stored := allItems[beforeItems+j]
				canon := batchCanon[idx]
				if utf8.RuneCountInString(stored.UID) > len("push:")+pushKeyMost {
					rt.Fatalf("UID %q exceeds bounded rune budget", stored.UID)
				}
				if prevCanon, dup := uidToCanonical[stored.UID]; dup && prevCanon != canon {
					rt.Fatalf("UID collision: %q mapped to both %q and %q", stored.UID, prevCanon, canon)
				}
				if prevUID, had := canonicalToUID[canon]; had && prevUID != stored.UID {
					rt.Fatalf("canonical %q changed UID from %q to %q", canon, prevUID, stored.UID)
				}
				uidToCanonical[stored.UID] = canon
				canonicalToUID[canon] = stored.UID

				if batchIsExplicit[idx] {
					trimmed := batchExplicitTrimmed[idx]
					seenExplicit[trimmed] = true
					if utf8.RuneCountInString(trimmed) > pushKeyMost {
						digest, ok := strings.CutPrefix(stored.UID, "push-hash:")
						if !ok || len(digest) != 64 || !isLowerHex(digest) {
							rt.Fatalf("long key UID %q does not match push-hash:<64 hex>", stored.UID)
						}
						seenLongList = append(seenLongList, trimmed)
						p128 := string([]rune(trimmed)[:pushKeyMost])
						if seenLongPrefixes[p128] == nil {
							seenLongPrefixes[p128] = map[string]bool{}
						}
						seenLongPrefixes[p128][trimmed] = true
					} else {
						if stored.UID != "push:"+trimmed {
							rt.Fatalf("short/exact key UID = %q, want %q", stored.UID, "push:"+trimmed)
						}
						seenShortList = append(seenShortList, trimmed)
					}
				} else {
					oid := omittedIdent{app: batch[idx].App, title: batch[idx].Title, body: batch[idx].Body, minute: minuteKey}
					seenOmitted[oid] = true
					suffix, ok := strings.CutPrefix(stored.UID, "push:")
					if !ok || len(suffix) != 32 || !isLowerHex(suffix) {
						rt.Fatalf("omitted key UID %q does not match push:<32 hex>", stored.UID)
					}
				}
			}

			if store.SeenCount(subID) != len(allItems) {
				rt.Fatalf("batch %d: SeenCount=%d != stored items=%d", b, store.SeenCount(subID), len(allItems))
			}
		}
	})

	if sameBatchLongPrefixPairs == 0 || crossBatchLongPrefixPairs == 0 || longKeyReplays == 0 ||
		exact128Keys == 0 || multibyteBoundaryKeys == 0 || omittedKeyReplays == 0 || prefixSpoofKeys == 0 {
		t.Fatalf("anti-vacuity gate failed: sameBatchLong=%d crossBatchLong=%d longReplays=%d exact128=%d multibyte=%d omittedReplays=%d spoof=%d",
			sameBatchLongPrefixPairs, crossBatchLongPrefixPairs, longKeyReplays,
			exact128Keys, multibyteBoundaryKeys, omittedKeyReplays, prefixSpoofKeys)
	}
}
