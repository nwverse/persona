package recordinghost

import (
	"testing"

	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/recordinghost/transcribeport"
)

// TestServiceServesTheRegisteredID proves the served plugin id is the one the
// composition root registers, not a hardcoded recording id: a fictional id gets
// the same bind/credential/revoke path, and other ids are untouched.
func TestServiceServesTheRegisteredID(t *testing.T) {
	const id = "fictional-audio-plugin"
	svc := New(id, shortTempDir(t),
		WithProvider(func() HostPorts { return &bridgeProviderFake{} }),
		WithLogf(t.Logf))
	if admission := svc.Start(); admission != nil {
		t.Fatal("provider without audio admission returned one")
	}
	defer svc.Close()

	var spec host.Spec
	svc.BindRun(id, &spec)
	if spec.StartEnv == nil || spec.Observe == nil {
		t.Fatal("registered id did not receive run wiring")
	}
	env := spec.StartEnv()
	if svc.transcription == nil {
		t.Fatal("transcription bridge not started")
	}
	t.Logf("env=%v", env)
	if tokenFromEnv(env, transcribeport.EnvToken) == "" {
		t.Fatal("registered id received no transcription grant")
	}

	// The same lifecycle revokes through the generic seam.
	svc.RevokeRun(id)
	if _, _, ok := svc.RunCredential(id, 1); ok {
		t.Fatal("credential survived RevokeRun")
	}

	// A different extension id is never wired.
	var other host.Spec
	svc.BindRun("some-other-plugin", &other)
	if other.StartEnv != nil || other.Observe != nil {
		t.Fatal("unregistered extension received run wiring")
	}
}
