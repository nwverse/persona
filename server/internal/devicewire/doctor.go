package devicewire

// DoctorCheck is one line of a machine's node.doctor / node.doctor.fix report (same wire shape as node.DoctorCheck).
type DoctorCheck struct {
	Name   string   `json:"name"`
	Status string   `json:"status"`
	State  string   `json:"state"`
	Detail string   `json:"detail"`
	Hint   string   `json:"hint"`
	Items  []string `json:"items"`
}
