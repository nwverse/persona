package main

import (
	"testing"

	"github.com/nwverse/persona/server/internal/link"
)

func TestBrowserMenuCommand(t *testing.T) {
	f := newFakeEnv(t)
	setTerminalLanguage(t, "en")
	f.pairHere(t)
	browserMenuCmd(f.env, nil)
	if got, want := f.out.String(), "off\n"; got != want {
		t.Fatalf("initial output = %q, want %q", got, want)
	}

	f.out.Reset()
	if err := browserMenuCmd(f.env, []string{"on"}); err != nil {
		t.Fatal(err)
	}
	if c, err := link.Read(f.configPath()); err != nil || !c.ShowBrowserInMenu {
		t.Fatalf("preference after on = %+v, %v", c, err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("setting the menu preference ran commands: %v", f.calls)
	}

	f.out.Reset()
	if err := browserMenuCmd(f.env, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := f.out.String(), "on\n"; got != want {
		t.Fatalf("enabled output = %q, want %q", got, want)
	}
	if err := browserMenuCmd(f.env, []string{"sideways"}); err != errUsage {
		t.Fatalf("invalid argument error = %v, want errUsage", err)
	}
}

func TestBrowserMenuCommandRequiresPairing(t *testing.T) {
	f := newFakeEnv(t)
	if err := browserMenuCmd(f.env, []string{"on"}); err == nil {
		t.Fatal("unpaired config accepted the menu preference")
	}
}
