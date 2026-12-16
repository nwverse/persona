package cardpolicy

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func historyRepo(cwd, root, common string) proto.RepositoryIdentity {
	return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: root, CommonDir: common}
}

func historyNonRepo(cwd string) proto.RepositoryIdentity {
	return proto.RepositoryIdentity{Version: 1, PathResolved: true, NonRepoVerified: true, Cwd: cwd}
}

func historyRead(ids map[string]proto.RepositoryIdentity) func(string) (proto.RepositoryIdentity, bool) {
	return func(dir string) (proto.RepositoryIdentity, bool) {
		id, ok := ids[dir]
		return id, ok
	}
}

func historyJSON(t *testing.T, scopes []RevokedScope) string {
	t.Helper()
	raw, err := json.Marshal(scopes)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// overCapWith returns fillers on box such that fillers+sc is just over the byte cap and fillers alone fit.
func overCapWith(t *testing.T, sc RevokedScope) []RevokedScope {
	t.Helper()
	mk := func(i, pad int) RevokedScope {
		dir := fmt.Sprintf("/fill/%02d-%s", i, strings.Repeat("f", pad))
		id := historyNonRepo(dir)
		f, _ := NewRevokedScope("box", dir, &id)
		return f
	}
	var fillers []RevokedScope
	for i := 0; len(historyJSON(t, append(slices.Clone(fillers), sc))) <= MaxRevokedScopesBytes; i++ {
		fillers = append(fillers, mk(i, 120))
	}
	if len(fillers) > MaxRevokedScopes-1 || len(historyJSON(t, fillers)) > MaxRevokedScopesBytes {
		t.Fatalf("fillers do not fit: %d entries", len(fillers))
	}
	return fillers
}

// A nested independent repository or a submodule physically inside a revoked directory stays held after
// byte-cap compaction, and so does every path under a base-written overflowed entry.
func TestCompactedRevocationStillHoldsNestedRepositories(t *testing.T) {
	long := "/real/" + strings.Repeat("L", 400) + "/app"
	nested, sub := long+"/vendor/lib", long+"/modules/sub"
	ids := map[string]proto.RepositoryIdentity{
		nested:          historyRepo(nested, nested, nested+"/.git"),
		sub:             historyRepo(sub, sub, long+"/.git/modules/sub"),
		long + "/inner": historyRepo(long+"/inner", long, long+"/.git"),
		"/other/repo":   historyRepo("/other/repo", "/other/repo", "/other/repo/.git"),
		"/other/plain":  historyNonRepo("/other/plain"),
	}
	appID := historyRepo(long, long, long+"/.git")
	app, _ := NewRevokedScope("box", "/code/app", &appID)
	bounded := boundRevokedScopes(append(overCapWith(t, app), app))
	raw := historyJSON(t, bounded)
	if len(raw) > MaxRevokedScopesBytes || strings.Contains(raw, "machine_fallback") || strings.Contains(raw, long) {
		t.Fatalf("compaction did not shrink the app entry within the cap: bytes=%d fallback=%v", len(raw), strings.Contains(raw, "machine_fallback"))
	}
	for _, dir := range []string{nested, sub, long + "/inner"} {
		if got := MatchRevokedScopes(bounded, "box", []string{dir}, historyRead(ids)); got != ScopeMatch {
			t.Fatalf("path %.60s... inside the compacted revoked directory = %v, want ScopeMatch", strings.TrimPrefix(dir, long), got)
		}
	}
	for _, dir := range []string{"/other/repo", "/other/plain"} {
		if got := MatchRevokedScopes(bounded, "box", []string{dir}, historyRead(ids)); got != ScopeNoMatch {
			t.Fatalf("unrelated %s after compaction = %v, want ScopeNoMatch", dir, got)
		}
	}

	// An entry an older hub wrote with overflowed=true has no physical path left: it holds everything on box.
	var legacy RevokedScope
	if err := json.Unmarshal([]byte(`{"machine_id":"box","directory":"/code/app","common_dir_hash":"`+commonDirDigest(long+"/.git")+`","is_repo":true,"has_identity":true,"overflowed":true}`), &legacy); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{nested, sub} {
		if got := MatchRevokedScopes([]RevokedScope{legacy}, "box", []string{dir}, historyRead(ids)); got == ScopeNoMatch {
			t.Fatalf("nested repo under a base-written overflowed entry = %v, want a hold", got)
		}
	}
}

// Once a machine is a fallback marker, every revocation it absorbs reseals it, so keys confirmed before a
// revocation stop matching; recollapsing different history never reuses an earlier key.
func TestFallbackMarkerResealsOnEveryAbsorbedRevocation(t *testing.T) {
	var marker RevokedScope
	if err := json.Unmarshal([]byte(`{"machine_id":"box","directory":"*","overflowed":true,"machine_fallback":true}`), &marker); err != nil {
		t.Fatal(err)
	}
	before := marker.Key()
	x, _ := NewRevokedScope("box", "/code/x", nil)
	after := AppendRevokedScope([]RevokedScope{marker}, x)
	if len(after) != 1 || after[0].Key() == before {
		t.Fatalf("absorbing /code/x kept the marker key: len=%d", len(after))
	}
	y, _ := NewRevokedScope("box", "/code/y", nil)
	again := AppendRevokedScope(after, y)
	if again[0].Key() == after[0].Key() || again[0].Key() == before {
		t.Fatal("absorbing /code/y did not reseal the marker")
	}
	// A card confirmed before /code/x was absorbed is held again (readable and unreadable targets alike).
	confirmed := []string{before, UnverifiedTargetKey("box", "/code/x")}
	readable := historyRead(map[string]proto.RepositoryIdentity{"/code/x": historyRepo("/code/x", "/code/x", "/code/x/.git")})
	for name, read := range map[string]func(string) (proto.RepositoryIdentity, bool){"readable": readable, "unreadable": historyRead(nil)} {
		if got, keys := MatchedRevokedScopeKeysWith(FilterRevokedScopes(after, confirmed), confirmed, "box", []string{"/code/x"}, read); got != ScopeUnknown || !slices.Contains(keys, after[0].Key()) {
			t.Fatalf("%s /code/x with a pre-revocation confirmation = (%v, %v), want ScopeUnknown with the resealed key", name, got, keys)
		}
	}

	// Two different histories collapsed by the entry cap never share a marker key.
	collapse := func(prefix string) RevokedScope {
		var list []RevokedScope
		for i := range MaxRevokedScopes + 1 {
			sc, _ := NewRevokedScope("box", fmt.Sprintf("/%s/%02d", prefix, i), nil)
			list = append(list, sc)
		}
		out := boundRevokedScopes(list)
		if len(out) != 1 || !out[0].machineFallback {
			t.Fatalf("expected one marker, got %s", historyJSON(t, out))
		}
		return out[0]
	}
	if collapse("a").Key() == collapse("b").Key() {
		t.Fatal("different collapsed histories produced the same marker key")
	}
}

// A history written by the base code stores a retargeted grant as two entries for the same directory,
// so 40 revoked grants made 80 entries. The first update after upgrade, even for another machine, merges
// those pairs instead of collapsing the machine into a fallback marker.
func TestBaseTwoSlotHistoryMergesBeforeFallback(t *testing.T) {
	var base []RevokedScope
	ids := map[string]proto.RepositoryIdentity{}
	for i := range 40 {
		dir := fmt.Sprintf("/code/%02d", i)
		var a, b string
		if i%2 == 0 {
			a = fmt.Sprintf(`{"machine_id":"box","directory":%q,"resolved_cwd":"/real/a%02d","common_dir_hash":%q,"is_repo":true,"has_identity":true}`, dir, i, commonDirDigest(fmt.Sprintf("/real/a%02d/.git", i)))
			b = fmt.Sprintf(`{"machine_id":"box","directory":%q,"resolved_cwd":"/real/b%02d","common_dir_hash":%q,"is_repo":true,"has_identity":true}`, dir, i, commonDirDigest(fmt.Sprintf("/real/b%02d/.git", i)))
		} else {
			a = fmt.Sprintf(`{"machine_id":"box","directory":%q,"resolved_cwd":%q,"has_identity":true}`, dir, dir)
			b = fmt.Sprintf(`{"machine_id":"box","directory":%q,"resolved_cwd":"/moved/%s/%02d","has_identity":true}`, dir, strings.Repeat("m", 120), i)
		}
		for _, raw := range []string{a, b} {
			var sc RevokedScope
			if err := json.Unmarshal([]byte(raw), &sc); err != nil {
				t.Fatal(err)
			}
			base = append(base, sc)
		}
	}
	out := UpdateRevokedScopes(base, [][2]string{{"other", "/x/y"}}, nil, func(m, d string) (proto.RepositoryIdentity, bool) {
		return historyNonRepo(d), true
	})
	raw := historyJSON(t, out)
	if strings.Contains(raw, "machine_fallback") || len(out) != 41 || len(raw) > MaxRevokedScopesBytes {
		t.Fatalf("upgrade collapsed or kept base pairs: count=%d bytes=%d fallback=%v", len(out), len(raw), strings.Contains(raw, "machine_fallback"))
	}
	ids["/wt/a04"] = historyRepo("/wt/a04", "/wt/a04", "/real/a04/.git")
	ids["/wt/b06"] = historyRepo("/wt/b06", "/wt/b06", "/real/b06/.git")
	movedSub := fmt.Sprintf("/moved/%s/05/sub", strings.Repeat("m", 120))
	ids[movedSub] = historyNonRepo(movedSub)
	ids["/code/07/sub"] = historyNonRepo("/code/07/sub")
	ids["/code/unrelated"] = historyRepo("/code/unrelated", "/code/unrelated", "/code/unrelated/.git")
	for _, dir := range []string{"/code/03", "/wt/a04", "/wt/b06", movedSub, "/code/07/sub"} {
		if got := MatchRevokedScopes(out, "box", []string{dir}, historyRead(ids)); got != ScopeMatch {
			t.Fatalf("%s after upgrade merge = %v, want ScopeMatch", dir, got)
		}
	}
	if got := MatchRevokedScopes(out, "box", []string{"/code/unrelated"}, historyRead(ids)); got != ScopeNoMatch {
		t.Fatalf("unrelated repository after upgrade = %v, want ScopeNoMatch", got)
	}
}

// Grants approved up to the capacity check, repository or not, that are all retargeted (to long paths or to
// paths just longer than a digest) and then revoked still fit the history without a machine-wide fallback.
func TestRetargetedGrantsAtCapacityRevokeWithoutFallback(t *testing.T) {
	for _, pad := range []int{600, 11} {
		t.Run(fmt.Sprintf("moved_pad_%d", pad), func(t *testing.T) { retargetAllAtCapacity(t, pad) })
	}
}

func retargetAllAtCapacity(t *testing.T, pad int) {
	var active []RevokedScope
	initial := map[string]proto.RepositoryIdentity{}
	for i := 0; ; i++ {
		dir := fmt.Sprintf("/code/%02d", i)
		id := historyNonRepo(dir)
		if i%3 == 0 {
			id = historyRepo(dir, dir, dir+"/.git")
		}
		sc, _ := NewRevokedScope("box", dir, &id)
		if CheckRevokedScopeCapacity(nil, append(slices.Clone(active), sc)) != nil {
			break
		}
		active, initial[dir] = append(active, sc), id
	}
	if len(active) < 48 {
		t.Fatalf("capacity check admitted only %d short grants", len(active))
	}
	t.Logf("capacity check admitted %d short grants", len(active))
	moved := func(dir string) proto.RepositoryIdentity {
		p := "/moved/" + strings.Repeat("m", pad) + dir
		if strings.HasSuffix(dir, "1") {
			return historyRepo(p, p, p+"/.git")
		}
		return historyNonRepo(p)
	}
	var revoked []RevokedScope
	for dir, saved := range initial {
		revoked = UpdateRevokedScopesWithSnapshots(revoked, []RevokedScopeInput{NewRevokedScopeInput("box", dir, &saved)}, nil, func(_, d string) (proto.RepositoryIdentity, bool) {
			return moved(d), true
		})
	}
	raw := historyJSON(t, revoked)
	if strings.Contains(raw, "machine_fallback") || len(revoked) != len(active) || len(raw) > MaxRevokedScopesBytes {
		t.Fatalf("%d retargeted revocations: count=%d bytes=%d fallback=%v", len(active), len(revoked), len(raw), strings.Contains(raw, "machine_fallback"))
	}
	ids := map[string]proto.RepositoryIdentity{"/code/unrelated": historyNonRepo("/code/unrelated"), "/code/03/x": historyNonRepo("/code/03/x")}
	for _, d := range []string{"/code/04", "/code/21"} {
		p := moved(d).Cwd + "/inside"
		ids[p] = historyNonRepo(p)
		if got := MatchRevokedScopes(revoked, "box", []string{p}, historyRead(ids)); got != ScopeMatch {
			t.Fatalf("path inside the retargeted target of %s = %v, want ScopeMatch", d, got)
		}
	}
	if got := MatchRevokedScopes(revoked, "box", []string{"/code/03/x"}, historyRead(ids)); got != ScopeMatch {
		t.Fatalf("saved floor of /code/03 = %v, want ScopeMatch", got)
	}
	if got := MatchRevokedScopes(revoked, "box", []string{"/code/unrelated"}, historyRead(ids)); got != ScopeNoMatch {
		t.Fatalf("unrelated directory = %v, want ScopeNoMatch", got)
	}
}

// A selector whose resolved_cwd names only the alt target removes just that target, and the card label
// names both targets.
func TestSelectiveRemovalOfOneRetargetedTarget(t *testing.T) {
	aID, bID := historyRepo("/real/A", "/real/A", "/real/A/.git"), historyRepo("/real/B", "/real/B", "/real/B/.git")
	scopes := UpdateRevokedScopesWithSnapshots(nil, []RevokedScopeInput{NewRevokedScopeInput("box", "/code/app", &aID)}, nil, func(string, string) (proto.RepositoryIdentity, bool) {
		return bID, true
	})
	if len(scopes) != 1 {
		t.Fatalf("retargeted grant made %d entries", len(scopes))
	}
	if got := scopes[0].Label(); got != "box:/code/app (/real/A, /real/B)" {
		t.Fatalf("Label() = %q, want both targets", got)
	}
	ids := map[string]proto.RepositoryIdentity{"/wt/A": historyRepo("/wt/A", "/wt/A", "/real/A/.git"), "/wt/B": historyRepo("/wt/B", "/wt/B", "/real/B/.git")}
	for _, sel := range []struct{ resolved, kept, gone string }{{"/real/B", "/wt/A", "/wt/B"}, {"/real/A", "/wt/B", "/wt/A"}} {
		remaining, removed := RemoveRevokedScopes(scopes, []RevokedScopeSelector{NewRevokedScopeSelector("box", "/code/app", sel.resolved)})
		if len(remaining) != 1 || len(removed) != 1 || !strings.Contains(removed[0].Label(), sel.resolved) {
			t.Fatalf("selector %s: remaining=%d removed=%d", sel.resolved, len(remaining), len(removed))
		}
		if got := MatchRevokedScopes(remaining, "box", []string{sel.kept}, historyRead(ids)); got != ScopeMatch {
			t.Fatalf("selector %s dropped the other target %s: %v", sel.resolved, sel.kept, got)
		}
		if got := MatchRevokedScopes(remaining, "box", []string{sel.gone}, historyRead(ids)); got != ScopeNoMatch {
			t.Fatalf("selector %s left its own target %s held: %v", sel.resolved, sel.gone, got)
		}
		if got := MatchRevokedScopes(remaining, "box", []string{"/code/app"}, historyRead(ids)); got != ScopeMatch {
			t.Fatalf("selector %s dropped the literal directory hold: %v", sel.resolved, got)
		}
	}
	if remaining, removed := RemoveRevokedScopes(scopes, []RevokedScopeSelector{NewRevokedScopeSelector("box", "/code/app", "")}); len(remaining) != 0 || len(removed) != 1 {
		t.Fatalf("directory-only selector: remaining=%d removed=%d", len(remaining), len(removed))
	}
}

// Over the byte budget, an edit may only use the re-approval exception when every added grant actually
// clears a revoked entry: revoking a parent that subsumes children while adding an unrelated grant does not.
func TestCapacityReapprovalExceptionNeedsEveryAddedGrantToClear(t *testing.T) {
	read := func(_, d string) (proto.RepositoryIdentity, bool) {
		if strings.HasPrefix(d, "/fill/") {
			p := d + "/" + strings.Repeat("r", 300)
			return historyRepo(p, p, p+"/.git"), true
		}
		return historyNonRepo(d), true
	}
	entry := func(dir string) RevokedScope {
		id, _ := read("box", dir)
		sc, _ := NewRevokedScope("box", dir, &id)
		return sc
	}
	var before []RevokedScope
	for i := range 6 {
		before = append(before, entry(fmt.Sprintf("/code/p/c%d", i)))
	}
	for i := 0; len(historyJSON(t, append(slices.Clone(before), entry(fmt.Sprintf("/fill/%02d", i))))) <= MaxRevokedScopesBytes; i++ {
		before = append(before, entry(fmt.Sprintf("/fill/%02d", i)))
	}
	// Pad the history to within 20 bytes of the byte cap so any added grant needs the exception.
	for n := 1; ; n++ {
		padded := append(slices.Clone(before), entry("/pad/"+strings.Repeat("q", n)))
		if size := len(historyJSON(t, padded)); size > MaxRevokedScopesBytes-20 && size <= MaxRevokedScopesBytes {
			before = padded
			break
		} else if size > MaxRevokedScopesBytes {
			t.Fatalf("could not pad the history near the cap (size %d)", size)
		}
	}
	parent := historyNonRepo("/code/p")
	fresh := historyNonRepo("/code/" + strings.Repeat("n", 1500))
	_, err := VerifyAndApplyStandingApproval(before,
		[]RevokedScopeInput{NewRevokedScopeInput("box", "/code/p", &parent)},
		[]RevokedScopeInput{NewRevokedScopeInput("box", fresh.Cwd, &fresh)},
		[]RevokedScopeInput{NewRevokedScopeInput("box", fresh.Cwd, &fresh)},
		false, nil, read, fmt.Errorf("stale"))
	if err == nil {
		t.Fatal("revoking a parent while adding an unrelated grant over the byte budget was let through as a re-approval")
	}
	// A real re-approval of a revoked directory at the same budget still succeeds.
	child := historyNonRepo("/code/p/c0")
	if _, err := VerifyAndApplyStandingApproval(before, nil,
		[]RevokedScopeInput{NewRevokedScopeInput("box", "/code/p/c0", &child)},
		[]RevokedScopeInput{NewRevokedScopeInput("box", "/code/p/c0", &child)},
		false, nil, read, fmt.Errorf("stale")); err != nil {
		t.Fatalf("re-approving revoked /code/p/c0 at capacity: %v", err)
	}
}

// A confirmed utw_ key does not cover a fresh engine checkout inside a revoked directory (literal or
// physical) until that revocation's own key is confirmed too.
func TestWorktreeKeyDoesNotCoverCheckoutInsideRevokedDirectory(t *testing.T) {
	appID := historyRepo("/real/app", "/real/app", "/real/app/.git")
	app, _ := NewRevokedScope("box", "/code/app", &appID)
	wt := UnverifiedWorktreeKey("box", "/code/tools", "feat/x")
	for _, checkout := range []string{"/code/app/.worktrees/tools-2", "/real/app/wt/tools-2"} {
		aliases := map[string]string{checkout: wt}
		got, keys := MatchedRevokedScopeKeysWithAliases([]RevokedScope{app}, []string{wt}, "box", []string{checkout}, aliases, historyRead(nil))
		if got != ScopeUnknown || !slices.Contains(keys, app.Key()) {
			t.Fatalf("checkout %s inside revoked /code/app with confirmed utw_ = (%v, %v), want ScopeUnknown with the scope key", checkout, got, keys)
		}
		both := append(slices.Clone(keys), wt)
		if got, _ := MatchedRevokedScopeKeysWithAliases(FilterRevokedScopes([]RevokedScope{app}, both), both, "box", []string{checkout}, aliases, historyRead(nil)); got != ScopeNoMatch {
			t.Fatalf("checkout %s after confirming the scope key = %v, want ScopeNoMatch", checkout, got)
		}
	}
	// Outside every revoked directory the confirmed utw_ key still covers a fresh unreadable checkout.
	outside := map[string]string{"/worktrees/tools-2": wt}
	if got, _ := MatchedRevokedScopeKeysWithAliases([]RevokedScope{app}, []string{wt}, "box", []string{"/worktrees/tools-2"}, outside, historyRead(nil)); got != ScopeNoMatch {
		t.Fatalf("fresh checkout outside revoked directories = %v, want ScopeNoMatch", got)
	}
}
