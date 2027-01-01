package permissionmodel

import (
	"cmp"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/nwverse/persona/server/internal/connectorwire"
)

// ToolCapabilityRegistry is the declarative registry of built-in, extension and dispatch tools. Its zero value holds
// no tools; every lookup of an unregistered tool fails closed.
type ToolCapabilityRegistry struct {
	tools    map[string]ToolCapability
	prefixes map[string]ToolCapability
	excluded map[string]bool
}

// NewToolCapabilityRegistry builds a registry from capabilities, validating each one before any is stored.
func NewToolCapabilityRegistry(caps ...ToolCapability) (*ToolCapabilityRegistry, error) {
	r := &ToolCapabilityRegistry{tools: make(map[string]ToolCapability, len(caps))}
	for _, cap := range caps {
		if err := r.Register(cap); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Register validates and adds one tool capability. Registering the same tool name twice is an error so a duplicate
// declaration cannot silently overwrite an earlier capability.
func (r *ToolCapabilityRegistry) Register(cap ToolCapability) error {
	if r == nil {
		return errors.New("permissionmodel: nil tool capability registry")
	}
	if err := ValidateToolCapability(cap); err != nil {
		return err
	}
	if r.tools == nil {
		r.tools = make(map[string]ToolCapability)
	}
	if _, exists := r.tools[cap.Descriptor.Name]; exists {
		return fmt.Errorf("permissionmodel: duplicate tool capability registration %q", cap.Descriptor.Name)
	}
	r.tools[cap.Descriptor.Name] = cloneToolCapability(cap)
	return nil
}

// RegisterPrefix validates and adds one canonical tool-family capability for every name starting with prefix. An
// exact registration always wins over a prefix family; registering the same prefix twice is an error.
func (r *ToolCapabilityRegistry) RegisterPrefix(prefix string, cap ToolCapability) error {
	if r == nil {
		return errors.New("permissionmodel: nil tool capability registry")
	}
	if prefix == "" || !strings.HasSuffix(prefix, "_") {
		return fmt.Errorf("permissionmodel: tool capability prefix %q must be non-empty and end with underscore", prefix)
	}
	if err := ValidateToolCapability(cap); err != nil {
		return err
	}
	if r.prefixes == nil {
		r.prefixes = make(map[string]ToolCapability)
	}
	if _, exists := r.prefixes[prefix]; exists {
		return fmt.Errorf("permissionmodel: duplicate tool capability prefix registration %q", prefix)
	}
	r.prefixes[prefix] = cloneToolCapability(cap)
	return nil
}

// Lookup returns a copy of the capability for name and whether it is registered.
func (r *ToolCapabilityRegistry) Lookup(name string) (ToolCapability, bool) {
	if r == nil || r.excluded[name] {
		return ToolCapability{}, false
	}
	if cap, ok := r.tools[name]; ok {
		return cloneToolCapability(cap), true
	}
	best := ""
	for prefix := range r.prefixes {
		if strings.HasPrefix(name, prefix) && len(prefix) > len(best) {
			best = prefix
		}
	}
	if best == "" {
		return ToolCapability{}, false
	}
	cap := cloneToolCapability(r.prefixes[best])
	cap.Descriptor.Name = name
	return cap, true
}

// AssertAllToolsRegistered reports whether every name is registered, for the CI completeness gate. The error names
// every missing tool in sorted order; a nil registry misses every name.
func (r *ToolCapabilityRegistry) AssertAllToolsRegistered(names []string) error {
	if len(names) == 0 {
		return nil
	}
	missing := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		if _, ok := r.Lookup(name); !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	return fmt.Errorf("permissionmodel: %d tool(s) missing a capability registration: %s",
		len(missing), strings.Join(missing, ", "))
}

// ValidateToolDescriptor checks that a tool descriptor declares a capability track, sub-domain, side-effect class,
// target kind and a non-nil target extractor in addition to the base action descriptor rules.
func ValidateToolDescriptor(d ActionDescriptor) error {
	if err := ValidateActionDescriptor(d); err != nil {
		return err
	}
	if len(d.SubDomains) == 0 {
		return fmt.Errorf("permissionmodel: tool %q must declare at least one sub-domain", d.Name)
	}
	if d.TargetKind == TargetKindNone {
		return fmt.Errorf("permissionmodel: tool %q must declare a target kind", d.Name)
	}
	if d.TargetExtractor == nil {
		return fmt.Errorf("permissionmodel: tool %q must declare a target extractor", d.Name)
	}
	return nil
}

// ValidateToolCapability checks the source class and the complete tool descriptor.
func ValidateToolCapability(cap ToolCapability) error {
	switch cap.Source {
	case ToolSourceBuiltin, ToolSourceExtension, ToolSourceDispatch:
	default:
		return fmt.Errorf("permissionmodel: tool %q has invalid source class %q", cap.Descriptor.Name, cap.Source)
	}
	return ValidateToolDescriptor(cap.Descriptor)
}

func cloneToolCapability(cap ToolCapability) ToolCapability {
	cap.Descriptor = cloneDescriptor(cap.Descriptor)
	return cap
}

// EvaluateTool is the tool-capability entry point of the single-point evaluator. It fails closed with
// ReasonDenyUnregisteredTool for a nil registry or an unregistered tool, rejects an invalid tool descriptor, and
// otherwise evaluates the registered descriptor with the same trigger trust ceiling, provenance and inherited
// ceiling rules as Evaluate.
func EvaluateTool(req EvalRequest, policy Policy, tools *ToolCapabilityRegistry) EvalResult {
	if tools == nil || tools.tools == nil {
		return earlyDeny(ReasonDenyUnregisteredTool, "")
	}
	cap, ok := tools.Lookup(req.Action)
	if !ok {
		return earlyDeny(ReasonDenyUnregisteredTool, "")
	}
	if err := ValidateToolCapability(cap); err != nil {
		return earlyDeny(ReasonDenyInvalidToolDescriptor, "")
	}
	actions := &CapabilityRegistry{actions: map[string]ActionDescriptor{cap.Descriptor.Name: cap.Descriptor}}
	return Evaluate(req, policy, actions)
}

var builtinToolRegistry = sync.OnceValue(func() *ToolCapabilityRegistry {
	reg, err := NewToolCapabilityRegistry(BuiltinToolCapabilities()...)
	if err != nil {
		panic(fmt.Sprintf("permissionmodel: invalid built-in tool capability table: %v", err))
	}
	if err := reg.RegisterPrefix("phone_", builtinPhoneFamilyCapability()); err != nil {
		panic(fmt.Sprintf("permissionmodel: invalid built-in tool prefix table: %v", err))
	}
	reg.excluded = map[string]bool{"phone_runtime_cli": true}
	return reg
})

// BuiltinToolCapabilityRegistry returns the process-wide registry of built-in and dispatch tools. The returned
// registry is read-only by convention; callers needing to add extension tools build their own registry.
func BuiltinToolCapabilityRegistry() *ToolCapabilityRegistry {
	src := builtinToolRegistry()
	out := &ToolCapabilityRegistry{tools: make(map[string]ToolCapability, len(src.tools))}
	for name, cap := range src.tools {
		out.tools[name] = cloneToolCapability(cap)
	}
	for prefix, cap := range src.prefixes {
		if out.prefixes == nil {
			out.prefixes = make(map[string]ToolCapability)
		}
		out.prefixes[prefix] = cloneToolCapability(cap)
	}
	if len(src.excluded) > 0 {
		out.excluded = make(map[string]bool, len(src.excluded))
		for name := range src.excluded {
			out.excluded[name] = true
		}
	}
	return out
}

// BuiltinToolCapability looks up one built-in or dispatch tool capability.
func BuiltinToolCapability(name string) (ToolCapability, bool) {
	if name == "phone_runtime_cli" {
		return ToolCapability{}, false
	}
	return builtinToolRegistry().Lookup(name)
}

// ExtensionToolDescriptor maps one extension mcp_tools declaration to a complete capability descriptor. Unknown
// access values fail closed. Read tools stay read-only; credential, money, outward and high-sensitivity writes take
// the strictest matching track and side effect.
func ExtensionToolDescriptor(name string, meta ExtensionToolMeta) (ToolCapability, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return ToolCapability{}, errors.New("permissionmodel: extension tool name must not be empty")
	}
	switch meta.Access {
	case "read", "write", "mixed":
	default:
		return ToolCapability{}, fmt.Errorf("permissionmodel: extension tool %q has invalid access %q", name, meta.Access)
	}
	switch meta.Audience {
	case "", "read_only", "machine_or_admin", "owner_internal", "human_external":
	default:
		return ToolCapability{}, fmt.Errorf("permissionmodel: extension tool %q has invalid audience %q", name, meta.Audience)
	}
	switch meta.Sensitivity {
	case "", "normal", "outward", "high":
	default:
		return ToolCapability{}, fmt.Errorf("permissionmodel: extension tool %q has invalid sensitivity %q", name, meta.Sensitivity)
	}
	if meta.ExternalData && meta.Access == "write" {
		return ToolCapability{}, fmt.Errorf("permissionmodel: extension tool %q cannot declare external_data with write access", name)
	}
	credential, deviceLock := extensionCredentialKind(name)
	money := extensionMoneyName(name)
	outward := meta.Audience == "human_external" || meta.Sensitivity == "outward"
	high := meta.Access != "read" && meta.Sensitivity == "high"

	cap := ToolCapability{Source: ToolSourceExtension, ProducesUntrustedData: meta.ExternalData}
	desc := ActionDescriptor{Name: name}
	switch {
	case credential:
		sub := SubPasswordsLogin
		if deviceLock {
			sub = SubDevicePhysicalLock
		}
		desc.Tracks = []CapabilityTrack{TrackWorkspaceDevice, TrackCredentialsSovereignty}
		desc.SubDomains = []SubDomain{SubWorkspaceDevice, sub}
		desc.SideEffect = SideEffectCredential
		desc.TargetKind = TargetKindCredential
		desc.TargetExtractor = CredentialTargetExtractor
	case outward:
		desc.Tracks = []CapabilityTrack{TrackWorkspaceDevice, TrackOutwardPersonal}
		desc.SubDomains = []SubDomain{SubWorkspaceDevice, SubSpeakingAsOwner}
		desc.SideEffect = SideEffectOutward
		desc.TargetKind = TargetKindMessage
		desc.TargetExtractor = MessageTargetExtractor
	case meta.Access == "read":
		desc.Tracks = []CapabilityTrack{TrackWorkspaceDevice}
		desc.SubDomains = []SubDomain{SubWorkspaceDevice}
		desc.SideEffect = SideEffectRead
		desc.TargetKind = TargetKindGeneric
		desc.TargetExtractor = GenericTargetExtractor
	case money:
		desc.Tracks = []CapabilityTrack{TrackWorkspaceDevice, TrackOutwardPersonal}
		desc.SubDomains = []SubDomain{SubWorkspaceDevice, SubMoneySpending}
		desc.SideEffect = SideEffectMoney
		desc.TargetKind = TargetKindPayment
		desc.TargetExtractor = PaymentTargetExtractor
	case high:
		desc.Tracks = []CapabilityTrack{TrackWorkspaceDevice}
		desc.SubDomains = []SubDomain{SubWorkspaceDevice}
		desc.SideEffect = SideEffectHighRisk
		desc.TargetKind = TargetKindWorkspacePath
		desc.TargetExtractor = WorkspacePathTargetExtractor
	default:
		desc.Tracks = []CapabilityTrack{TrackWorkspaceDevice}
		desc.SubDomains = []SubDomain{SubWorkspaceDevice}
		desc.SideEffect = SideEffectWrite
		desc.TargetKind = TargetKindWorkspacePath
		desc.TargetExtractor = WorkspacePathTargetExtractor
	}
	cap.Descriptor = desc
	if err := ValidateToolCapability(cap); err != nil {
		return ToolCapability{}, err
	}
	return cap, nil
}

func extensionToolWords(name string) []string {
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := make([]string, 0, len(words))
	for _, word := range words {
		out = append(out, strings.TrimSpace(word))
	}
	return out
}

func extensionCredentialKind(name string) (credential, deviceLock bool) {
	credential = connectorwire.SensitiveWriteName(name)
	for _, word := range extensionToolWords(name) {
		switch word {
		case "unlock", "disarm", "lock", "alarm":
			credential, deviceLock = true, true
		}
	}
	return credential, deviceLock
}

func extensionMoneyName(name string) bool {
	for _, word := range extensionToolWords(name) {
		switch word {
		case "pay", "payment", "payments", "purchase", "purchases", "checkout", "spend", "spending",
			"charge", "charges", "order", "orders", "billing", "invoice", "invoices", "merchant", "refund", "refunds":
			return true
		}
	}
	return false
}

// GenericTargetExtractor returns every target field the request carries unchanged.
func GenericTargetExtractor(req EvalRequest) TargetInfo {
	return TargetInfo{
		Target:          req.Target,
		Merchant:        req.Merchant,
		Channel:         req.Channel,
		Recipient:       req.Recipient,
		AmountCents:     req.AmountCents,
		DailySpentCents: req.DailySpentCents,
	}
}

// WorkspacePathTargetExtractor extracts a workspace or device target from req.Target.
func WorkspacePathTargetExtractor(req EvalRequest) TargetInfo {
	return TargetInfo{Target: req.Target}
}

// RepositoryTargetExtractor extracts a repository target from req.Target.
func RepositoryTargetExtractor(req EvalRequest) TargetInfo {
	return TargetInfo{Target: req.Target}
}

// MessageTargetExtractor extracts an outward message target, preferring the recipient when present.
func MessageTargetExtractor(req EvalRequest) TargetInfo {
	return TargetInfo{
		Target:    cmp.Or(strings.TrimSpace(req.Recipient), strings.TrimSpace(req.Target)),
		Channel:   req.Channel,
		Recipient: req.Recipient,
	}
}

// PaymentTargetExtractor extracts a payment target with its amount caps.
func PaymentTargetExtractor(req EvalRequest) TargetInfo {
	return TargetInfo{
		Target:          req.Target,
		Merchant:        req.Merchant,
		Recipient:       req.Recipient,
		AmountCents:     req.AmountCents,
		DailySpentCents: req.DailySpentCents,
	}
}

// CredentialTargetExtractor extracts a credential or vault target from req.Target.
func CredentialTargetExtractor(req EvalRequest) TargetInfo {
	return TargetInfo{Target: req.Target}
}

// SettingsTargetExtractor extracts a settings target from req.Target.
func SettingsTargetExtractor(req EvalRequest) TargetInfo {
	return TargetInfo{Target: req.Target}
}
