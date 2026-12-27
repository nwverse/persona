//go:build darwin || linux

package writeboundary

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

func rapidExpectedConfinementKey(canonicalRoots []string) string {
	roots := slices.Clone(canonicalRoots)
	slices.Sort(roots)
	raw, err := json.Marshal(roots)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// TestRapidConfinementKeyCanonicalAliasesAndSensitivity checks that the confinement fingerprint
// depends only on the canonical writable-root set: aliases, duplicates and ordering are
// equivalent, dropping or adding a root changes the key, and inactive or unsandboxed policies
// carry no key.
func TestRapidConfinementKeyCanonicalAliasesAndSensitivity(t *testing.T) {
	base := rapidCanonicalTempDir(t)
	home := filepath.Join(base, "home")
	dirA := filepath.Join(home, "a")
	dirB := filepath.Join(home, "b")
	subA := filepath.Join(dirA, "sub")
	pending := filepath.Join(home, "pending")
	filePath := filepath.Join(home, "file.txt")
	loopPath := filepath.Join(home, "loop")
	for _, dir := range []string{home, dirA, dirB, subA} {
		rapidMustMkdirAll(t, dir)
	}
	rapidMustWriteFile(t, filePath, "file")
	rapidMustSymlink(t, "loop", loopPath)
	aliasA := filepath.Join(base, "alias-a")
	aliasSub := filepath.Join(base, "alias-sub")
	rapidMustSymlink(t, dirA, aliasA)
	rapidMustSymlink(t, subA, aliasSub)

	candidates := []struct {
		name  string
		input string
	}{
		{"a", dirA},
		{"b", dirB},
		{"sub-a", subA},
		{"alias-a", aliasA},
		{"alias-sub", aliasSub},
		{"home-relative", "~/b"},
		{"pending", "~/pending"},
		{"file", filePath},
		{"loop", loopPath},
		{"volume", "/"},
		{"relative", "relative/root"},
	}
	hits := map[string]int{}
	var required []string
	for _, cand := range candidates {
		required = append(required, "candidate:"+cand.name)
	}
	for _, name := range []string{
		"inactive", "unsandboxed", "empty-roots", "equivalent-alias", "equivalent-order",
		"equivalent-duplicate", "tightened-differs", "widened-differs", "missing-root-key",
	} {
		required = append(required, name)
	}

	rapid.Check(t, func(t *rapid.T) {
		// Every candidate kind canonicalizes through the shared oracle.
		for _, cand := range candidates {
			hits["candidate:"+cand.name]++
			inputs := []string{cand.input, dirA}
			canon := rapidOracleCanonicalRoots(home, inputs)
			key := ConfinementKey(home, true, true, inputs)
			if len(canon) == 0 {
				if key != "" {
					t.Fatalf("candidate %s canonicalized to nothing but key = %q", cand.name, key)
				}
				continue
			}
			if want := rapidExpectedConfinementKey(canon); key != want {
				t.Fatalf("candidate %s key = %q, want %q for roots %v", cand.name, key, want, canon)
			}
			if len(key) != 64 {
				t.Fatalf("candidate %s key length = %d", cand.name, len(key))
			}
		}

		wideInputs := []string{dirA, dirB, subA}
		wideKey := ConfinementKey(home, true, true, wideInputs)
		wideCanon := rapidOracleCanonicalRoots(home, wideInputs)
		if wideKey == "" || wideKey != rapidExpectedConfinementKey(wideCanon) {
			t.Fatalf("wide key = %q", wideKey)
		}
		if got := ConfinementKey(home, false, true, wideInputs); got != "" {
			t.Fatalf("inactive policy key = %q", got)
		}
		hits["inactive"]++
		if got := ConfinementKey(home, true, false, wideInputs); got != "" {
			t.Fatalf("unsandboxed policy key = %q", got)
		}
		hits["unsandboxed"]++
		if got := ConfinementKey(home, true, true, nil); got != "" {
			t.Fatalf("empty roots key = %q", got)
		}
		hits["empty-roots"]++
		if got := ConfinementKey(home, true, true, []string{filePath, loopPath, "/", "relative/path"}); got != "" {
			t.Fatalf("unusable roots key = %q", got)
		}
		equivalentAlias := ConfinementKey(home, true, true, []string{aliasA, "~/b", aliasSub})
		if equivalentAlias != wideKey {
			t.Fatalf("alias roots key = %q, want %q", equivalentAlias, wideKey)
		}
		hits["equivalent-alias"]++
		equivalentOrder := ConfinementKey(home, true, true, []string{aliasSub, dirB, dirA})
		if equivalentOrder != wideKey {
			t.Fatalf("reordered roots key = %q, want %q", equivalentOrder, wideKey)
		}
		hits["equivalent-order"]++
		equivalentDup := ConfinementKey(home, true, true, []string{dirA, aliasA, dirA, dirB, subA, aliasSub})
		if equivalentDup != wideKey {
			t.Fatalf("duplicate roots key = %q, want %q", equivalentDup, wideKey)
		}
		hits["equivalent-duplicate"]++
		tightKey := ConfinementKey(home, true, true, []string{dirA})
		if tightKey == "" || tightKey == wideKey {
			t.Fatalf("tightened roots kept key %q (wide %q)", tightKey, wideKey)
		}
		hits["tightened-differs"]++
		widenedKey := ConfinementKey(home, true, true, append(slices.Clone(wideInputs), pending))
		if widenedKey == "" || widenedKey == wideKey {
			t.Fatalf("widened roots kept key %q (wide %q)", widenedKey, wideKey)
		}
		hits["widened-differs"]++
		pendingKey := ConfinementKey(home, true, true, []string{"~/pending"})
		pendingCanon := rapidOracleCanonicalRoots(home, []string{"~/pending"})
		if !slices.Equal(pendingCanon, []string{pending}) || pendingKey == "" || pendingKey != rapidExpectedConfinementKey(pendingCanon) {
			t.Fatalf("pending root = %q canon=%v key=%q", pending, pendingCanon, pendingKey)
		}
		hits["missing-root-key"]++

		// Randomized root lists: key matches the canonical root set and is invariant to
		// permutation and duplicate spellings.
		var inputs []string
		for _, cand := range candidates {
			if rapid.Bool().Draw(t, "include_"+cand.name) {
				inputs = append(inputs, cand.input)
			}
		}
		if len(inputs) == 0 {
			inputs = []string{dirB}
		}
		shuffled := slices.Clone(inputs)
		for i := len(shuffled) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(t, "shuffle")
			shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
		}
		duplicated := append(slices.Clone(shuffled), inputs...)
		canon := rapidOracleCanonicalRoots(home, inputs)
		wantKey := ""
		if len(canon) > 0 {
			wantKey = rapidExpectedConfinementKey(canon)
		}
		if got := ConfinementKey(home, true, true, inputs); got != wantKey {
			t.Fatalf("random roots %v key = %q, want %q (canon %v)", inputs, got, wantKey, canon)
		}
		if got := ConfinementKey(home, true, true, shuffled); got != wantKey {
			t.Fatalf("shuffled roots %v key = %q, want %q", shuffled, got, wantKey)
		}
		if got := ConfinementKey(home, true, true, duplicated); got != wantKey {
			t.Fatalf("duplicated roots %v key = %q, want %q", duplicated, got, wantKey)
		}
	})
	rapidRequireBranchHits(t, hits, required)
}

