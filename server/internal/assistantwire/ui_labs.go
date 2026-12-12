package assistantwire

// UILabs uses null for an unset preference. Older hubs omit the fields entirely.
type UILabs struct {
	TodoDetailLayout *bool `json:"todo_detail_layout"`
	VerifyDrawer     *bool `json:"verify_drawer"`
	ReviewReport     *bool `json:"review_report"`
	SidebarKeepPlace *bool `json:"sidebar_keep_place"`
	CodeProjects     *bool `json:"code_projects"`
}
