package integrationcatalog

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

const builtinModuleKind = assistantwire.IntegrationKind(assistantwire.CapabilityKindBuiltinModule)

// ModuleState pairs a compiled manifest with the saved switch and its admission to the running kernel.
type ModuleState struct {
	Manifest modapi.Info
	Enabled  bool
	Loaded   bool
	BootOff  bool
	Rejected bool
}

// Capabilities is the view of a single manager's integration graph and module state.
type Capabilities struct {
	book  *Book
	items map[Key]assistantwire.CapabilityCatalogItem
	lang  i18n.Lang
}

func NewCapabilities(manager assistantwire.IntegrationManagerID, input Input, modules []ModuleState, off []string, lang i18n.Lang) *Capabilities {
	// Feishu and Mail reserve their old settings addresses even in a build that omits their modules.
	// Only a compiled module (or an independently registered service such as the Lark gateway) belongs here.
	moduleFeatures := make(map[string]bool, len(modules))
	for _, m := range modules {
		moduleFeatures[m.Manifest.Feature] = true
	}
	input.Services = slices.DeleteFunc(slices.Clone(input.Services), func(service assistantwire.IntegrationServiceRead) bool {
		return service.ModuleFeature != "" && service.Availability.State == assistantwire.IntegrationStateModuleOff &&
			!moduleFeatures[service.ModuleFeature]
	})
	book := newBook(manager, input, true)
	c := &Capabilities{book: book, items: make(map[Key]assistantwire.CapabilityCatalogItem), lang: lang}
	for key, node := range book.nodes {
		if book.canonical(key) == key {
			c.items[key] = capabilityItem(node)
		}
	}
	providers := make(map[assistantwire.CapabilityModuleID]assistantwire.IntegrationExtensionRead)
	for _, ext := range input.Extensions {
		key := integrationResource(assistantwire.IntegrationKindExtension, ext.ID)
		item, ok := c.items[key]
		if !ok {
			continue
		}
		item.Description = ext.Description
		item.Categories = appendCategoryIDs(nil, ext.Categories)
		item.Contributions = contributionList(ext.Contributions)
		c.items[key] = item
		if id := ext.Provider.Module; id != "" {
			// A host-configured voice registration can have an id of its own while an
			// official package also exists at the default id.
			if current, found := providers[id]; !found || current.Provider.Official && !ext.Provider.Official {
				providers[id] = ext
			}
		}
	}
	for _, m := range modules {
		id := assistantwire.CapabilityModuleID(m.Manifest.ID)
		provider := providers[id]
		if key, ok := c.moduleRoot(m, provider.ID); ok {
			c.attachModule(key, m, provider.Provider, true)
		}
		delete(providers, id)
	}
	for id, provider := range providers {
		if provider.Provider.Official {
			key := integrationResource(assistantwire.IntegrationKindExtension, provider.ID)
			c.attachModule(key, ModuleState{Manifest: modapi.Info{ID: id.String()}, Enabled: !slices.Contains(off, id.String())}, provider.Provider, false)
		}
	}
	for key, item := range c.items {
		if len(item.Categories) == 0 {
			item.Categories = resourceCategories(book.nodes[key])
			c.items[key] = item
		}
	}
	return c
}

func capabilityItem(node *integrationNode) assistantwire.CapabilityCatalogItem {
	return assistantwire.CapabilityCatalogItem{
		Ref: capabilityRef(node.item.Ref), Name: node.item.Name, Origin: assistantwire.CapabilityOrigin(node.item.Origin),
		Tier: assistantwire.CapabilityTierFeatured, Availability: capabilityAvailability(node.item.Availability),
		RelationshipIssue: assistantwire.CapabilityRelationshipIssue(node.item.RelationshipIssue),
	}
}

