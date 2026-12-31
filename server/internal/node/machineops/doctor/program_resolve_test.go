package doctor_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
)

func servePingSocket(t *testing.T, sock string, reply map[string]any) {
	t.Helper()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	payload, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	payload = append(payload, '\n')
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				buf := make([]byte, 256)
				_, _ = conn.Read(buf)
				_, _ = conn.Write(payload)
			}(c)
		}
	}()
}

func TestResolveNodeProgram(t *testing.T) {
	root, err := os.MkdirTemp("", "prog")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })

	dir := filepath.Join(root, ".persona")
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	personadBin := filepath.Join(binDir, doctor.ExecName("personad"))
	nodeBin := filepath.Join(binDir, doctor.ExecName("persona-node"))
	for _, p := range []string{personadBin, nodeBin} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Ping reporting runnable bin selects that bin directly.
	sockWithBin := filepath.Join(root, "b.sock")
	servePingSocket(t, sockWithBin, map[string]any{"ok": true, "program": "persona-node", "bin": nodeBin})
	if got := doctor.ResolveNodeProgram(context.Background(), sockWithBin, root, dir, personadBin); got != nodeBin {
		t.Fatalf("ping with bin = %q, want %q", got, nodeBin)
	}

	// Ping reporting program=persona-node without bin resolves sibling persona-node.
	sockProgOnly := filepath.Join(root, "p.sock")
	servePingSocket(t, sockProgOnly, map[string]any{"ok": true, "program": "persona-node"})
	if got := doctor.ResolveNodeProgram(context.Background(), sockProgOnly, root, dir, personadBin); got != nodeBin {
		t.Fatalf("ping program=persona-node = %q, want %q", got, nodeBin)
	}

	// Ping reporting program=personad keeps selfBin even when persona-node exists beside it.
	sockDaemon := filepath.Join(root, "d.sock")
	servePingSocket(t, sockDaemon, map[string]any{"ok": true, "program": "personad"})
	if got := doctor.ResolveNodeProgram(context.Background(), sockDaemon, root, dir, personadBin); got != personadBin {
		t.Fatalf("ping program=personad = %q, want %q", got, personadBin)
	}

	// Offline split-binary install resolves sibling unless PERSONA_SPLIT_PROGRAMS=0.
	missingSock := filepath.Join(root, "missing.sock")
	if got := doctor.ResolveNodeProgram(context.Background(), missingSock, root, dir, personadBin); got != nodeBin {
		t.Fatalf("offline split = %q, want %q", got, nodeBin)
	}
	t.Setenv("PERSONA_SPLIT_PROGRAMS", "0")
	if !doctor.SplitProgramsDisabled() {
		t.Fatal("expected SplitProgramsDisabled=true")
	}
	if got := doctor.ResolveNodeProgram(context.Background(), missingSock, root, dir, personadBin); got != personadBin {
		t.Fatalf("offline split disabled = %q, want %q", got, personadBin)
	}
}

func TestIsDaemonProgramAndExecHelpers(t *testing.T) {
	if !doctor.IsDaemonProgram("/usr/local/bin/personad") || !doctor.IsDaemonProgram(filepath.Join("bin", "personad.EXE")) {
		t.Fatal("personad must be recognized as daemon program")
	}
	if doctor.IsDaemonProgram("/usr/local/bin/persona-node") || doctor.IsDaemonProgram("") {
		t.Fatal("non-daemon program misclassified")
	}
	if runtime.GOOS != "windows" && doctor.ExecName("persona-node") != "persona-node" {
		t.Fatalf("unexpected ExecName on %s: %q", runtime.GOOS, doctor.ExecName("persona-node"))
	}
	if doctor.IsExecutableFileInfo(nil) {
		t.Fatal("nil FileInfo must not be executable")
	}
}