// TestRapidConfinementMapReconcilesSnapshot checks Store/Load round trips and
// SyncConfinementMap's fail-closed reconciliation over every condition combination plus random
// multi-session snapshots.
func TestRapidConfinementMapReconcilesSnapshot(t *testing.T) {
	hits := map[string]int{}
	var required []string
	for _, name := range []string{
		"allow-true", "allow-false", "reported-true", "reported-false", "pid-positive", "pid-zero",
		"key-present", "key-empty", "valid-true", "valid-false", "stored", "dropped",
		"store-key", "store-empty", "load-hit", "load-miss", "multi-random", "preexisting-deleted",
	} {
		required = append(required, name)
	}
	rapid.Check(t, func(t *rapid.T) {
		key := "/root/" + rapid.StringMatching(`[A-Za-z0-9_-]{1,12}`).Draw(t, "key")
		for _, allow := range []bool{false, true} {
			if allow {
				hits["allow-true"]++
			} else {
				hits["allow-false"]++
			}
			for _, reported := range []bool{false, true} {
				if reported {
					hits["reported-true"]++
				} else {
					hits["reported-false"]++
				}
				for _, pidPositive := range []bool{false, true} {
					if pidPositive {
						hits["pid-positive"]++
					} else {
						hits["pid-zero"]++
					}
					for _, keyPresent := range []bool{false, true} {
						if keyPresent {
							hits["key-present"]++
						} else {
							hits["key-empty"]++
						}
						for _, valid := range []bool{false, true} {
							if valid {
								hits["valid-true"]++
							} else {
								hits["valid-false"]++
							}
							pids := map[string]int{"s": 0}
							if pidPositive {
								pids["s"] = 4242
							}
							profiles := map[string]string{}
							if keyPresent {
								profiles["s"] = key
							}
							validSessions := map[string]bool{"s": valid}
							wantStored := allow && reported && keyPresent && pidPositive && valid
							var empty sync.Map
							SyncConfinementMap(&empty, allow, pids, map[string]bool{"s": reported}, profiles, func(id string) bool {
								return validSessions[id]
							})
							got := LoadConfinement(&empty, "s")
							if wantStored {
								if got != key {
									t.Fatalf("allow=%v reported=%v keyPresent=%v pid=%v valid=%v stored %q, want %q", allow, reported, keyPresent, pidPositive, valid, got, key)
								}
								hits["stored"]++
							} else if got != "" {
								t.Fatalf("allow=%v reported=%v keyPresent=%v pid=%v valid=%v stored %q, want empty", allow, reported, keyPresent, pidPositive, valid, got)
							}
							if !wantStored && got == "" {
								hits["dropped"]++
							}
							dropPredicate := !allow || !reported || !keyPresent || !pidPositive
							if dropPredicate {
								// The deletion predicate must remove a previously recorded key.
								var seeded sync.Map
								seeded.Store("s", "stale")
								SyncConfinementMap(&seeded, allow, pids, map[string]bool{"s": reported}, profiles, func(id string) bool {
									return validSessions[id]
								})
								if _, present := seeded.Load("s"); present {
									t.Fatalf("deletion predicate kept stale entry: allow=%v reported=%v keyPresent=%v pid=%v valid=%v", allow, reported, keyPresent, pidPositive, valid)
								}
							}
						}
					}
				}
			}
		}

		// StoreConfinement/LoadConfinement round trip and deletion.
		var m sync.Map
		other := "other-" + rapid.StringMatching(`[a-z]{1,6}`).Draw(t, "other_session")
		m.Store(other, key)
		StoreConfinement(&m, "s", key)
		hits["store-key"]++
		if got := LoadConfinement(&m, "s"); got != key {
			t.Fatalf("LoadConfinement after store = %q, want %q", got, key)
		}
		hits["load-hit"]++
		if got := LoadConfinement(&m, other); got != key {
			t.Fatalf("unrelated session changed: %q, want %q", got, key)
		}
		StoreConfinement(&m, "s", "")
		hits["store-empty"]++
		if got := LoadConfinement(&m, "s"); got != "" {
			t.Fatalf("empty store did not delete: %q", got)
		}
		hits["load-miss"]++
		if got := LoadConfinement(&m, "missing"); got != "" {
			t.Fatalf("missing session loaded %q", got)
		}
		// Non-string values must fail closed on Load.
		m.Store("num", 17)
		if got := LoadConfinement(&m, "num"); got != "" {
			t.Fatalf("non-string confinement value loaded %q", got)
		}

		// Random multi-session reconciliation from an empty map, plus deletion of stale entries
		// for sessions whose live-worker snapshot no longer qualifies.
		ids := []string{"s0", "s1", "s2", "s3", "s4", "s5", "s6", "s7"}
		allow := rapid.Bool().Draw(t, "multi_allow")
		pids := map[string]int{}
		reported := map[string]bool{}
		profiles := map[string]string{}
		valid := map[string]bool{}
		expected := map[string]string{}
		for _, id := range ids {
			pid := 0
			if rapid.Bool().Draw(t, "pid_"+id) {
				pid = rapid.IntRange(1, 4096).Draw(t, "pidval_"+id)
			}
			pids[id] = pid
			rep := rapid.Bool().Draw(t, "reported_"+id)
			reported[id] = rep
			keyFor := ""
			if rapid.Bool().Draw(t, "has_profile_"+id) {
				keyFor = "/root/" + rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(t, "profile_"+id)
				profiles[id] = keyFor
			}
			isValid := rapid.Bool().Draw(t, "valid_"+id)
			valid[id] = isValid
			if allow && rep && keyFor != "" && pid > 0 && isValid {
				expected[id] = keyFor
			}
		}
		var empty sync.Map
		SyncConfinementMap(&empty, allow, pids, reported, profiles, func(id string) bool { return valid[id] })
		hits["multi-random"]++
		for _, id := range ids {
			if got := LoadConfinement(&empty, id); got != expected[id] {
				t.Fatalf("multi-session %s = %q, want %q (allow=%v profile=%q)", id, got, expected[id], allow, profiles[id])
			}
		}
		var seeded sync.Map
		for _, id := range ids {
			seeded.Store(id, "stale-"+id)
		}
		// With allow disabled, even fully live reported sessions must be dropped.
		SyncConfinementMap(&seeded, false, pids, reported, profiles, func(string) bool { return true })
		for _, id := range ids {
			if got := LoadConfinement(&seeded, id); got != "" {
				t.Fatalf("seeded session %s survived allow=false: %q", id, got)
			}
			hits["preexisting-deleted"]++
		}
	})
	rapidRequireBranchHits(t, hits, required)
}

