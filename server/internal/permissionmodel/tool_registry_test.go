package permissionmodel_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sharedresources"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/meetings"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestBuiltinToolCapabilityCompleteness(t *testing.T) {
	t.Parallel()
	names := prompts.ToolNames()
	if len(names) == 0 {
		t.Fatal("prompt tool catalog is empty")
	}
	registry := permissionmodel.BuiltinToolCapabilityRegistry()
	if err := registry.AssertAllToolsRegistered(names); err != nil {
		t.Fatalf("built-in tool completeness gate failed: %v", err)
	}
	seen := map[string]bool{}
	for _, cap := range permissionmodel.BuiltinToolCapabilities() {
		name := cap.Descriptor.Name
		if seen[name] {
			t.Fatalf("duplicate built-in tool capability %q", name)
		}
		seen[name] = true
		if err := permissionmodel.ValidateToolCapability(cap); err != nil {
			t.Fatalf("built-in tool %q descriptor incomplete: %v", name, err)
		}
		if cap.Descriptor.TargetExtractor == nil {
			t.Fatalf("built-in tool %q has no target extractor", name)
		}
		if len(cap.Descriptor.Tracks) == 0 || len(cap.Descriptor.SubDomains) == 0 || cap.Descriptor.SideEffect == "" {
			t.Fatalf("built-in tool %q lacks a declared track, sub-domain or side effect: %+v", name, cap.Descriptor)
		}
	}
	for _, name := range []string{"dispatch_read", "dispatch_start", "task_dispatch", "task_spawn"} {
		cap, ok := permissionmodel.BuiltinToolCapability(name)
		if !ok {
			t.Fatalf("dispatch tool %q is not registered", name)
		}
		if cap.Source != permissionmodel.ToolSourceDispatch {
			t.Fatalf("dispatch tool %q source = %q, want %q", name, cap.Source, permissionmodel.ToolSourceDispatch)
		}
	}
	if _, ok := permissionmodel.BuiltinToolCapability("kb_search"); !ok {
		t.Fatal("built-in tool kb_search is not registered")
	}
}

func runtimeToolNames(t *testing.T) []string {
	t.Helper()
	names := append([]string{}, prompts.ToolNames()...)
	names = append(names, assistantwire.A2AToolNames...)
	names = append(names, assistantwire.AgentToolNames...)
	names = append(names, assistantwire.ReadonlyReportToolNames...)
	names = append(names, healthhost.PluginToolNames()...)
	names = append(names, meetings.ToolNames()...)
	names = append(names, sharedresources.ToolNames()...)
	names = append(names, permissionmodel.AgentBrowserToolNames()...)
	names = append(names, "second_opinion", "phone_notify")
	names = append(names, "phone_contacts_search", "phone_calendar_events", "phone_reminders_list",
		"phone_location_current", "phone_location_search", "phone_maps_search_nearby", "phone_maps_route",
		"phone_health_summary", "phone_workouts_recent", "phone_workout_detail", "phone_health_types",
		"phone_health_samples", "phone_health_sources", "phone_medications", "phone_photos_recent", "phone_photo_get",
		"phone_photos_albums", "phone_photos_contact_sheet", "phone_photos_review_status", "phone_device_info",
		"phone_clipboard_get", "phone_alarms_list", "phone_shortcuts_list", "phone_music_snapshot", "phone_home_list",
		"phone_notifications_list", "phone_notes_read", "phone_link_status")
	moduleRoot := filepath.Join("..", "modules")
	err := filepath.WalkDir(moduleRoot, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || d.Name() != "module.json" {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var manifest struct {
			MCPTools []string `json:"mcp_tools"`
		}
		if err := json.Unmarshal(raw, &manifest); err != nil {
			return err
		}
		names = append(names, manifest.MCPTools...)
		return nil
	})
	if err != nil {
		t.Fatalf("walk module manifests: %v", err)
	}
	return names
}

