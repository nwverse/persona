package host

// ResumePolicy describes the evidence needed before sending into a missing session.
// Orca can only continue an existing local conversation after its previous agent has gone.
func ResumePolicy(h Host) (checkPane, needHistory bool) {
	if h.Kind() == Orca {
		return true, true
	}
	_, launches := h.(Launcher)
	return !launches, false
}
