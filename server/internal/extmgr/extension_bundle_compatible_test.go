package extmgr

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

// bundleSourcePackage is a source extension (runtime.mode "deno"), which a macOS manager cannot run.
func bundleSourcePackage(t *testing.T, id, version string) string {
	t.Helper()
	return declarativePackage(t, fmt.Sprintf(`{"manifest_version":1,"id":%q,"name":"Source","version":%q,"engines":{"extension_protocol":1},
		"contributes":{"connectors":[{"id":"examplesource","name":"Source","capabilities":["status","tools"]}]},
		"runtime":{"mode":"deno","source":{"entry":"src/main.ts","bundle":"bundle/main.mjs","sha256":"%s"}}}`, id, version, strings.Repeat("0", 64)))
}

// bundlePack is a pack; a member is an id, or an id and its version range after a space.
func bundlePack(t *testing.T, id, version string, members ...string) string {
	t.Helper()
	list := make([]string, len(members))
	for i, member := range members {
		id, version, _ := strings.Cut(member, " ")
		list[i] = fmt.Sprintf(`{"id":%q,"version":%q}`, id, version)
	}
	return declarativePackage(t, fmt.Sprintf(`{"manifest_version":1,"id":%q,"name":"Pack","version":%q,"extension_pack":[%s]}`, id, version, strings.Join(list, ",")))
}

func withoutSourceRuntime(t *testing.T) {
	t.Helper()
	was := sourceRuntimeOS
	sourceRuntimeOS = "darwin"
	t.Cleanup(func() { sourceRuntimeOS = was })
}

func previewPack(t *testing.T, h *Manager, phone, market, id string) (*extension.Preview, []bundleRef) {
	t.Helper()
	code, out := call(t, h.routes(), "POST", "/api/v1/extensions/-/catalog/preview", phone, fmt.Sprintf(`{"market":%q,"extension":%q}`, market, id))
	if code != 200 {
		t.Fatalf("preview %d %v", code, out)
	}
	pv := h.extensions.reg.PreviewOf(out["preview_id"].(string))
	return pv, bundleRefs(pv)
}

// Members this manager can't run, a nested pack's included, are left out with their reason and the rest install (#52245).
func TestPackInstallsWithoutMembersThisHubCantRun(t *testing.T) {
	h, phone, _ := marketHub(t)
	withoutSourceRuntime(t)
	mid := bundleMarketFixture(t, h, phone, map[string]string{
		"pack": bundlePack(t, "pack", "1.0.0", "source", "plain", "inner"), "inner": bundlePack(t, "inner", "1.0.0", "nested-source", "other"),
		"source": bundleSourcePackage(t, "source", "1.0.0"), "nested-source": bundleSourcePackage(t, "nested-source", "1.0.0"),
		"plain": bundleGraphPackage(t, "plain", "1.0.0"), "other": bundleGraphPackage(t, "other", "1.0.0"),
	})
	pv, refs := previewPack(t, h, phone, mid, "pack")
	if len(pv.Unresolved) > 0 {
		t.Fatalf("incompatible members block the pack: %v", pv.Unresolved)
	}
	var bundle []string
	for _, member := range pv.Bundle {
		bundle = append(bundle, member.Manifest.ID)
	}
	if slices.Sort(bundle); !slices.Equal(bundle, []string{"inner", "other", "plain"}) {
		t.Fatalf("bundle %v", bundle)
	}
	for _, id := range []string{"source", "nested-source"} {
		if !slices.ContainsFunc(pv.Warnings, func(w string) bool {
			return strings.Contains(w, "「"+id+"」") && strings.Contains(w, "Linux") && !strings.Contains(w, "没有同时满足")
		}) {
			t.Fatalf("no clean notice for %s: %q", id, pv.Warnings)
		}
	}
	if _, err := h.installExtensionPlan(t.Context(), "", pv.ID, pv.Digest, refs, "test"); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"pack": true, "inner": true, "plain": true, "other": true, "source": false, "nested-source": false} {
		if got := h.extensions.reg.Get(id) != nil; got != want {
			t.Errorf("%s installed = %t, want %t", id, got, want)
		}
	}
}

