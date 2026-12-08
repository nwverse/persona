package assistantwire

// TodoHandoffBudget is the estimated token budget and the number of observed
// transcript items omitted or shortened in a compact to-do handoff.
type TodoHandoffBudget struct {
	LimitTokens    int `json:"limit_tokens"`
	ReservedTokens int `json:"reserved_tokens"`
	KeptTokens     int `json:"kept_tokens"`
	OmittedItems   int `json:"omitted_items"`
}