// TestRapidRuntimeProfileFailClosedAndDeterministic checks RuntimeProfile generation gating,
// confinement-key gating and deterministic ApplyRuntimeProfile output over every combination of
// active, verified, sandbox, key, capability and generation values.
func TestRapidRuntimeProfileFailClosedAndDeterministic(t *testing.T) {
	hits := map[string]int{}
	required := []string{
		"active-true", "active-false", "verified-true", "verified-false",
		"sandbox-empty", "sandbox-nonempty", "key-empty", "key-nonempty",
		"profiles-true", "profiles-false", "generation-zero", "generation-positive",
		"generation-negative", "sandboxed", "unsandboxed", "cleared-key",
	}
	generations := []int64{0, 1, -1, 42}
	rapid.Check(t, func(t *rapid.T) {
		sandboxArg := "/tmp/sandbox " + rapid.StringMatching(`[A-Za-z0-9_ '"()\\;]{0,10}`).Draw(t, "sandbox_seg")
		key := "key-" + rapid.StringMatching(`[A-Za-z0-9_:/" ]{0,10}`).Draw(t, "key_seg")
		for _, active := range []bool{false, true} {
			if active {
				hits["active-true"]++
			} else {
				hits["active-false"]++
			}
			for _, verified := range []bool{false, true} {
				if verified {
					hits["verified-true"]++
				} else {
					hits["verified-false"]++
				}
				for _, sandboxEmpty := range []bool{false, true} {
					if sandboxEmpty {
						hits["sandbox-empty"]++
					} else {
						hits["sandbox-nonempty"]++
					}
					sandbox := []string{}
					if !sandboxEmpty {
						sandbox = []string{sandboxArg, "/tmp/other"}
					}
					for _, keyEmpty := range []bool{false, true} {
						attachment := key
						if keyEmpty {
							attachment = ""
							hits["key-empty"]++
						} else {
							hits["key-nonempty"]++
						}
						for _, profilesSupported := range []bool{false, true} {
							if profilesSupported {
								hits["profiles-true"]++
							} else {
								hits["profiles-false"]++
							}
							for _, gen := range generations {
								switch {
								case gen == 0:
									hits["generation-zero"]++
								case gen > 0:
									hits["generation-positive"]++
								default:
									hits["generation-negative"]++
								}
								profile := NewRuntimeProfile(active, verified, gen, sandbox)
								wantGen := gen
								if !verified {
									wantGen = 0
								}
								if profile.generation != wantGen {
									t.Fatalf("NewRuntimeProfile(%v,%v,%d).generation = %d, want %d", active, verified, gen, profile.generation, wantGen)
								}
								wantSandboxed := active && !sandboxEmpty
								if profile.Sandboxed() != wantSandboxed {
									t.Fatalf("Sandboxed() = %v, want %v (active=%v sandboxEmpty=%v)", profile.Sandboxed(), wantSandboxed, active, sandboxEmpty)
								}
								if wantSandboxed {
									hits["sandboxed"]++
								} else {
									hits["unsandboxed"]++
								}
								// WithConfinementKey attaches only to a sandboxed profile; an
								// unsandboxed profile clears any key.
								withKey := profile.WithConfinementKey(attachment)
								wantKey := ""
								if wantSandboxed {
									wantKey = attachment
								}
								if withKey.ConfinementKey() != wantKey {
									t.Fatalf("ConfinementKey() = %q, want %q (active=%v sandboxEmpty=%v)", withKey.ConfinementKey(), wantKey, active, sandboxEmpty)
								}
								// Attaching a key then making the profile unsandboxed/mismatched clears it.
								cleared := NewRuntimeProfile(active, verified, gen, nil).WithConfinementKey(key)
								if cleared.ConfinementKey() != "" {
									t.Fatalf("unsandboxed profile kept key %q", cleared.ConfinementKey())
								}
								if !wantSandboxed {
									hits["cleared-key"]++
								}
								first := map[string]any{"session_id": "keep-me", "assistant": true}
								second := map[string]any{"session_id": "keep-me", "assistant": true}
								ApplyRuntimeProfile(first, withKey, profilesSupported)
								ApplyRuntimeProfile(second, withKey, profilesSupported)
								if !reflect.DeepEqual(first, second) {
									t.Fatalf("ApplyRuntimeProfile not deterministic: %#v vs %#v", first, second)
								}
								if first["session_id"] != "keep-me" || first["assistant"] != true {
									t.Fatalf("ApplyRuntimeProfile clobbered unrelated params: %#v", first)
								}
								if wantParams := 2 + 1 + boolKeyCount(!sandboxEmpty, wantKey != "", profilesSupported && wantGen > 0); len(first) != wantParams {
									t.Fatalf("unexpected param count %d (want %d): %#v", len(first), wantParams, first)
								}
								if first["assistant_write_boundary"] != active {
									t.Fatalf("assistant_write_boundary = %#v, want %v", first["assistant_write_boundary"], active)
								}
								sandboxValue, hasSandbox := first["assistant_sandbox"]
								if hasSandbox != !sandboxEmpty {
									t.Fatalf("assistant_sandbox presence = %v, want %v", hasSandbox, !sandboxEmpty)
								}
								if hasSandbox && !reflect.DeepEqual(sandboxValue, sandbox) {
									t.Fatalf("assistant_sandbox = %#v, want %#v", sandboxValue, sandbox)
								}
								profileValue, hasProfile := first["assistant_write_profile"]
								if hasProfile != (wantKey != "") {
									t.Fatalf("assistant_write_profile presence = %v, want %v (key %q)", hasProfile, wantKey != "", wantKey)
								}
								if hasProfile && profileValue != wantKey {
									t.Fatalf("assistant_write_profile = %#v, want %q", profileValue, wantKey)
								}
								genValue, hasGen := first["assistant_write_generation"]
								wantHasGen := profilesSupported && wantGen > 0
								if hasGen != wantHasGen {
									t.Fatalf("assistant_write_generation presence = %v, want %v (supported=%v gen=%d verified=%v)", hasGen, wantHasGen, profilesSupported, gen, verified)
								}
								if hasGen && genValue != wantGen {
									t.Fatalf("assistant_write_generation = %#v, want %d", genValue, wantGen)
								}
								if !verified && hasGen {
									t.Fatalf("unverified profile leaked generation %v", genValue)
								}
							}
						}
					}
				}
			}
		}
	})
	rapidRequireBranchHits(t, hits, required)
}

func boolKeyCount(hasSandbox, hasProfile, hasGeneration bool) int {
	count := 0
	if hasSandbox {
		count++
	}
	if hasProfile {
		count++
	}
	if hasGeneration {
		count++
	}
	return count
}
