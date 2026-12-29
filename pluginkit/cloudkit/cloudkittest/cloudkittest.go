// Package cloudkittest is what the adapters' tests share: holding an answer to cloud.schema.json and looking for
// credentials in what would leave the program.
package cloudkittest

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit/cloudkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Valid holds v, the answer of the call (cloud.instances, cloud.instance, cloud.action or cloud.snapshots), to its
// schema definition and returns its JSON.
func Valid(t testing.TB, call string, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("%s: marshal: %v", call, err)
	}
	if err := wire.ValidateResult(call, raw); err != nil {
		t.Fatalf("%s: the answer breaks the schema: %v\n%s", call, err, raw)
	}
	return raw
}

// NoLeak fails when any of secrets appears in what (an answer's JSON, an error's text, a log).
func NoLeak(t testing.TB, what string, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if s != "" && strings.Contains(what, s) {
			t.Fatalf("a credential leaked: %q appears in %q", s, what)
		}
	}
}

// Code is the cloud error code of err as it would go on the wire ("" for nil): an *ext.Error's code, or a
// *cloudkit.Error's.
func Code(err error) wire.CloudErrorCode {
	switch e := err.(type) {
	case nil:
		return ""
	case *ext.Error:
		return wire.CloudErrorCode(e.Code)
	case *cloudkit.Error:
		return e.Code
	}
	return wire.CloudErrorCodeFailed
}

// Provider wraps adapter as the program does, with secrets registered for redaction and custom as the manifest's
// custom actions.
func Provider(adapter cloudkit.Adapter, custom map[wire.CloudCustomActionID]wire.CloudSafety, secrets ...string) *cloudkit.Provider {
	r := &cloudkit.Redactor{}
	r.Add(secrets...)
	return cloudkit.NewProvider(adapter, cloudkit.Options{ID: "test", Custom: custom, Redactor: r})
}

// CheckProfile holds a provider's cloud-provider.json to its manifest and its adapter: the profile's hosts are exactly
// the manifest's permissions.network, and it claims offers, create and delete exactly when the adapter implements them.
// It returns the profile for the test's own assertions.
func CheckProfile(t testing.TB, profile, manifest []byte, adapter cloudkit.Adapter) cloudkit.Profile {
	t.Helper()
	p, err := cloudkit.ParseProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Permissions struct {
			Network []string `json:"network"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatalf("the manifest: %v", err)
	}
	if got, want := strings.Join(sortedCopy(p.Hosts), " "), strings.Join(sortedCopy(m.Permissions.Network), " "); got != want {
		t.Fatalf("the profile's hosts %q are not the manifest's permissions.network %q", got, want)
	}
	_, offers := adapter.(cloudkit.Offerer)
	_, creates := adapter.(cloudkit.Creator)
	_, deletes := adapter.(cloudkit.Deleter)
	for word, has := range map[string]bool{"offers": offers, "create": creates, "delete": deletes} {
		if slices.Contains(p.Capabilities, word) != has {
			t.Fatalf("the profile's capability %q is %v but the adapter's is %v", word, !has, has)
		}
	}
	return p
}

func sortedCopy(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}
