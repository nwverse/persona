package exttools

import (
	"context"
	"slices"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeOffered is the manager predicate for the boundary tests: it offers exactly
// extx_find.
type fakeOffered struct{ offered map[string]bool }

func (f *fakeOffered) ExtensionAssistantTool(name string) bool { return f.offered[name] }

func TestFilterMainSpace(t *testing.T) {
	tools := []proto.Tool{{Name: "extx_find"}, {Name: "connector_mail"}, {Name: "extx_other"}}
	offered := &fakeOffered{offered: map[string]bool{"extx_find": true, "extx_other": true}}

	// The main space (callerSpace == "") keeps every tool.
	main := FilterMainSpace(tools, offered, "")
	if len(main) != 3 {
		t.Fatalf("main-space filter must keep all tools, got %d: %v", len(main), main)
	}

	// A health/domain space drops every offered extension tool but keeps the rest.
	health := FilterMainSpace(tools, offered, "health")
	names := map[string]bool{}
	for _, tl := range health {
		names[tl.Name] = true
	}
	if names["extx_find"] || names["extx_other"] {
		t.Fatalf("non-main space must drop extension tools: %v", names)
	}
	if !names["connector_mail"] {
		t.Fatalf("non-main space must keep non-extension tools: %v", names)
	}

	// A nil owner (no extension seam) leaves the list untouched.
	if got := FilterMainSpace(tools, nil, "health"); len(got) != 3 {
		t.Fatalf("nil owner must leave the list unchanged, got %d", len(got))
	}
}

func TestExtensionToolBoundary(t *testing.T) {
	offered := &fakeOffered{offered: map[string]bool{"extx_find": true}}
	if !IsExtensionTool(offered, true, "extx_find") {
		t.Fatal("IsExtensionTool must be true for an offered assistant tool")
	}
	// Coding-Agent callers (assistant=false) do not take the assistant space boundary.
	if IsExtensionTool(offered, false, "extx_find") {
		t.Fatal("IsExtensionTool must be false for non-assistant callers")
	}
	// An unknown name is not an extension tool.
	if IsExtensionTool(offered, true, "other") {
		t.Fatal("an unoffered name must not be an extension tool")
	}
}

// fakeConnectorOwner records current connector ownership for the guest-authorization helper.
type fakeConnectorOwner struct{ connectors map[string]bool }

func (f *fakeConnectorOwner) ConnectorTool(name string) bool { return f.connectors[name] }

type fakeSpaceOwner struct {
	fakeOffered
	extension    string
	installation string
	spaceTools   map[string]bool
}

func (f *fakeSpaceOwner) ToolOffers() Offers {
	out := Offers{}
	for name := range f.offered {
		out[name] = NewOffer(wire.MCPToolAccessWrite, f.spaceTools[name], func(_ context.Context, _ SpaceCall, b SpaceBinding) bool {
			return b.Extension() == f.extension && b.Installation() == f.installation && f.spaceTools[name]
		})
	}
	return out
}

func (f *fakeSpaceOwner) ToolAccessIn(offers func() Offers, name string) (known, readOnly bool) {
	return offers().Access(name)
}

func TestSpaceCallAllowedMatchesDiscoveryAndInvocation(t *testing.T) {
	owner := &fakeSpaceOwner{
		fakeOffered: fakeOffered{offered: map[string]bool{"healthx_log": true, "extx_find": true}},
		extension:   "healthx", installation: "healthx@1700000000000000",
		spaceTools: map[string]bool{"healthx_log": true},
	}
	binding := NewSpaceBinding("qa-health", "health", "healthx", "healthx@1700000000000000")
	tools := []proto.Tool{{Name: "healthx_log"}, {Name: "extx_find"}, {Name: "connector_mail"}}
	cases := []struct {
		name      string
		assistant bool
		space     string
		known     bool
		binding   SpaceBinding
		allowed   bool
	}{
		{"verified binding", true, "qa-health", true, binding, true},
		{"main has no space fallback", true, "", true, SpaceBinding{}, false},
		{"another space cannot carry the binding", true, "qa-other", true, binding, false},
		{"unbound other space", true, "qa-other", true, SpaceBinding{}, false},
		{"unknown space", true, "", false, SpaceBinding{}, false},
		{"coding agent", false, "qa-health", true, binding, false},
		{"revoked installation", true, "qa-health", true,
			NewSpaceBinding("qa-health", "health", "healthx", "healthx@old"), false},
		{"same-name squatter", true, "qa-health", true,
			NewSpaceBinding("qa-health", "health", "healthx-lookalike", "healthx@1700000000000000"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			call := NewSpaceCall(tc.assistant, tc.space, tc.known, "", false, false)
			filtered := FilterSpaceTools(context.Background(), slices.Clone(tools), owner, call, tc.binding)
			listed := false
			for _, tool := range filtered {
				if tool.Name == "healthx_log" {
					listed = true
				}
				if tool.Name == "extx_find" && tc.assistant && tc.space != "" {
					t.Fatalf("an unrelated extension tool survived in a space: %+v", filtered)
				}
			}
			if listed != tc.allowed {
				t.Fatalf("listing allowed=%v, want %v: %+v", listed, tc.allowed, filtered)
			}
			_, _, refused := BeforeSpaceCall(context.Background(), owner, call, "healthx_log", tc.binding)
			if refused == tc.allowed {
				t.Fatalf("direct call refused=%v, want allowed=%v", refused, tc.allowed)
			}
		})
	}

	// Ordinary main tools and non-extension tools keep their existing behavior.
	if !SpaceCallAllowed(context.Background(), owner, NewSpaceCall(true, "", true, "", false, false), "extx_find", SpaceBinding{}) {
		t.Fatal("an ordinary extension tool must remain available in main")
	}
	if !SpaceCallAllowed(context.Background(), owner, NewSpaceCall(true, "", false, "", false, false), "connector_mail", SpaceBinding{}) {
		t.Fatal("the space boundary does not own connector tools")
	}
}

func TestPlainGuestConnectorOnly(t *testing.T) {
	owner := &fakeConnectorOwner{connectors: map[string]bool{"mail_read": true}}

	// A plain guest's allowlisted name must still be a current connector tool.
	if !PlainGuestConnectorOnly(owner, "", "mail_read") {
		t.Fatal("a plain guest's currently-connector-owned name must be authorized")
	}
	// A persisted name that rebound to an extension tool (no longer a connector) is denied.
	if PlainGuestConnectorOnly(owner, "", "extx_find") {
		t.Fatal("a plain guest's stale name no longer connector-owned must be denied")
	}
	// A nil owner fails closed for a plain guest.
	if PlainGuestConnectorOnly(nil, "", "mail_read") {
		t.Fatal("a nil owner must fail closed for a plain guest")
	}
	// Non-plain guest kinds have their own reply/module dispatchers and bypass the connector-only check.
	for _, kind := range []string{"bot_group", "bot_handoff", "meeting"} {
		if !PlainGuestConnectorOnly(owner, kind, "some_reply_tool") {
			t.Fatalf("guest kind %q must be governed by its own dispatcher, not the plain-guest connector check", kind)
		}
	}
}

func TestChangesCursorRotates(t *testing.T) {
	c := &Changes{}
	cursor, changed := c.Snapshot()
	if cursor == "" || changed == nil {
		t.Fatal("Snapshot must mint a cursor and watch channel")
	}
	// A second snapshot returns the same cursor/channel until Notify.
	cursor2, changed2 := c.Snapshot()
	if cursor2 != cursor || changed2 != changed {
		t.Fatal("Snapshot must be stable between rotations")
	}
	c.Notify()
	select {
	case <-changed:
	default:
		t.Fatal("Notify must close the previous watch channel")
	}
	next, nextChanged := c.Snapshot()
	if next == cursor {
		t.Fatal("Notify must rotate the cursor")
	}
	if nextChanged == changed {
		t.Fatal("Notify must replace the watch channel")
	}
}

type capabilityOwner struct {
	tools map[string]bool
}

type manifestOwner struct {
	offers    Offers
	audiences map[string]string
	external  map[string]bool
}

func (o *manifestOwner) ToolOffers() Offers { return o.offers }

func (o *manifestOwner) ToolAccessIn(offers func() Offers, name string) (known, readOnly bool) {
	return offers().Access(name)
}

func (o *manifestOwner) ToolAccess(name string) (known, readOnly bool) { return o.offers.Access(name) }

func (o *manifestOwner) ExternalDataTool(name string) bool { return o.external[name] }

func (o *manifestOwner) MCPToolAudience() map[string]string { return o.audiences }

func (o *capabilityOwner) ToolAccess(name string) (known, readOnly bool) {
	readOnly, known = o.tools[name]
	return known, readOnly
}

func (o *capabilityOwner) ExtensionAssistantTool(name string) bool {
	_, known := o.tools[name]
	return known
}

func TestToolCapabilityFailsClosedForUnregisteredTools(t *testing.T) {
	t.Parallel()
	if _, ok := ToolCapability(nil, "kb_search"); !ok {
		t.Fatal("built-in tool kb_search must be registered")
	}
	if res, refused := ToolCapabilityRefusal(nil, "unregistered_tool"); !refused || !res.IsError ||
		res.Content[0].Text != "unknown tool unregistered_tool" {
		t.Fatalf("unregistered tool refusal = refused:%v res:%+v", refused, res)
	}
	owner := &capabilityOwner{tools: map[string]bool{"ext_read": true, "ext_write": false}}
	readCap, ok := ToolCapability(owner, "ext_read")
	if !ok || readCap.Source != permissionmodel.ToolSourceExtension || readCap.Descriptor.SideEffect != permissionmodel.SideEffectRead ||
		readCap.Descriptor.TargetExtractor == nil {
		t.Fatalf("extension read capability = %+v ok=%v", readCap, ok)
	}
	writeCap, ok := ToolCapability(owner, "ext_write")
	if !ok || writeCap.Descriptor.SideEffect != permissionmodel.SideEffectWrite || writeCap.Descriptor.TargetExtractor == nil {
		t.Fatalf("extension write capability = %+v ok=%v", writeCap, ok)
	}
	if res, refused := ToolCapabilityRefusal(owner, "ext_missing"); !refused || !res.IsError {
		t.Fatalf("unknown extension tool was not refused: %+v", res)
	}
	offered := &fakeOffered{offered: map[string]bool{"extx_find": true}}
	if cap, ok := ToolCapability(offered, "extx_find"); !ok || cap.Source != permissionmodel.ToolSourceExtension {
		t.Fatalf("partial owner offered tool capability = %+v ok=%v", cap, ok)
	}
}

func TestMixedExternalDataExtensionCapability(t *testing.T) {
	t.Parallel()
	owner := &manifestOwner{
		offers:   Offers{"extx_mixed": NewOffer("mixed", false, nil)},
		external: map[string]bool{"extx_mixed": true},
	}
	cap, ok := ToolCapability(owner, "extx_mixed")
	if !ok || cap.Source != permissionmodel.ToolSourceExtension || cap.Descriptor.SideEffect != permissionmodel.SideEffectWrite ||
		!cap.ProducesUntrustedData || cap.Descriptor.TargetExtractor == nil {
		t.Fatalf("mixed external_data capability = %+v ok=%v", cap, ok)
	}
	if res, refused := ToolCapabilityRefusal(owner, "extx_mixed"); refused {
		t.Fatalf("mixed external_data tool refused: %+v", res)
	}
	if _, _, refused := BeforeSpaceCall(context.Background(), owner, NewSpaceCall(true, "", true, "", false, false), "extx_mixed", SpaceBinding{}); refused {
		t.Fatal("mixed external_data tool refused in main space")
	}
	bad := &manifestOwner{
		offers:   Offers{"extx_write": NewOffer("write", false, nil)},
		external: map[string]bool{"extx_write": true},
	}
	if _, ok := ToolCapability(bad, "extx_write"); ok {
		t.Fatal("write tool declaring external_data must fail closed")
	}
	if res, refused := ToolCapabilityRefusal(bad, "extx_write"); !refused || !res.IsError {
		t.Fatalf("write external_data tool refusal = refused:%v res=%+v", refused, res)
	}
}

func TestOwnerExtensionClassificationPrecedesBuiltin(t *testing.T) {
	t.Parallel()
	owner := &manifestOwner{offers: Offers{"message_send": NewOffer("read", false, nil)}}
	cap, ok := ToolCapability(owner, "message_send")
	if !ok || cap.Source != permissionmodel.ToolSourceExtension || cap.Descriptor.SideEffect != permissionmodel.SideEffectRead {
		t.Fatalf("extension offering built-in name = %+v ok=%v, want extension read descriptor", cap, ok)
	}
	builtin, ok := ToolCapability(&manifestOwner{offers: Offers{}}, "message_send")
	if !ok || builtin.Source != permissionmodel.ToolSourceBuiltin || builtin.Descriptor.SideEffect != permissionmodel.SideEffectOutward {
		t.Fatalf("built-in fallback message_send = %+v ok=%v, want builtin outward", builtin, ok)
	}
}

func TestHumanExternalReadOfferCapability(t *testing.T) {
	t.Parallel()
	owner := &manifestOwner{
		offers:    Offers{"webpublishing_publish": NewOffer("read", false, nil)},
		audiences: map[string]string{"webpublishing_publish": "human_external"},
	}
	cap, ok := ToolCapability(owner, "webpublishing_publish")
	if !ok || cap.Source != permissionmodel.ToolSourceExtension || cap.Descriptor.SideEffect != permissionmodel.SideEffectOutward ||
		!slices.Contains(cap.Descriptor.Tracks, permissionmodel.TrackOutwardPersonal) ||
		!slices.Contains(cap.Descriptor.SubDomains, permissionmodel.SubSpeakingAsOwner) {
		t.Fatalf("read human_external offer capability = %+v ok=%v, want extension outward", cap, ok)
	}
}