func (c *Capabilities) moduleRoot(m ModuleState, provider assistantwire.IntegrationResourceID) (Key, bool) {
	id := assistantwire.CapabilityModuleID(m.Manifest.ID)
	key := integrationResource(builtinModuleKind, assistantwire.IntegrationResourceID(id))
	origin := assistantwire.IntegrationOrigin(assistantwire.CapabilityOriginBuiltinModule)
	if host := m.Manifest.HostTarget; host != nil {
		target := integrationResource(assistantwire.IntegrationKind(host.Kind), assistantwire.IntegrationResourceID(host.ID))
		if host.Kind == modapi.HostTargetExtension && provider != "" {
			target.ID = provider
		}
		if n := c.book.nodes[target]; n != nil {
			if n.module == id && c.book.canonical(target) == target {
				return target, true
			}
		} else {
			if c.book.Failed(target.Kind) {
				return Key{}, false
			}
			// A dormant build keeps its host address as long as the address is free. The
			// placeholder carries only the module switch, with no domain settings sections.
			if !m.Loaded || host.Kind == modapi.HostTargetExtension {
				key, origin = target, assistantwire.IntegrationOriginBuiltinService
				if host.Kind == modapi.HostTargetExtension {
					origin = assistantwire.IntegrationOriginBuiltinExtension
				}
			}
		}
	}
	state := integrationAvailable()
	switch {
	case !m.Loaded && m.BootOff:
		state.State = assistantwire.IntegrationStateModuleOff
	case !m.Loaded || key.Kind != builtinModuleKind:
		state = integrationUnavailable(assistantwire.IntegrationReasonRuntimeError)
	}
	n := c.book.add(key, m.Manifest.Title, origin, state)
	n.catalogOnly = true
	c.items[key] = capabilityItem(n)
	return key, true
}

func (c *Capabilities) attachModule(key Key, m ModuleState, provider assistantwire.IntegrationModuleProvider, compiled bool) {
	item := c.items[key]
	lifecycle := assistantwire.CapabilityModuleLifecycle{
		ModuleID: assistantwire.CapabilityModuleID(m.Manifest.ID),
		Enabled:  m.Enabled, Loaded: m.Loaded, Compiled: compiled, HotReload: m.Manifest.HotReload,
	}
	if provider.Official {
		lifecycle.Loaded = provider.Loaded
	}
	lifecycle.RestartRequired = compiled && !lifecycle.HotReload && !m.Rejected && m.Enabled == m.BootOff
	switch {
	case !compiled:
		lifecycle.Reason = assistantwire.CapabilityLifecycleReason(i18n.T(c.lang, "extension-catalog.module_from_extension"))
	case m.Rejected && !provider.Official:
		lifecycle.Reason = assistantwire.CapabilityLifecycleReason(i18n.T(c.lang, "extension-catalog.module_load_failed"))
	}
	moduleCategories := make([]assistantwire.IntegrationCategoryID, 0, len(m.Manifest.Categories))
	for _, id := range m.Manifest.Categories {
		moduleCategories = append(moduleCategories, assistantwire.IntegrationCategoryID(id))
	}
	item.Categories = appendCategoryIDs(nil, moduleCategories, item.Categories)
	if tier := assistantwire.CapabilityTier(m.Manifest.Tier); tier.Valid() {
		item.Tier = tier
	}
	item.ModuleLifecycle = &lifecycle
	item.Contributions = mergeContributions(item.Contributions, m.Manifest)
	c.items[key] = item
}

func (c *Capabilities) Catalog() assistantwire.CapabilityCatalog {
	items := make([]assistantwire.CapabilityCatalogItem, 0, len(c.items))
	for _, item := range c.items {
		item.Contributions = slices.Clone(item.Contributions)
		for i := range item.Contributions {
			item.Contributions[i].Names = nil
		}
		items = append(items, item)
	}
	slices.SortFunc(items, func(a, b assistantwire.CapabilityCatalogItem) int {
		return cmp.Or(cmp.Compare(a.Ref.Kind, b.Ref.Kind), cmp.Compare(a.Ref.ID, b.Ref.ID))
	})
	return assistantwire.CapabilityCatalog{Items: items, Categories: catalogCategories(c.lang, items), Total: len(items)}
}

// Root resolves a detail request to exactly the same resource that appears in the catalog.
func (c *Capabilities) Root(key Key) (Key, bool) {
	root := c.book.canonical(key)
	_, ok := c.items[root]
	return root, ok
}