// What an extension depends on is never left out, a pack with nothing in it included, and a pack none of whose members,
// nested packs' too, can run here does not install.
func TestPackBlockedByHardDependencyOrNoCompatibleMember(t *testing.T) {
	h, phone, _ := marketHub(t)
	withoutSourceRuntime(t)
	mid := bundleMarketFixture(t, h, phone, map[string]string{
		"source": bundleSourcePackage(t, "source", "1.0.0"), "plain": bundleGraphPackage(t, "plain", "1.0.0"),
		"needs-source": bundleGraphPackage(t, "needs-source", "1.0.0", extension.Dependency{ID: "source"}),
		"inner":        bundlePack(t, "inner", "1.0.0", "source"), "middle": bundlePack(t, "middle", "1.0.0", "inner"),
		"needs-inner":  bundleGraphPackage(t, "needs-inner", "1.0.0", extension.Dependency{ID: "inner"}),
		"hard":         bundlePack(t, "hard", "1.0.0", "source", "plain", "needs-source"),
		"hard-pack":    bundlePack(t, "hard-pack", "1.0.0", "plain", "inner", "needs-inner"),
		"nested":       bundlePack(t, "nested", "1.0.0", "inner"),
		"nested-twice": bundlePack(t, "nested-twice", "1.0.0", "source", "inner", "middle"),
	})
	for id, blocker := range map[string]string{
		"inner": "source", "hard": "source", "needs-inner": "inner", "hard-pack": "inner", "nested": "inner", "nested-twice": "middle",
	} {
		t.Run(id, func(t *testing.T) {
			pv, refs := previewPack(t, h, phone, mid, id)
			if !slices.ContainsFunc(pv.Unresolved, func(why string) bool { return strings.HasPrefix(why, blocker+"（") }) {
				t.Fatalf("%s is not what blocks: %q", blocker, pv.Unresolved)
			}
			if _, err := h.installExtensionPlan(t.Context(), "", pv.ID, pv.Digest, refs, "test"); err == nil || h.extensions.reg.Get(id) != nil {
				t.Fatalf("installed: %v", err)
			}
		})
	}
}

// A nested pack none of whose members can run here is left out like them, and the rest of the outer pack installs.
func TestPackLeavesOutNestedPackWithNoCompatibleMember(t *testing.T) {
	h, phone, _ := marketHub(t)
	withoutSourceRuntime(t)
	mid := bundleMarketFixture(t, h, phone, map[string]string{
		"pack": bundlePack(t, "pack", "1.0.0", "plain", "middle"), "middle": bundlePack(t, "middle", "1.0.0", "inner"),
		"inner": bundlePack(t, "inner", "1.0.0", "source"), "source": bundleSourcePackage(t, "source", "1.0.0"),
		"plain": bundleGraphPackage(t, "plain", "1.0.0"),
	})
	pv, refs := previewPack(t, h, phone, mid, "pack")
	if len(pv.Unresolved) > 0 || len(pv.Bundle) != 1 || pv.Bundle[0].Manifest.ID != "plain" || !slices.Equal(pv.SkippedMembers, []string{"inner", "middle", "source"}) {
		t.Fatalf("unresolved %q, %d in the bundle, skipped %v", pv.Unresolved, len(pv.Bundle), pv.SkippedMembers)
	}
	if _, err := h.installExtensionPlan(t.Context(), "", pv.ID, pv.Digest, refs, "test"); err != nil {
		t.Fatal(err)
	}
	if reg := h.extensions.reg; reg.Get("plain") == nil || reg.Get("middle") != nil || reg.Get("inner") != nil {
		t.Fatal("the empty nested packs were installed, or the compatible member was not")
	}
}

