// Test overlay: run the real setup service and reopen the existing serialized test store.
package onboarding

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type nativeReply struct {
	Enabled   bool                                                                  `json:"enabled"`
	Status    assistantwire.OnboardingStatus                                        `json:"status"`
	Next      assistantwire.OnboardingStepID                                        `json:"next"`
	Steps     map[assistantwire.OnboardingStepID]assistantwire.OnboardingStepStatus `json:"steps"`
	Receipt   assistantwire.OnboardingReceiptID                                     `json:"receipt,omitempty"`
	Duplicate bool                                                                  `json:"duplicate"`
	Writes    int                                                                   `json:"writes"`
}

func nativeTrace(t *testing.T, trace fixtureCase) []nativeReply {
	t.Helper()
	store := newMemoryStore(trace.Enabled)
	service := newFixtureService(store)
	replies := []nativeReply{}
	for _, op := range trace.Operations {
		owner := assistantwire.OnboardingOwnerID(op.Owner)
		device := assistantwire.OnboardingDeviceID(op.Device)
		key := assistantwire.OnboardingReceiptID(op.Receipt)
		var r assistantwire.OnboardingReply
		var err error
		before := store.writeCount()
		switch op.Op {
		case "restart":
			store = store.reopen()
			service = newFixtureService(store)
			continue
		case "start":
			r, err = service.Start(t.Context(), owner, assistantwire.OnboardingStartRequest{DeviceID: device, ReceiptID: key})
		case "resume":
			r, err = service.Resume(t.Context(), owner)
		case "complete", "skip":
			req := assistantwire.OnboardingStepRequest{DeviceID: device, ReceiptID: key, StepID: assistantwire.OnboardingStepID(op.Step)}
			if op.Op == "complete" {
				r, err = service.Complete(t.Context(), owner, req)
			} else {
				r, err = service.Skip(t.Context(), owner, req)
			}
		default:
			t.Fatalf("unknown setup operation %s", op.Op)
		}
		if err != nil {
			if before != store.writeCount() || !(errors.Is(err, ErrStepOrder) || errors.Is(err, ErrStepSettled) ||
				errors.Is(err, ErrReceiptConflict) || errors.Is(err, ErrNotStarted)) {
				t.Fatalf("unexpected setup failure: %v", err)
			}
			return nil // a refused trace, distinct from the successful empty array
		}
		reply := nativeReply{Enabled: r.State.Enabled, Status: r.State.Status, Next: r.State.NextStepID,
			Steps: make(map[assistantwire.OnboardingStepID]assistantwire.OnboardingStepStatus), Duplicate: r.Duplicate, Writes: store.writeCount()}
		for _, step := range r.State.Steps {
			reply.Steps[step.ID] = step.Status
		}
		if r.Receipt != nil {
			reply.Receipt = r.Receipt.ID
		}
		replies = append(replies, reply)
	}
	return replies
}

func TestNativeSetupReplay(t *testing.T) {
	dir := os.Getenv("PERSONA_PROJECTION_DIR")
	raw, err := os.ReadFile(filepath.Join(dir, "traces.json"))
	if err != nil {
		t.Fatal(err)
	}
	var traces []fixtureCase
	if err := json.Unmarshal(raw, &traces); err != nil {
		t.Fatal(err)
	}
	results := make([][]nativeReply, len(traces))
	for i, trace := range traces {
		results[i] = nativeTrace(t, trace)
	}
	out, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "setup-results.json"), out, 0600); err != nil {
		t.Fatal(err)
	}
}
