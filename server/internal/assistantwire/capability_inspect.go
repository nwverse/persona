package assistantwire

// CapabilityToolInspection is the full definition and loading policy for one Persona tool.
type CapabilityToolInspection struct {
	Kind            CapabilityUsageKind      `json:"kind"`
	Name            string                   `json:"name"`
	Source          string                   `json:"source"`
	LoadingScene    string                   `json:"loading_scene"`
	DefaultState    CapabilityLoadingState   `json:"default_state"`
	EffectiveState  CapabilityLoadingState   `json:"effective_state"`
	PinOverride     CapabilityPinMode        `json:"pin_override"`
	SensitiveLocked bool                     `json:"sensitive_locked"`
	Description     string                   `json:"description"`
	InputSchema     string                   `json:"input_schema"`
	Breakdown       CapabilityToolBytes      `json:"breakdown"`
	Properties      []CapabilityToolProperty `json:"properties"`
}

type CapabilityToolBytes struct {
	TotalBytes             int `json:"total_bytes"`
	DescriptionBytes       int `json:"description_bytes"`
	SchemaBytes            int `json:"schema_bytes"`
	SchemaDescriptionBytes int `json:"schema_description_bytes"`
	SchemaStructureBytes   int `json:"schema_structure_bytes"`
}

// CapabilitySchemaType is a display label for a schema type or a union of types.
type CapabilitySchemaType string

type CapabilityToolProperty struct {
	Name        string               `json:"name"`
	Type        CapabilitySchemaType `json:"type"`
	Required    bool                 `json:"required"`
	Description string               `json:"description"`
	Bytes       int                  `json:"bytes"`
}
