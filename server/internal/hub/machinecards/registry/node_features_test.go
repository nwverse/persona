package registry

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
)

// An older read pauses with the module disabled. The newer update re-enables
// it, which would be deduplicated against the initial state if it ran first.
func TestConcurrentNodeFeaturePushUsesLatestPolicy(t *testing.T) {
	var s Service[string, *busConnStub]
	var enabled atomic.Bool
	reading, resume, queued := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var sent []bool
	read := func(context.Context) ([]string, []string, bool) {
		if s.devices.nodeFeaturesMu.TryLock() {
			s.devices.nodeFeaturesMu.Unlock()
			t.Error("policy read before acquiring the push lock")
		}
		if enabled.Load() {
			return []string{"modules", "extra"}, nil, true
		}
		close(reading)
		<-resume
		return []string{"modules"}, []string{"extra"}, true
	}
	send := func(_ context.Context, features []string) {
		sent = append(sent, slices.Contains(features, "extra"))
	}
	var wg sync.WaitGroup
	wg.Go(func() { s.WithNodeFeatures(t.Context(), read, send) })
	<-reading
	enabled.Store(true)
	wg.Go(func() {
		close(queued)
		s.WithNodeFeatures(t.Context(), read, send)
	})
	<-queued
	close(resume)
	wg.Wait()
	s.WithNodeFeatures(t.Context(), read, send) // the latest policy is already installed
	if !slices.Equal(sent, []bool{false, true}) || sent[len(sent)-1] != enabled.Load() {
		t.Fatalf("node states = %v, want disabled then enabled, with no duplicate", sent)
	}
}
