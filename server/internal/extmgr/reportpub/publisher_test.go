package reportpub

import (
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
)

// Concurrent Send calls (e.g. startup/BusUp racing with extension install) must deliver snapshots in order
// so a pre-install report can never overwrite a newly installed extension's API prefix on the hub.
func TestPublisherSerializesConcurrentSendAgainstStateChange(t *testing.T) {
	var pub Publisher
	var installed atomic.Bool
	build := func() extwire.Report {
		if installed.Load() {
			return extwire.Report{APIs: []extwire.APIPrefix{{Prefix: "quicknotes"}}, Features: []string{"quicknotes"}}
		}
		return extwire.Report{}
	}

	firstInNotify := make(chan struct{})
	releaseFirst := make(chan struct{})
	var notifyCount atomic.Int32
	var mu sync.Mutex
	var delivered []extwire.Report
	notify := func(raw json.RawMessage) error {
		if notifyCount.Add(1) == 1 {
			close(firstInNotify)
			<-releaseFirst
		}
		var r extwire.Report
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		mu.Lock()
		delivered = append(delivered, r)
		mu.Unlock()
		return nil
	}

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		pub.Send(true, build, notify)
	}()
	select {
	case <-firstInNotify:
	case <-time.After(5 * time.Second):
		t.Fatal("first Send did not enter notify")
	}

	installed.Store(true)
	secondDone := make(chan struct{})
	go func() {
		defer close(secondDone)
		pub.Send(false, build, notify)
	}()

	close(releaseFirst)
	<-firstDone
	<-secondDone

	mu.Lock()
	defer mu.Unlock()
	if len(delivered) != 2 {
		t.Fatalf("got %d delivered reports, want 2", len(delivered))
	}
	if len(delivered[0].APIs) != 0 {
		t.Fatalf("first report APIs = %+v, want empty", delivered[0].APIs)
	}
	last := delivered[len(delivered)-1]
	if !slices.ContainsFunc(last.APIs, func(a extwire.APIPrefix) bool { return a.Prefix == "quicknotes" }) {
		t.Fatalf("final delivered report missing quicknotes API prefix: %+v", last.APIs)
	}
}

// A failed notify must clear the cached payload so the next Send retries and delivers the report.
func TestPublisherRetriesAfterNotifyErrorAndForceResends(t *testing.T) {
	var pub Publisher
	report := extwire.Report{
		APIs:          []extwire.APIPrefix{{Prefix: "quicknotes"}},
		BotIdentities: []extwire.BotIdentity{{Kind: "wechat", ID: "wx-1"}},
	}
	build := func() extwire.Report { return report }

	var fail atomic.Bool
	fail.Store(true)
	var delivered []extwire.Report
	notify := func(raw json.RawMessage) error {
		if fail.Load() {
			return errors.New("bus unavailable")
		}
		var r extwire.Report
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		delivered = append(delivered, r)
		return nil
	}

	pub.Send(false, build, notify)
	if len(delivered) != 0 || pub.BotIDMatches("wechat", "wx-1") || pub.BotIDMatches("wechat", "") {
		t.Fatalf("failed Send must leave BotIDMatches false: delivered=%d", len(delivered))
	}

	fail.Store(false)
	pub.Send(false, build, notify)
	if len(delivered) != 1 || !pub.BotIDMatches("wechat", "wx-1") || pub.BotIDMatches("wechat", "wx-2") {
		t.Fatalf("retry Send did not deliver or update BotIDMatches: delivered=%d", len(delivered))
	}

	// Duplicate non-forced Send is deduplicated; forced Send (BusUp) delivers again.
	pub.Send(false, build, notify)
	if len(delivered) != 1 {
		t.Fatalf("duplicate Send delivered again: %d", len(delivered))
	}
	pub.Send(true, build, notify)
	if len(delivered) != 2 {
		t.Fatalf("forced Send did not redeliver: %d", len(delivered))
	}
}

// While a Send carrying a different bot identity is in flight in notify, BotIDMatches must return false even for the
// previously delivered ID so a concurrent save back to that ID still serializes a fresh Send instead of skipping.
func TestPublisherBotIDMatchesReturnsFalseWhileSendInFlight(t *testing.T) {
	var pub Publisher
	var currentID atomic.Value
	currentID.Store("wx-a")
	build := func() extwire.Report {
		return extwire.Report{BotIdentities: []extwire.BotIdentity{{Kind: "wechat", ID: currentID.Load().(string)}}}
	}

	var mu sync.Mutex
	var delivered []string
	secondInNotify := make(chan struct{})
	releaseSecond := make(chan struct{})
	var calls atomic.Int32
	notify := func(raw json.RawMessage) error {
		var r extwire.Report
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		if calls.Add(1) == 2 {
			close(secondInNotify)
			<-releaseSecond
		}
		mu.Lock()
		delivered = append(delivered, r.BotIdentities[0].ID)
		mu.Unlock()
		return nil
	}

	// Deliver initial identity wx-a.
	pub.Send(false, build, notify)
	if !pub.BotIDMatches("wechat", "wx-a") {
		t.Fatal("steady-state BotIDMatches(wx-a) = false, want true")
	}

	// Start delivering wx-b and hold it inside notify.
	currentID.Store("wx-b")
	sendBDone := make(chan struct{})
	go func() {
		defer close(sendBDone)
		pub.Send(false, build, notify)
	}()
	select {
	case <-secondInNotify:
	case <-time.After(5 * time.Second):
		t.Fatal("wx-b Send did not enter notify")
	}

	// Switch back to wx-a while wx-b is still in flight: BotIDMatches must NOT match cached wx-a.
	currentID.Store("wx-a")
	if pub.BotIDMatches("wechat", "wx-a") {
		close(releaseSecond)
		t.Fatal("BotIDMatches(wx-a) returned true while wx-b delivery was in flight")
	}
	sendADone := make(chan struct{})
	go func() {
		defer close(sendADone)
		pub.Send(false, build, notify)
	}()

	close(releaseSecond)
	<-sendBDone
	<-sendADone

	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(delivered, []string{"wx-a", "wx-b", "wx-a"}) {
		t.Fatalf("delivered bot IDs = %v, want [wx-a wx-b wx-a]", delivered)
	}
	if !pub.BotIDMatches("wechat", "wx-a") {
		t.Fatal("post-settle BotIDMatches(wx-a) = false, want true")
	}
}
