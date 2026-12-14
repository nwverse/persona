package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// grantHome is a home directory with a project folder, a helper program and the credential and Persona folders a
// grant must never reach.
func grantHome(t *testing.T) (home, project, helper string) {
	t.Helper()
	home = t.TempDir()
	project = filepath.Join(home, "Projects", "site")
	helper = filepath.Join(home, "Applications", "helper", "ax-helper")
	for _, d := range []string{project, filepath.Dir(helper), filepath.Join(home, ".ssh"), filepath.Join(home, ".persona"),
		filepath.Join(home, "Library", "Keychains"), filepath.Join(home, ".claude")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(helper, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".netrc"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return home, project, helper
}

func TestResolveGrantAcceptsExactPaths(t *testing.T) {
	home, project, helper := grantHome(t)
	got, err := ResolveGrant(home, Grant{Read: []string{project, project}, Exec: []string{helper}})
	if err != nil {
		t.Fatal(err)
	}
	realProject, _ := filepath.EvalSymlinks(project)
	realHelper, _ := filepath.EvalSymlinks(helper)
	if len(got) != 2 || got[0] != (GrantedPath{Path: project, Real: realProject}) ||
		got[1] != (GrantedPath{Path: helper, Real: realHelper, Exec: true}) {
		t.Fatalf("%+v", got)
	}
	if got, err := ResolveGrant(home, Grant{}); err != nil || got != nil {
		t.Fatalf("an empty grant must change nothing: %v %v", got, err)
	}
}

func TestResolveGrantRefuses(t *testing.T) {
	home, project, helper := grantHome(t)
	if err := os.Symlink(home, filepath.Join(home, "Projects", "all")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(home, "Projects", "keys")); err != nil {
		t.Fatal(err)
	}
	loose := filepath.Join(home, "Applications", "loose")
	if err := os.WriteFile(loose, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o777); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(home, "shared")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	inShared := filepath.Join(shared, "tool")
	if err := os.WriteFile(inShared, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(project, "notes.txt")
	if err := os.WriteFile(plain, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		g    Grant
		want string
	}{
		{"empty", Grant{Read: []string{""}}, "is empty"},
		{"relative", Grant{Read: []string{"Projects/site"}}, "not an absolute path"},
		{"tilde", Grant{Read: []string{"~/Projects"}}, "not an absolute path"},
		{"traversal", Grant{Read: []string{project + "/../../.ssh"}}, "not clean"},
		{"trailing slash", Grant{Read: []string{project + "/"}}, "not clean"},
		{"double slash", Grant{Read: []string{home + "//Projects"}}, "not clean"},
		{"glob", Grant{Read: []string{home + "/*"}}, "glob characters"},
		{"brace glob", Grant{Read: []string{home + "/{a,b}"}}, "glob characters"},
		{"control", Grant{Read: []string{project + "\n(allow default)"}}, "control characters"},
		{"root", Grant{Read: []string{"/"}}, "root folder"},
		{"home", Grant{Read: []string{home}}, "home directory or a folder above it"},
		{"above home", Grant{Read: []string{filepath.Dir(home)}}, "home directory or a folder above it"},
		{"ssh", Grant{Read: []string{filepath.Join(home, ".ssh")}}, "credential or Persona state folder"},
		{"ssh by case", Grant{Read: []string{filepath.Join(home, ".SSH")}}, "credential or Persona state folder"},
		{"persona state", Grant{Read: []string{filepath.Join(home, ".persona")}}, "credential or Persona state folder"},
		{"library holds keychains", Grant{Read: []string{filepath.Join(home, "Library")}}, "credential or Persona state folder"},
		{"credential file", Grant{Read: []string{filepath.Join(home, ".netrc")}}, "credential file"},
		{"folder holding a credential file", Grant{Read: []string{filepath.Join(home, ".claude")}}, "credential file"},
		{"missing", Grant{Read: []string{filepath.Join(home, "nope")}}, "does not exist"},
		{"link to home", Grant{Read: []string{filepath.Join(home, "Projects", "all")}}, "leads to"},
		{"link to ssh", Grant{Read: []string{filepath.Join(home, "Projects", "keys")}}, "leads to"},
		{"exec a folder", Grant{Exec: []string{project}}, "not an executable regular file"},
		{"exec not executable", Grant{Exec: []string{plain}}, "not an executable regular file"},
		{"exec world-writable", Grant{Exec: []string{loose}}, "writable by group or others"},
		{"exec in a shared folder", Grant{Exec: []string{inShared}}, "folder writable by group or others"},
		{"one bad path refuses all", Grant{Read: []string{project}, Exec: []string{helper, home}}, "home directory"},
		{"too many", Grant{Read: make([]string, maxGrantRead+1)}, "at most"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ResolveGrant(home, c.g)
			if !errors.Is(err, ErrGrant) || !strings.Contains(err.Error(), c.want) || got != nil {
				t.Fatalf("got %v, %v; want a refusal with %q", got, err, c.want)
			}
		})
	}
	if _, err := ResolveGrant("", Grant{Read: []string{project}}); !errors.Is(err, ErrGrant) {
		t.Fatalf("no home: %v", err)
	}
}

// The default profile is byte for byte the same without grants; grants only add read (and a helper's exec) rules,
// after every denial, and never a write or network rule.
func TestDarwinProfileGrants(t *testing.T) {
	home, project, helper := grantHome(t)
	t.Setenv("HOME", home)
	plan := Plan{Command: "/x/pkg/bin/notes", Pkg: "/x/pkg", Data: t.TempDir(), Run: "/x/run", ProxyURL: "http://ext:c@127.0.0.1:40001"}
	_, base, _ := Darwin(plan)
	plan.Grants = nil
	if _, again, _ := Darwin(plan); again[1] != base[1] {
		t.Fatal("profile without grants changed")
	}
	grants, err := ResolveGrant(home, Grant{Read: []string{project}, Exec: []string{helper}})
	if err != nil {
		t.Fatal(err)
	}
	plan.Grants = grants
	_, args, _ := Darwin(plan)
	profile := args[1]
	if !strings.HasPrefix(profile, base[1]) {
		t.Fatalf("grants must only append to the default profile:\n%s", profile)
	}
	added := strings.TrimPrefix(profile, base[1])
	for _, want := range []string{
		`(allow file-read* (subpath ` + quoteSB(grants[0].Real) + `))`,
		`(allow file-read* (literal ` + quoteSB(grants[1].Real) + `))`,
		`(allow process-exec (literal ` + quoteSB(grants[1].Real) + `))`,
	} {
		if !strings.Contains(added, want) {
			t.Errorf("no %s in\n%s", want, added)
		}
	}
	for _, never := range []string{"file-write", "network", "allow default", "(subpath " + quoteSB(home) + ")"} {
		if strings.Contains(added, never) {
			t.Errorf("grant rules must not contain %q:\n%s", never, added)
		}
	}
	if strings.Count(profile, "(deny file-read* (subpath") != 1 || !strings.Contains(profile, "(deny file-write*)") {
		t.Errorf("denials changed:\n%s", profile)
	}
}

func quoteSB(s string) string {
	r, _ := filepath.EvalSymlinks(s)
	if r == "" {
		r = s
	}
	return `"` + strings.ReplaceAll(strings.ReplaceAll(r, `\`, `\\`), `"`, `\"`) + `"`
}

// TestDarwinGrantForReal reads a granted file and an ungranted one in the same home directory under sandbox-exec, and
// tries to write into the granted folder: only the granted read goes through.
func TestDarwinGrantForReal(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("darwin only")
	}
	if sup := Probe(); !sup.SandboxExec {
		t.Skip("no sandbox here: " + sup.Why)
	}
	home, project, _ := grantHome(t)
	t.Setenv("HOME", home)
	granted, other := filepath.Join(project, "granted.txt"), filepath.Join(home, "Projects", "other.txt")
	for _, f := range []string{granted, other} {
		if err := os.WriteFile(f, []byte("synthetic"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	grants, err := ResolveGrant(home, Grant{Read: []string{project}})
	if err != nil {
		t.Fatal(err)
	}
	run := func(command string, args ...string) error {
		plan := Plan{Command: command, Args: args, Data: t.TempDir(), Run: t.TempDir(), ProxyURL: "http://127.0.0.1:1", Grants: grants}
		name, a, env := Darwin(plan)
		cmd := exec.Command(name, a...)
		cmd.Env = append(os.Environ(), env...)
		return cmd.Run()
	}
	if err := run("/bin/cat", granted); err != nil {
		t.Errorf("granted read refused: %v", err)
	}
	if err := run("/bin/cat", other); err == nil {
		t.Error("ungranted read in the home directory went through")
	}
	if err := run("/usr/bin/touch", filepath.Join(project, "new")); err == nil {
		t.Error("write into a read grant went through")
	}
}
