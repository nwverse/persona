package extmgr

import (
	"context"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
)

// The built-in voice extension stands in for an outdated official package (#28665). The official voice package
// (nwverse/persona-extensions, extensions/voice) is a port of internal/modules/voice pinned to a persona revision and
// published on its own cycle; a hub deploy changes only personad, and the installed package only changes when the
// official market publishes a newer version. The module records the package version that carries this build's voice
// code (builtinext.Voice.PackageVersion, internal/modules/voice/official_package.json). An installed official package
// below it runs older voice code than the hub's own (a meeting bot asking for a continuous meeting call got a
// push-to-talk one, and never spoke), so the host runs `personad voice` in the package's slot instead: the same row,
// settings, key and socket, the built-in's runtime and grants (the code is the hub's own, as before the owner's
// upgrade). Nothing is written: the package stays installed and upgrades from the market as any package does, and once
// its version reaches the record its own program runs again. The choice is made at each start of the extension's
// program: a hub restart or deploy, an upgrade of the package, a restart of the extension.

// voiceStandIn is the extension to start in p's place: the built-in voice program under p's row when p is an
// installed official voice package older than this build's voice code; nil to start p itself. Not for a package
// running elsewhere (attached sockets) or one the owner sandboxed (the built-in never runs in a sandbox), nor on a
// build without the module.
func (ps *extensions) voiceStandIn(ctx context.Context, p *extension.Extension) *extension.Extension {
	if ps == nil || ps.h == nil || p == nil || p.Legacy != nil || p.Record.Remote != nil ||
		p.Record.Source != extension.SourceInstalled || p.Record.ID != voiceExtensionID {
		return nil
	}
	voice, ok := builtinext.VoiceExtension(ps.modules())
	if !ok || voice.PackageVersion == "" || !extension.NewerVersion(voice.PackageVersion, p.Record.Version) || !ps.isVoiceProvider(p) {
		return nil
	}
	if st := ps.sandboxOf(ctx, p); st.applies && st.Enabled {
		ps.logf("extension %s: the official package %s carries older voice code than this hub's (%s), but it is sandboxed, so it "+
			"runs as installed", p.Record.ID, p.Record.Version, voice.PackageVersion)
		return nil
	}
	m := voiceManifest(ps.h, voice, p.Record.ID, "")
	q := *p
	q.Full, q.Manifest, q.Dir = m, m.Without(p.Record.DisabledContributions), ""
	// The built-in's runtime and grants under the package's row: voiceSpec gives it what it gives the built-in.
	q.Record.Source, q.Record.Granted = extension.SourceBuiltin, m.Permissions
	ps.logf("extension %s: the installed official package %s carries older voice code than this hub's (it needs %s): "+
		"running the hub's built-in voice in its place until the package is updated", p.Record.ID, p.Record.Version, voice.PackageVersion)
	return &q
}