func TestRuntimeToolCapabilityCompleteness(t *testing.T) {
	t.Parallel()
	names := runtimeToolNames(t)
	if len(names) < len(prompts.ToolNames()) {
		t.Fatal("runtime tool surface is smaller than the prompt catalog")
	}
	registry := permissionmodel.BuiltinToolCapabilityRegistry()
	if err := registry.AssertAllToolsRegistered(names); err != nil {
		t.Fatalf("runtime tool completeness gate failed: %v", err)
	}
	for _, name := range []string{"second_opinion", "phone_notify",
		"phone_calendar_create_event", "phone_custom_dynamic_tool"} {
		if _, ok := permissionmodel.BuiltinToolCapability(name); !ok {
			t.Fatalf("runtime tool %q is not registered", name)
		}
	}
	if _, ok := permissionmodel.BuiltinToolCapability("phone_runtime_cli"); ok {
		t.Fatal("debug-only phone_runtime_cli must stay unregistered and fail closed")
	}
	if _, ok := permissionmodel.BuiltinToolCapabilityRegistry().Lookup("phone_runtime_cli"); ok {
		t.Fatal("debug-only phone_runtime_cli must not match the phone_* prefix family")
	}
	builtinNames := permissionmodel.BuiltinToolNames()
	for _, want := range []string{"club_agent_read", "web_publish", "second_opinion", "phone_notify"} {
		found := false
		for _, name := range builtinNames {
			if name == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("BuiltinToolNames omits %q", want)
		}
	}
}

type bundledManifest struct {
	Contributes struct {
		MCPTools []struct {
			ID           string `json:"id"`
			Access       string `json:"access"`
			Audience     string `json:"audience"`
			Sensitivity  string `json:"sensitivity"`
			ExternalData bool   `json:"external_data"`
		} `json:"mcp_tools"`
	} `json:"contributes"`
}

func TestExtensionToolCapabilityCompleteness(t *testing.T) {
	t.Parallel()
	roots := []string{filepath.Join("..", "..", "..", "extensions"), filepath.Join("..", "..", "..", "server", "extensions")}
	registry, err := permissionmodel.NewToolCapabilityRegistry()
	if err != nil {
		t.Fatal(err)
	}
	tools := 0
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || (d.Name() != "persona-extension.json" && d.Name() != "manifest.json") {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			var manifest bundledManifest
			if err := json.Unmarshal(raw, &manifest); err != nil {
				return err
			}
			for _, item := range manifest.Contributes.MCPTools {
				if strings.TrimSpace(item.ID) == "" {
					t.Errorf("%s: mcp_tools item has empty id", path)
					continue
				}
				cap, err := permissionmodel.ExtensionToolDescriptor(item.ID, permissionmodel.ExtensionToolMeta{
					Access:       item.Access,
					Audience:     item.Audience,
					Sensitivity:  item.Sensitivity,
					ExternalData: item.ExternalData,
				})
				if err != nil {
					t.Errorf("%s: extension tool %q incomplete: %v", path, item.ID, err)
					continue
				}
				if cap.Source != permissionmodel.ToolSourceExtension {
					t.Errorf("%s: extension tool %q source = %q", path, item.ID, cap.Source)
				}
				if err := registry.Register(cap); err != nil {
					t.Errorf("%s: register extension tool %q: %v", path, item.ID, err)
				}
				tools++
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	if tools == 0 {
		t.Fatal("no bundled extension mcp_tools found; completeness gate exercised nothing")
	}
}

func TestToolCapabilityRegistryRejectsDuplicateNames(t *testing.T) {
	t.Parallel()
	cap := permissionmodel.ToolCapability{
		Source: permissionmodel.ToolSourceBuiltin,
		Descriptor: permissionmodel.ActionDescriptor{
			Name:            "duplicate_tool",
			Tracks:          []permissionmodel.CapabilityTrack{permissionmodel.TrackWorkspaceDevice},
			SubDomains:      []permissionmodel.SubDomain{permissionmodel.SubWorkspaceDevice},
			SideEffect:      permissionmodel.SideEffectRead,
			TargetKind:      permissionmodel.TargetKindGeneric,
			TargetExtractor: permissionmodel.GenericTargetExtractor,
		},
	}
	if _, err := permissionmodel.NewToolCapabilityRegistry(cap, cap); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("NewToolCapabilityRegistry accepted duplicate tool: %v", err)
	}
	reg, err := permissionmodel.NewToolCapabilityRegistry(cap)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(cap); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("Register accepted duplicate tool: %v", err)
	}
	prefixCap := cap
	prefixCap.Descriptor.Name = "family_*"
	if err := reg.RegisterPrefix("family_", prefixCap); err != nil {
		t.Fatalf("RegisterPrefix: %v", err)
	}
	if err := reg.RegisterPrefix("family_", prefixCap); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("RegisterPrefix accepted duplicate prefix: %v", err)
	}
}

