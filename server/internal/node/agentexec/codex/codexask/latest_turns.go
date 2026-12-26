package codexask

// LatestTurnsParams asks thread/turns/list for the latest turns of a thread, without their items ("notLoaded") or with
// them ("full").
type LatestTurnsParams struct {
	ThreadID      string `json:"threadId"`
	SortDirection string `json:"sortDirection"`
	ItemsView     string `json:"itemsView"`
	Limit         int    `json:"limit"`
}

// NewLatestTurnsParams asks for the last limit turns of thread, with their items when full.
func NewLatestTurnsParams(thread string, limit int, full bool) LatestTurnsParams {
	view := "notLoaded"
	if full {
		view = "full"
	}
	return LatestTurnsParams{ThreadID: thread, SortDirection: "desc", ItemsView: view, Limit: limit}
}
