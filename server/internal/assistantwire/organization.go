package assistantwire

import "time"

const (
	OrganizationSnapshotPath  = "/api/v1/assistant/organization/snapshot"
	OrganizationSnapshotRoute = "GET " + OrganizationSnapshotPath
)

func init() { Routes = append(Routes, OrganizationSnapshotRoute) }

// OrgAvailability says how much an authoritative source can establish. A value
// can be present and still be stale or offline; it is never presented as live
// in those states.
type OrgAvailability struct {
	Status     string     `json:"status"`
	Reason     string     `json:"reason,omitempty"`
	Source     string     `json:"source"`
	ObservedAt *time.Time `json:"observed_at,omitempty"`
}

// OrgField keeps a missing value distinct from a known zero, false, or empty
// string. Value is non-nil when the source returned one, including an empty
// requested model (the launcher default).
type OrgField[T any] struct {
	Value      *T         `json:"value"`
	Status     string     `json:"status"`
	Reason     string     `json:"reason,omitempty"`
	Source     string     `json:"source"`
	ObservedAt *time.Time `json:"observed_at,omitempty"`
}

type OrgLink struct {
	Path string `json:"path"`
	App  string `json:"app"`
	Web  string `json:"web,omitempty"`
}

type OrgReviewSummary struct {
	State                  string     `json:"state"`
	PendingCount           int        `json:"pending_count"`
	AutoReviewPendingCount int        `json:"auto_review_pending_count"`
	LatestReviewAt         *time.Time `json:"latest_review_at,omitempty"`
	TaskIDs                []string   `json:"task_ids"`
}

type OrgConcurrency struct {
	Running             OrgField[int] `json:"running"`
	UnlinkedStartClaims OrgField[int] `json:"unlinked_start_claims"`
	Limit               OrgField[int] `json:"limit"`
}

type OrgNode struct {
	Scope                 string                     `json:"scope,omitempty"`
	SpaceSlug             string                     `json:"space_slug,omitempty"`
	ID                    string                     `json:"id"`
	ParentID              *string                    `json:"parent_id"`
	ParentAvailability    OrgAvailability            `json:"parent_availability"`
	Kind                  string                     `json:"kind"`
	DisplayName           string                     `json:"display_name"`
	State                 *string                    `json:"state"`
	Activity              string                     `json:"activity,omitempty"`
	StateAvailability     OrgAvailability            `json:"state_availability"`
	CurrentGoal           OrgField[string]           `json:"current_goal"`
	UpdatedAt             *time.Time                 `json:"updated_at"`
	UpdatedAtAvailability OrgAvailability            `json:"updated_at_availability"`
	Conversation          OrgField[OrgLink]          `json:"conversation"`
	Todo                  OrgField[OrgLink]          `json:"todo"`
	Agent                 OrgField[OrgLink]          `json:"agent"`
	OrganizationDirection OrgField[string]           `json:"organization_direction"`
	Launcher              OrgField[string]           `json:"launcher"`
	Model                 OrgField[string]           `json:"model"`
	RequestedModel        OrgField[string]           `json:"requested_model"`
	Effort                OrgField[string]           `json:"effort"`
	Preset                OrgField[string]           `json:"preset"`
	Review                OrgField[OrgReviewSummary] `json:"review"`
	Drift                 OrgField[string]           `json:"drift"`
	Concurrency           *OrgConcurrency            `json:"concurrency,omitempty"`
}

type OrgOpenTodo struct {
	ID                    string            `json:"id"`
	Title                 string            `json:"title"`
	State                 string            `json:"state"`
	Section               string            `json:"section"`
	DirectionID           string            `json:"direction_id"`
	NodeIDs               []string          `json:"node_ids"`
	Continues             string            `json:"continues,omitempty"`
	SupersededBy          string            `json:"superseded_by,omitempty"`
	ContinuationStatus    string            `json:"continuation_status"`
	ContinuationReason    string            `json:"continuation_reason,omitempty"`
	OrganizationDirection OrgField[string]  `json:"organization_direction"`
	RuntimeDirection      OrgField[string]  `json:"runtime_direction"`
	Availability          OrgAvailability   `json:"availability"`
	Link                  OrgField[OrgLink] `json:"link"`
}

type OrgMachine struct {
	MachineID           string          `json:"machine_id"`
	DisplayName         string          `json:"display_name"`
	State               string          `json:"state"`
	Freshness           OrgAvailability `json:"freshness"`
	Running             OrgField[int]   `json:"running"`
	UnlinkedStartClaims OrgField[int]   `json:"unlinked_start_claims"`
	ConcurrencyLimit    OrgField[int]   `json:"concurrency_limit"`
}

type OrgModelObservation struct {
	NodeID         string           `json:"node_id"`
	ItemID         string           `json:"item_id,omitempty"`
	Seq            int              `json:"seq,omitempty"`
	ObservedAt     *time.Time       `json:"observed_at"`
	Availability   OrgAvailability  `json:"availability"`
	Model          OrgField[string] `json:"model"`
	RequestedModel OrgField[string] `json:"requested_model"`
	Effort         OrgField[string] `json:"effort"`
	Preset         OrgField[string] `json:"preset"`
}

type OrgModelDay struct {
	Observations []OrgModelObservation `json:"observations"`
	Availability OrgAvailability       `json:"availability"`
}

type OrgP0Item struct {
	ID           string            `json:"id"`
	Kind         string            `json:"kind"`
	SourceNodeID string            `json:"source_node_id,omitempty"`
	TodoID       string            `json:"todo_id,omitempty"`
	Path         []string          `json:"path"`
	AgentLineage []string          `json:"agent_lineage,omitempty"`
	Status       string            `json:"status"`
	Reason       string            `json:"reason,omitempty"`
	ObservedAt   *time.Time        `json:"observed_at,omitempty"`
	Link         OrgField[OrgLink] `json:"link"`
}

type OrgP0Snapshot struct {
	Items        []OrgP0Item     `json:"items"`
	Availability OrgAvailability `json:"availability"`
}

type OrgSnapshot struct {
	GeneratedAt time.Time     `json:"generated_at"`
	Day         string        `json:"day"`
	TimeZone    string        `json:"time_zone"`
	Nodes       []OrgNode     `json:"nodes"`
	OpenTodos   []OrgOpenTodo `json:"open_todos"`
	Machines    []OrgMachine  `json:"machines"`
	ModelsToday OrgModelDay   `json:"models_today"`
	P0Paths     OrgP0Snapshot `json:"p0_paths"`
}