func TestUnregisteredToolFailsClosed(t *testing.T) {
	t.Parallel()
	policy := permissionmodel.FullCustodyPreset()
	req := ownerRequest("not_registered_tool")
	for _, registry := range []*permissionmodel.ToolCapabilityRegistry{nil, {}} {
		res := permissionmodel.EvaluateTool(req, policy, registry)
		if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyUnregisteredTool ||
			res.EffectiveCeiling != permissionmodel.OutcomeDeny || !res.RequiresAudit {
			t.Fatalf("unregistered tool result = %+v, want fail-closed deny", res)
		}
	}
	reg, err := permissionmodel.NewToolCapabilityRegistry(permissionmodel.ToolCapability{
		Source: permissionmodel.ToolSourceBuiltin,
		Descriptor: permissionmodel.ActionDescriptor{
			Name:            "registered_tool",
			Tracks:          []permissionmodel.CapabilityTrack{permissionmodel.TrackWorkspaceDevice},
			SubDomains:      []permissionmodel.SubDomain{permissionmodel.SubWorkspaceDevice},
			SideEffect:      permissionmodel.SideEffectRead,
			TargetKind:      permissionmodel.TargetKindGeneric,
			TargetExtractor: permissionmodel.GenericTargetExtractor,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	res := permissionmodel.EvaluateTool(ownerRequest("missing_tool"), policy, reg)
	if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyUnregisteredTool {
		t.Fatalf("missing tool result = %+v", res)
	}
	res = permissionmodel.EvaluateTool(ownerRequest("registered_tool"), policy, reg)
	if res.Outcome == permissionmodel.OutcomeDeny {
		t.Fatalf("registered read tool denied: %+v", res)
	}
	if err := reg.AssertAllToolsRegistered([]string{"registered_tool", "missing_b", "missing_a"}); err == nil ||
		!strings.Contains(err.Error(), "missing_a, missing_b") {
		t.Fatalf("AssertAllToolsRegistered error = %v", err)
	}
}

func TestToolDescriptorValidationRejectsIncompleteCapabilities(t *testing.T) {
	t.Parallel()
	base := permissionmodel.ToolCapability{
		Source: permissionmodel.ToolSourceBuiltin,
		Descriptor: permissionmodel.ActionDescriptor{
			Name:            "complete_tool",
			Tracks:          []permissionmodel.CapabilityTrack{permissionmodel.TrackWorkspaceDevice},
			SubDomains:      []permissionmodel.SubDomain{permissionmodel.SubWorkspaceDevice},
			SideEffect:      permissionmodel.SideEffectRead,
			TargetKind:      permissionmodel.TargetKindGeneric,
			TargetExtractor: permissionmodel.GenericTargetExtractor,
		},
	}
	if err := permissionmodel.ValidateToolCapability(base); err != nil {
		t.Fatalf("valid capability rejected: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*permissionmodel.ToolCapability)
		want   string
	}{
		{"missing source", func(c *permissionmodel.ToolCapability) { c.Source = "" }, "source class"},
		{"unknown source", func(c *permissionmodel.ToolCapability) { c.Source = "unknown" }, "source class"},
		{"missing tracks", func(c *permissionmodel.ToolCapability) { c.Descriptor.Tracks = nil }, "capability track"},
		{"missing subdomain", func(c *permissionmodel.ToolCapability) { c.Descriptor.SubDomains = nil }, "sub-domain"},
		{"missing side effect", func(c *permissionmodel.ToolCapability) { c.Descriptor.SideEffect = "" }, "side-effect"},
		{"missing target kind", func(c *permissionmodel.ToolCapability) { c.Descriptor.TargetKind = permissionmodel.TargetKindNone }, "target kind"},
		{"missing extractor", func(c *permissionmodel.ToolCapability) { c.Descriptor.TargetExtractor = nil }, "target extractor"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cap := base
			cap.Descriptor.Tracks = append([]permissionmodel.CapabilityTrack(nil), base.Descriptor.Tracks...)
			cap.Descriptor.SubDomains = append([]permissionmodel.SubDomain(nil), base.Descriptor.SubDomains...)
			tc.mutate(&cap)
			err := permissionmodel.ValidateToolCapability(cap)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateToolCapability error = %v, want substring %q", err, tc.want)
			}
			if _, regErr := permissionmodel.NewToolCapabilityRegistry(cap); regErr == nil {
				t.Fatal("NewToolCapabilityRegistry accepted incomplete capability")
			}
		})
	}
}

func TestExtensionToolDescriptorClassification(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		meta     permissionmodel.ExtensionToolMeta
		side     permissionmodel.SideEffectClass
		track    permissionmodel.CapabilityTrack
		sub      permissionmodel.SubDomain
		wantErr  bool
		produces bool
	}{
		{"notes_read", permissionmodel.ExtensionToolMeta{Access: "read", ExternalData: true}, permissionmodel.SideEffectRead, permissionmodel.TrackWorkspaceDevice, permissionmodel.SubWorkspaceDevice, false, true},
		{"notes_mixed", permissionmodel.ExtensionToolMeta{Access: "mixed", ExternalData: true}, permissionmodel.SideEffectWrite, permissionmodel.TrackWorkspaceDevice, permissionmodel.SubWorkspaceDevice, false, true},
		{"webpublishing_publish", permissionmodel.ExtensionToolMeta{Access: "read", Audience: "human_external"}, permissionmodel.SideEffectOutward, permissionmodel.TrackOutwardPersonal, permissionmodel.SubSpeakingAsOwner, false, false},
		{"notes_save", permissionmodel.ExtensionToolMeta{Access: "write"}, permissionmodel.SideEffectWrite, permissionmodel.TrackWorkspaceDevice, permissionmodel.SubWorkspaceDevice, false, false},
		{"mail_send", permissionmodel.ExtensionToolMeta{Access: "write", Audience: "human_external"}, permissionmodel.SideEffectOutward, permissionmodel.TrackOutwardPersonal, permissionmodel.SubSpeakingAsOwner, false, false},
		{"billing_pay", permissionmodel.ExtensionToolMeta{Access: "write"}, permissionmodel.SideEffectMoney, permissionmodel.TrackOutwardPersonal, permissionmodel.SubMoneySpending, false, false},
		{"vault_secret_read", permissionmodel.ExtensionToolMeta{Access: "read"}, permissionmodel.SideEffectCredential, permissionmodel.TrackCredentialsSovereignty, permissionmodel.SubPasswordsLogin, false, false},
		{"door_unlock", permissionmodel.ExtensionToolMeta{Access: "write"}, permissionmodel.SideEffectCredential, permissionmodel.TrackCredentialsSovereignty, permissionmodel.SubDevicePhysicalLock, false, false},
		{"danger_write", permissionmodel.ExtensionToolMeta{Access: "write", Sensitivity: "high"}, permissionmodel.SideEffectHighRisk, permissionmodel.TrackWorkspaceDevice, permissionmodel.SubWorkspaceDevice, false, false},
		{"bad_access", permissionmodel.ExtensionToolMeta{Access: "admin"}, "", "", "", true, false},
		{"bad_audience", permissionmodel.ExtensionToolMeta{Access: "read", Audience: "everyone"}, "", "", "", true, false},
		{"bad_sensitivity", permissionmodel.ExtensionToolMeta{Access: "read", Sensitivity: "critical"}, "", "", "", true, false},
		{"write_external_data", permissionmodel.ExtensionToolMeta{Access: "write", ExternalData: true}, "", "", "", true, false},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cap, err := permissionmodel.ExtensionToolDescriptor(tc.name, tc.meta)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ExtensionToolDescriptor(%s) accepted invalid meta", tc.name)
				}
				return
			}
			if err != nil {
				t.Fatalf("ExtensionToolDescriptor(%s): %v", tc.name, err)
			}
			if cap.Descriptor.SideEffect != tc.side || !containsTrack(cap.Descriptor.Tracks, tc.track) ||
				!containsSubDomain(cap.Descriptor.SubDomains, tc.sub) || cap.Descriptor.TargetExtractor == nil ||
				cap.ProducesUntrustedData != tc.produces {
				t.Fatalf("descriptor = %+v, want side=%s track=%s sub=%s produces=%v", cap, tc.side, tc.track, tc.sub, tc.produces)
			}
		})
	}
}

