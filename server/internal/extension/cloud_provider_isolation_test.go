package extension

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// installCloudProvider installs the provider extensions/<id> of this repository from its own manifest, as its package
// carries it (without the fields only the source and the market hold), with a stand-in for its program.
func installCloudProvider(t *testing.T, r *Registry, id string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "extensions", id, ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, sourceOnly := range []string{"icon", "tags", "categories"} {
		delete(m, sourceOnly)
	}
	program, _ := m["runtime"].(map[string]any)["command"].(map[string]any)[platform].(string)
	if program == "" {
		t.Skipf("%s has no program for %s", id, platform)
	}
	dir := t.TempDir()
	packaged, _ := json.Marshal(m)
	if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(program)), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, program), []byte("#!/bin/sh\n"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, ManifestFile), packaged, 0o644)
	pv, err := r.Preview(context.Background(), "dir:"+dir, "")
	if err != nil {
		t.Fatalf("%s: %v", id, err)
	}
	if _, err := r.Install(context.Background(), pv.ID, pv.Digest, "cli"); err != nil {
		t.Fatalf("%s: %v", id, err)
	}
}

// Two cloud providers installed side by side, from their real manifests: each is handed its own secret and never the
// other's, also when a row of the other's name sits under its own id; neither can be given a secret it does not
// declare; and one switched off stops being a provider while the other stays one, its secret kept for when it is
// switched on again.
func TestCloudProvidersAreIsolated(t *testing.T) {
	store := newMemStore()
	r := NewRegistry(t.TempDir(), store, rot13{}, 202612270000) // a hub new enough for the providers' engines.persona
	ctx := context.Background()
	const github, instabox = "cloud-codespaces", "cloud-instabox"
	installCloudProvider(t, r, github)
	installCloudProvider(t, r, instabox)
	if err := r.SetSecret(ctx, github, "github_token", "github-pat-of-the-owner", "device:x"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetSecret(ctx, instabox, "instabox_api_key", "ibk-key-of-the-owner", "device:x"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetSecret(ctx, github, "instabox_api_key", "x-x-x-x", "device:x"); err == nil {
		t.Fatal("a provider was given a secret it does not declare")
	}
	// A row that should not be there: the other provider's secret name under this provider's id.
	store.secrets[github]["instabox_api_key"] = store.secrets[instabox]["instabox_api_key"]

	handed := func(id string) map[string]string {
		t.Helper()
		s, err := r.Secrets(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := handed(github); len(s) != 1 || s["github_token"] != "github-pat-of-the-owner" {
		t.Fatalf("%s is handed %d secrets: %v", github, len(s), slices.Sorted(keysOf(s)))
	}
	if s := handed(instabox); len(s) != 1 || s["instabox_api_key"] != "ibk-key-of-the-owner" {
		t.Fatalf("%s is handed %d secrets: %v", instabox, len(s), slices.Sorted(keysOf(s)))
	}

	on := func() map[string]bool {
		out := map[string]bool{}
		r.EachCloudHost(func(ext string, it CloudHostItem, on bool) { out[ext+"/"+string(it.ID)] = on })
		return out
	}
	if got := on(); len(got) != 2 || !got[github+"/codespaces"] || !got[instabox+"/instabox"] {
		t.Fatalf("the providers %v", got)
	}
	if err := r.SetEnabled(ctx, instabox, false, "device:x"); err != nil {
		t.Fatal(err)
	}
	if got := on(); len(got) != 2 || !got[github+"/codespaces"] || got[instabox+"/instabox"] {
		t.Fatalf("with %s switched off: %v", instabox, got)
	}
	if s := handed(github); len(s) != 1 {
		t.Fatalf("%s lost or gained a secret when %s was switched off: %v", github, instabox, slices.Sorted(keysOf(s)))
	}
	if err := r.SetEnabled(ctx, instabox, true, "device:x"); err != nil {
		t.Fatal(err)
	}
	if s := handed(instabox); !on()[instabox+"/instabox"] || s["instabox_api_key"] != "ibk-key-of-the-owner" {
		t.Fatalf("%s switched on again: on %v, %d secrets", instabox, on(), len(s))
	}
}

func keysOf(m map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}