// Incomplete reports when counts would omit an unreadable source.
func (c *Capabilities) Incomplete() bool { return len(c.book.readFailed) != 0 }

// MissingSourceFailed distinguishes an absent resource from one whose source never answered.
func (c *Capabilities) MissingSourceFailed(key Key) bool {
	if key.Kind == assistantwire.IntegrationKindService && key.ID == "lark" {
		// The Lark gateway is registered by an extension, unlike the host's other service roots.
		return c.book.Failed(assistantwire.IntegrationKindExtension)
	}
	return c.book.Failed(key.Kind)
}

// ConfigurationAvailable says whether the root has a live domain settings form to read.
func (c *Capabilities) ConfigurationAvailable(root Key) bool {
	return root.Kind == assistantwire.IntegrationKindExtension && !c.book.nodes[root].catalogOnly
}

func (c *Capabilities) Detail(root Key, config Configuration) assistantwire.CapabilityDetail {
	node := c.book.nodes[root]
	out := assistantwire.CapabilityDetail{Item: c.items[root], Sections: []assistantwire.CapabilitySection{}}
	if node.catalogOnly {
		return out
	}
	type sectionKey struct {
		kind assistantwire.CapabilitySectionKind
		ref  assistantwire.CapabilityRef
	}
	sections := make(map[sectionKey]assistantwire.CapabilitySection)
	for _, section := range c.book.sections(node, config) {
		kind := assistantwire.CapabilitySectionKindConfiguration
		switch section.Kind {
		case assistantwire.IntegrationSectionKindConnection:
			kind = assistantwire.CapabilitySectionKindConnection
		case assistantwire.IntegrationSectionKindConversationAndPush, assistantwire.IntegrationSectionKindInboxAndSync, assistantwire.IntegrationSectionKindExternalSources:
			kind = assistantwire.CapabilitySectionKindRouting
		case assistantwire.IntegrationSectionKindExtensionConfiguration:
		default:
			continue
		}
		ref := capabilityRef(section.Ref)
		edit := assistantwire.CapabilitySectionEdit(section.Edit)
		if node.readOnly || out.Item.RelationshipIssue != "" {
			edit = assistantwire.CapabilitySectionEditReadOnly
		}
		value := assistantwire.CapabilitySection{Kind: kind, Ref: ref, Availability: capabilityAvailability(section.Availability), Edit: edit}
		if section.CredentialsReadOnly && edit != assistantwire.CapabilitySectionEditReadOnly {
			value.CredentialsEdit = assistantwire.CapabilitySectionEditReadOnly
		}
		key := sectionKey{kind: kind, ref: ref}
		if previous, ok := sections[key]; ok {
			// Several legacy routing panels can share an address but differ in edit
			// access, for example a read-only channel alongside an editable subscription.
			if previous.Edit != value.Edit {
				value.Edit = assistantwire.CapabilitySectionEditReadOnly
			}
			if integrationAvailabilityRank(section.Availability) < integrationAvailabilityRank(assistantwire.IntegrationAvailability{
				State: assistantwire.IntegrationState(previous.Availability.State), Reason: assistantwire.IntegrationReason(previous.Availability.Reason),
			}) {
				value.Availability = previous.Availability
			}
		}
		sections[key] = value
	}
	out.Sections = slices.Collect(maps.Values(sections))
	if len(out.Sections) == 0 {
		out.Sections = []assistantwire.CapabilitySection{}
	}
	slices.SortFunc(out.Sections, func(a, b assistantwire.CapabilitySection) int {
		return cmp.Or(cmp.Compare(slices.Index(assistantwire.CapabilitySectionKinds, a.Kind), slices.Index(assistantwire.CapabilitySectionKinds, b.Kind)),
			cmp.Compare(a.Ref.Kind, b.Ref.Kind), cmp.Compare(a.Ref.ID, b.Ref.ID))
	})
	return out
}

