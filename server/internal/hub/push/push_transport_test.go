package push

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

// A failed enrollment is never sent to, and a renewed relay grant the database did not take is reported and not kept.
func TestRegistrationBackgroundWritesKeepRunning(t *testing.T) {
	p := newPusher(nil, t.Logf)
	failure := errors.New("database write failed")
	p.store = &deviceStore{gradingStore: newGradingStore(), onUpsert: func(db.Device) error { return failure }}
	d := Device{DeviceID: "phone", APNSToken: "token", Topic: "app.example", RelayURL: "https://relay.example.com", RelayGrant: "old"}
	if err := p.register(d); !errors.Is(err, failure) {
		t.Fatalf("register error: %v", err)
	}
	p.relay = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"grant":"renewed"}`))}, nil
	})}
	if _, ok := p.DeviceByID(d.DeviceID); ok {
		t.Fatal("failed enrollment became sendable")
	}
	// Renewal belongs to an already committed registration, not the failed one.
	p.mu.Lock()
	p.devices[d.DeviceID] = d
	p.mu.Unlock()
	renewed, err := p.renewGrant(d)
	if !errors.Is(err, failure) || renewed.RelayGrant != "old" {
		t.Fatalf("renewal did not report persistence failure: %+v, %v", renewed, err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