func TestHumanExternalReadToolClassifiesOutward(t *testing.T) {
	t.Parallel()
	cap, err := permissionmodel.ExtensionToolDescriptor("webpublishing_publish", permissionmodel.ExtensionToolMeta{
		Access:   "read",
		Audience: "human_external",
	})
	if err != nil {
		t.Fatalf("ExtensionToolDescriptor(webpublishing_publish): %v", err)
	}
	if cap.Descriptor.SideEffect != permissionmodel.SideEffectOutward ||
		!containsTrack(cap.Descriptor.Tracks, permissionmodel.TrackOutwardPersonal) ||
		!containsSubDomain(cap.Descriptor.SubDomains, permissionmodel.SubSpeakingAsOwner) {
		t.Fatalf("human_external read tool descriptor = %+v, want outward speaking-as-owner", cap.Descriptor)
	}
	registry, err := permissionmodel.NewToolCapabilityRegistry(cap)
	if err != nil {
		t.Fatal(err)
	}
	for _, policy := range []permissionmodel.Policy{
		permissionmodel.DeveloperVelocityPreset(),
		permissionmodel.FullCustodyPreset(),
	} {
		req := permissionmodel.EvalRequest{
			Trigger: permissionmodel.TriggerContext{
				Source:     permissionmodel.TriggerOwnerDirect,
				Provenance: permissionmodel.ProvenanceUntrustedExternal,
			},
			Action: "webpublishing_publish",
			Target: "https://example.test/page",
		}
		res := permissionmodel.EvaluateTool(req, policy, registry)
		if res.Outcome == permissionmodel.OutcomeAllow || res.Outcome == permissionmodel.OutcomeAllowAudit {
			t.Fatalf("outward tool silently allowed under untrusted external provenance: %+v", res)
		}
	}
}

func containsTrack(tracks []permissionmodel.CapabilityTrack, want permissionmodel.CapabilityTrack) bool {
	for _, track := range tracks {
		if track == want {
			return true
		}
	}
	return false
}

func containsSubDomain(subs []permissionmodel.SubDomain, want permissionmodel.SubDomain) bool {
	for _, sub := range subs {
		if sub == want {
			return true
		}
	}
	return false
}
