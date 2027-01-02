package runtimeowner

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
)

func TestCandidateGenerationRejectsStaleRetirementAndReplacement(t *testing.T) {
	d := New()
	old := d.Add(nil)
	_ = d.Add(nil)
	h := runtimewire.Hello{Runtime: "agy", Instance: "self", CompanionHash: "old", HostPIDs: []int{11}}
	if _, err := d.Hello(old, h, nil, nil); err != nil {
		t.Fatal(err)
	}
	candidates := d.Candidates()
	if len(candidates) != 1 || candidates[0].Conn() != old {
		t.Fatal("candidate membership")
	}
	seen := candidates[0]
	seen.Hello().HostPIDs[0] = 22
	if seen.Hello().HostPIDs[0] != 11 || old.Facts().Hello().HostPIDs[0] != 11 {
		t.Fatal("shared candidate storage")
	}
	h.CompanionHash = "new"
	if _, err := d.Hello(old, h, nil, nil); err != nil {
		t.Fatal(err)
	}
	if d.RetireOutdated(seen) {
		t.Fatal("retired a refreshed connection")
	}
	var a HelloClaim
	a.Replace(seen)
	ext := d.Add(nil)
	if _, err := d.Hello(ext, runtimewire.Hello{Runtime: "agy", Instance: "another"}, nil, &a); err == nil || d.Runtime("agy") != old {
		t.Fatal("obsolete permission replaced the current connection")
	}
	if !d.RetireOutdated(d.Candidates()[0]) || len(d.Candidates()) != 0 {
		t.Fatal("failed to revoke the live candidate")
	}
	daemon := d.Open(NewOpenConn(nil).WithDaemon("agy"))
	if _, err := d.Hello(daemon, h, nil, nil); err != nil {
		t.Fatal(err)
	}
	if d.RetireOutdated(d.Candidates()[0]) {
		t.Fatal("retired a daemon")
	}
}

func TestCandidateClaimSurvivesLauncherUpdateAndOffered(t *testing.T) {
	// Replacement and yield claims remain valid across routine runtime.launchers and Offered capGen bumps.
	for _, mode := range []string{"replace", "yield", "retire"} {
		t.Run(mode, func(t *testing.T) {
			d := New()
			old := d.Add(nil)
			h := runtimewire.Hello{Runtime: "agy", Instance: "builtin-1", CompanionHash: "h1"}
			if _, err := d.Hello(old, h, nil, nil); err != nil {
				t.Fatal(err)
			}
			seen := d.Candidates()[0]
			if !d.SetLaunchers(old, []runtimewire.Launcher{{Name: "agy", Agent: "agy"}}) {
				t.Fatal("SetLaunchers rejected active peer")
			}
			old.Offered(true, true)
			if old.Facts().CapGen() == seen.Identity().CapGen() {
				t.Fatal("expected SetLaunchers and Offered to advance capGen")
			}

			switch mode {
			case "replace":
				var claim HelloClaim
				claim.Replace(seen)
				ext := d.Add(nil)
				stale, err := d.Hello(ext, runtimewire.Hello{Runtime: "agy", Instance: "ext-1"}, nil, &claim)
				if err != nil {
					t.Fatalf("Replace failed after capGen bump: %v", err)
				}
				if len(stale) != 1 || stale[0] != old || d.Runtime("agy") != ext {
					t.Fatalf("unexpected takeover result: stale=%v runtime=%v", stale, d.Runtime("agy"))
				}
			case "yield":
				var claim HelloClaim
				claim.Yield(seen, false)
				ext := d.Add(nil)
				stale, err := d.Hello(ext, runtimewire.Hello{Runtime: "agy-ext", Instance: "ext-1"}, nil, &claim)
				if err != nil {
					t.Fatalf("Yield failed after capGen bump: %v", err)
				}
				if len(stale) != 1 || stale[0] != old {
					t.Fatalf("unexpected yield result: stale=%v", stale)
				}
			case "retire":
				if !d.RetireOutdated(seen) || len(d.Candidates()) != 0 {
					t.Fatal("RetireOutdated rejected candidate after capGen bump")
				}
			}
		})
	}

	// A repeat hello on the same connection still advances helloGen and invalidates an older CandidateView.
	d := New()
	old := d.Add(nil)
	h := runtimewire.Hello{Runtime: "agy", Instance: "builtin-1", CompanionHash: "h1"}
	if _, err := d.Hello(old, h, nil, nil); err != nil {
		t.Fatal(err)
	}
	seen := d.Candidates()[0]
	if _, err := d.Hello(old, h, nil, nil); err != nil {
		t.Fatal(err)
	}
	if d.RetireOutdated(seen) {
		t.Fatal("RetireOutdated must reject a candidate from an earlier hello generation")
	}
	var claim HelloClaim
	claim.Yield(seen, false)
	ext := d.Add(nil)
	if _, err := d.Hello(ext, runtimewire.Hello{Runtime: "agy-ext", Instance: "ext-1"}, nil, &claim); err == nil {
		t.Fatal("Yield must reject a candidate from an earlier hello generation")
	}
}