func capabilityRef(ref assistantwire.IntegrationRef) assistantwire.CapabilityRef {
	return assistantwire.CapabilityRef{Manager: assistantwire.CapabilityManagerID(ref.Manager),
		Kind: assistantwire.CapabilityKind(ref.Kind), ID: assistantwire.CapabilityResourceID(ref.ID)}
}

func capabilityAvailability(a assistantwire.IntegrationAvailability) assistantwire.CapabilityAvailability {
	return assistantwire.CapabilityAvailability{State: assistantwire.CapabilityState(a.State), Reason: assistantwire.CapabilityAvailabilityReason(a.Reason)}
}

func appendCategoryIDs(out []assistantwire.IntegrationCategoryID, groups ...[]assistantwire.IntegrationCategoryID) []assistantwire.IntegrationCategoryID {
	for _, group := range groups {
		for _, id := range group {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	return out
}

func resourceCategories(node *integrationNode) []assistantwire.IntegrationCategoryID {
	switch node.key.Kind {
	case assistantwire.IntegrationKindService, assistantwire.IntegrationKindConnector:
		if slices.Contains(node.item.Capabilities, assistantwire.IntegrationFilterCapabilityData) {
			return []assistantwire.IntegrationCategoryID{"data"}
		}
		return []assistantwire.IntegrationCategoryID{"channels"}
	case assistantwire.IntegrationKindChannel:
		return []assistantwire.IntegrationCategoryID{"channels"}
	case assistantwire.IntegrationKindSubscription, assistantwire.IntegrationKindPushSource:
		return []assistantwire.IntegrationCategoryID{"data"}
	default:
		return []assistantwire.IntegrationCategoryID{"skills_tools"}
	}
}

func catalogCategories(lang i18n.Lang, items []assistantwire.CapabilityCatalogItem) []assistantwire.IntegrationCategoryMeta {
	counts := make(map[assistantwire.IntegrationCategoryID]int)
	for _, item := range items {
		for _, id := range item.Categories {
			counts[id]++
		}
	}
	categories := extension.StandardCatalogCategories(lang)
	for i, category := range categories {
		categories[i].Count = counts[category.ID]
		delete(counts, category.ID)
	}
	for _, id := range slices.Sorted(maps.Keys(counts)) {
		label := strings.Join(strings.Fields(strings.NewReplacer("-", " ", "_", " ").Replace(id.String())), " ")
		label = strings.ToUpper(label[:1]) + label[1:]
		categories = append(categories, assistantwire.IntegrationCategoryMeta{ID: id, Label: label, Order: len(categories), Count: counts[id]})
	}
	return categories
}

func mergeContributions(extension []assistantwire.CapabilityContribution, module modapi.Info) []assistantwire.CapabilityContribution {
	points := map[string][]string{
		"hub_routes": module.HubRoutes, "mcp_tools": module.MCPTools, "prompt_sections": module.PromptSections,
		"settings": module.Settings, "shell_places": module.ShellPlaces, "chat_card_kinds": module.ChatCardKinds,
		"composer_actions": module.ComposerActions, "chat_accessories": module.ChatAccessories, "background_jobs": module.BackgroundJobs,
		"schedules": module.Schedules, "db_migrations": module.DBMigrations, "i18n_namespaces": module.I18nNamespaces,
		"node_programs": module.NodePrograms, "channel_kinds": module.ChannelKinds, "frame_handlers": module.FrameHandlers,
		"push_categories": module.PushCategories,
	}
	for _, point := range extension {
		points[point.Point.String()] = slices.Concat(points[point.Point.String()], point.Names)
	}
	return contributionList(points)
}

func contributionList(points map[string][]string) []assistantwire.CapabilityContribution {
	var out []assistantwire.CapabilityContribution
	for _, point := range slices.Sorted(maps.Keys(points)) {
		names := slices.Clone(points[point])
		if len(names) == 0 {
			continue
		}
		slices.Sort(names)
		names = slices.Compact(names)
		out = append(out, assistantwire.CapabilityContribution{
			Point: assistantwire.CapabilityContributionPointID(point), Count: len(names), Names: names,
		})
	}
	return out
}