func installLocal(t *testing.T, h *Manager, dir string) {
	t.Helper()
	pv, err := h.extensions.reg.Preview(t.Context(), dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.extensions.reg.Install(t.Context(), pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
}

// Only a member that is not installed can be left out: an installed version out of the pack's range blocks it, whether it
// was there at the preview or came between the preview and the commit.
func TestPackBlockedByInstalledMemberOutOfRange(t *testing.T) {
	for _, when := range []string{"before preview", "after preview"} {
		t.Run(when, func(t *testing.T) {
			h, phone, _ := marketHub(t)
			withoutSourceRuntime(t)
			mid := bundleMarketFixture(t, h, phone, map[string]string{
				"pack": bundlePack(t, "pack", "1.0.0", "plain", "source >=2.0.0"), "source": bundleSourcePackage(t, "source", "2.0.0"),
				"plain": bundleGraphPackage(t, "plain", "1.0.0"),
			})
			old := bundleGraphPackage(t, "source", "1.0.0")
			if when == "before preview" {
				installLocal(t, h, old)
			}
			pv, refs := previewPack(t, h, phone, mid, "pack")
			if blocked := len(pv.Unresolved) > 0; blocked != (when == "before preview") || blocked == slices.Contains(pv.SkippedMembers, "source") {
				t.Fatalf("unresolved %q, skipped %v", pv.Unresolved, pv.SkippedMembers)
			}
			if when == "after preview" {
				installLocal(t, h, old)
			}
			if _, err := h.installExtensionPlan(t.Context(), "", pv.ID, pv.Digest, refs, "test"); err == nil {
				t.Fatal("installed over a member out of range")
			}
			if reg := h.extensions.reg; reg.Get("pack") != nil || reg.Get("plain") != nil || reg.Snapshot("source").Record.Version != "1.0.0" {
				t.Fatal("the refused pack changed what is installed")
			}
		})
	}
}

// A retry goes on by itself only when it leaves out what the owner agreed to: a member that stopped being installable
// since then asks again.
func TestPackRetryAsksAgainWhenSkippedMembersChange(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed=%t", changed), func(t *testing.T) {
			h, phone, _ := marketHub(t)
			withoutSourceRuntime(t)
			mid := bundleMarketFixture(t, h, phone, map[string]string{"pack": bundlePack(t, "pack", "1.0.0", "plain", "source"), "plain": bundleGraphPackage(t, "plain", "1.0.0")})
			mk := newUpgradeMarket(t)
			h.extensions.markets.client = mk.srv.Client()
			if changed {
				mk.publish(bundleGraphPackage(t, "source", "1.0.0"))
			} else {
				mk.publish(bundleSourcePackage(t, "source", "1.0.0"))
			}
			code, out := call(t, h.routes(), "POST", "/api/v1/extensions/-/markets", phone, fmt.Sprintf(`{"spec":%q}`, mk.srv.URL+"/plugins/"))
			if code != 200 {
				t.Fatalf("market %d %v", code, out)
			}
			sources := out["id"].(string)
			code, out = call(t, h.routes(), "POST", "/api/v1/extensions/-/catalog/preview", phone, fmt.Sprintf(`{"market":%q,"extension":"pack"}`, mid))
			if code != 200 {
				t.Fatalf("preview %d %v", code, out)
			}
			pv, op := h.extensions.reg.PreviewOf(out["preview_id"].(string)), h.opByID(out["operation_id"].(string))
			if len(pv.Unresolved) > 0 || slices.Contains(pv.SkippedMembers, "source") == changed {
				t.Fatalf("unresolved %q, skipped %v", pv.Unresolved, pv.SkippedMembers)
			}
			h.installing(op, pv, pv.Digest)
			h.opFail(op, errors.New("commit failed"))
			mk.publish(bundleSourcePackage(t, "source", "1.0.1"))
			if _, err := h.marketRead(t.Context(), sources); err != nil {
				t.Fatal(err)
			}
			next, err := op.retry()
			if err != nil {
				t.Fatal(err)
			}
			want := opSucceeded
			if changed {
				want = opNeedsConsent
			}
			waitOp(t, h, next.v.ID, want)
			if installed := h.extensions.reg.Get("pack") != nil; installed == changed {
				t.Fatalf("pack installed = %t", installed)
			}
		})
	}
}

// A pack version that adds a member this manager can't run waits for the owner, who sees the notice, and then upgrades.
func TestPackUpgradeWithIncompatibleMemberWaitsForConsent(t *testing.T) {
	h, phone, _ := marketHub(t)
	withoutSourceRuntime(t)
	reg := h.extensions.reg
	bundleMarketFixture(t, h, phone, map[string]string{"plain": bundleGraphPackage(t, "plain", "1.0.0"), "source": bundleSourcePackage(t, "source", "1.0.0")})
	installLocal(t, h, bundleGraphPackage(t, "plain", "1.0.0"))
	mk := newUpgradeMarket(t)
	h.extensions.markets.client = mk.srv.Client()
	mk.publish(bundlePack(t, "example-ui", "1.0.0", "plain"))
	code, out := call(t, h.routes(), "POST", "/api/v1/extensions/-/markets", phone, fmt.Sprintf(`{"spec":%q}`, mk.srv.URL+"/plugins/"))
	if code != 200 {
		t.Fatalf("market %d %v", code, out)
	}
	mid := out["id"].(string)
	pv, refs := previewPack(t, h, phone, mid, "example-ui")
	if _, err := h.installExtensionPlan(t.Context(), "", pv.ID, pv.Digest, refs, "test"); err != nil {
		t.Fatal(err)
	}
	mk.publish(bundlePack(t, "example-ui", "2.0.0", "plain", "source"))
	if _, err := h.marketRead(t.Context(), mid); err != nil {
		t.Fatal(err)
	}
	u := h.extensionUpgrades()
	u.check(t.Context())
	u.upgrade(t.Context())
	if up := upgradeOf(t, h.routes(), phone); up["state"] != upgradeNeedsConsent || reg.Snapshot("example-ui").Record.Version != "1.0.0" {
		t.Fatalf("upgrade did not wait for the owner: %v", up)
	}
	pv, refs = previewPack(t, h, phone, mid, "example-ui")
	if _, err := h.installExtensionPlan(t.Context(), "example-ui", pv.ID, pv.Digest, refs, "test"); err != nil {
		t.Fatal(err)
	}
	if reg.Snapshot("example-ui").Record.Version != "2.0.0" || reg.Get("source") != nil {
		t.Fatal("confirmed upgrade did not leave out the incompatible member")
	}
}

// An owner's one-package confirmation is not offered when a member would be left out.
func TestBundlePlanWithSkippedMemberIsNotAlone(t *testing.T) {
	plan := bundlePlan{candidates: []*extension.Manifest{{ID: "pack"}}}
	if !plan.alone() {
		t.Fatal("a package by itself is not alone")
	}
	plan.skipped = map[string]error{"source": errors.New("can't run")}
	if plan.alone() {
		t.Fatal("alone with a member left out")
	}
}
