package supervisequeue

// KnownRoutine is the deterministic routine allowlist. Only notices outside it need the small model;
// in particular a common no-progress sweep must not become immediate merely because no model is configured.
func KnownRoutine(g Signal) bool {
	switch g.Kind {
	case SigNoProgress, SigLoopNoop, SigParkedSummary:
		return true
	case SigStalled:
		return !g.ReportedBlock()
	case SigUnjudged:
		return g.JudgeDown
	case SigCheck:
		return g.Report == CheckNoProgressReport
	}
	return false
}
