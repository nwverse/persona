package extmgr

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

// An installed official voice package older than the version this build's voice code ships in (#28665) does not run:
// the built-in voice program starts in its slot under the same row (settings, key, socket), with the built-in's
// runtime and grants, and the row stays the package's (nothing is written, so the market still upgrades it).
func TestVoiceBuiltinStandsInForAnOlderOfficialPackage(t *testing.T) {
	voice := needsVoiceModule(t)
	if !extension.NewerVersion(voice.PackageVersion, "0.0.1") {
		t.Fatalf("the record's version %q", voice.PackageVersion)
	}
	ctx := context.Background()
	h, phone := voiceMarketHub(t)
	setUpBuiltinVoice(t, h, true)
	// The package's own program exits at once: only the built-in standing in comes up.
	mid := stageOfficialVoice(t, h, phone, voicePackageDir(t, "0.0.1", false, false))
	handoffVoice(t, h, phone, mid)

	cur := h.extensions.reg.SnapshotExact(voiceExtensionID)
	if cur == nil || cur.Record.Source != extension.SourceInstalled || cur.Record.Version != "0.0.1" ||
		!cur.Record.VerifiedBuiltinPredecessor() || !cur.Record.Enabled {
		t.Fatalf("the row is no longer the package's: %+v", cur)
	}
	waitLong(t, "the built-in standing in", func() bool {
		hp := h.extensions.get(voiceExtensionID)
		return hp != nil && hp.proc != nil && hp.healthy(ctx) && hp.proc.Ready()
	})
	if code, info := call(t, h.routes(), "GET", "/api/v1/extensions/voice/info", h.cfg.Token, ""); code != 200 {
		t.Fatalf("/info %d %v", code, info)
	}
	q := h.extensions.voiceStandIn(ctx, cur)
	if q == nil || q.Record.Source != extension.SourceBuiltin || !q.Record.Granted.FullHub() || q.Manifest.Runtime.SpeaksRPC() ||
		q.Record.StorageKey() != cur.Record.StorageKey() || !h.extensions.isVoice(q) {
		t.Fatalf("stand-in %+v", q)
	}
	spec, err := h.extensions.specOf(ctx, cur, &hubExtension{id: voiceExtensionID})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Command != selfExecutable() || !slices.Equal(spec.Args, []string{"voice"}) || spec.RPC || spec.CleanEnv ||
		!slices.Contains(spec.Env, "PERSONA_PLUGIN_ID="+voiceExtensionID) || !strings.Contains(strings.Join(spec.Env, "\n"), "PERSONA_PLUGIN_SECRETS=") {
		t.Fatalf("the spec does not run the built-in: %s %v rpc=%v clean=%v", spec.Command, spec.Args, spec.RPC, spec.CleanEnv)
	}
	if after := h.extensions.reg.SnapshotExact(voiceExtensionID); after.Record.Source != extension.SourceInstalled || after.Record.Version != "0.0.1" {
		t.Fatalf("standing in wrote the row: %+v", after.Record)
	}
}

// A package at the record's version or newer carries this build's voice code or later: it runs its own program.
func TestVoicePackageAtOrAboveTheRecordRunsItself(t *testing.T) {
	voice := needsVoiceModule(t)
	for _, version := range []string{voice.PackageVersion, "99.0.0"} {
		t.Run(version, func(t *testing.T) {
			ctx := context.Background()
			h, phone := voiceMarketHub(t)
			setUpBuiltinVoice(t, h, false)
			mid := stageOfficialVoice(t, h, phone, voicePackageDir(t, version, false, false))
			handoffVoice(t, h, phone, mid)
			cur := h.extensions.reg.SnapshotExact(voiceExtensionID)
			if cur == nil || cur.Record.Version != version || !cur.Record.VerifiedBuiltinPredecessor() {
				t.Fatalf("handoff %+v", cur)
			}
			if q := h.extensions.voiceStandIn(ctx, cur); q != nil {
				t.Fatalf("the built-in stands in for %s", version)
			}
			spec, err := h.extensions.specOf(ctx, cur, &hubExtension{id: voiceExtensionID})
			if err != nil {
				t.Fatal(err)
			}
			if spec.Command != filepath.Join(cur.Dir, "bin", "voice") || !spec.CleanEnv {
				t.Fatalf("the package's own program does not run: %s clean=%v", spec.Command, spec.CleanEnv)
			}
		})
	}
}
