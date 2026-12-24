package startfailure

// NextStep is what may be done with a planned start that has not brought up an Agent. task_plan and task_retry both go
// by it, so neither sends its caller to the other for a start the other one refuses.
//
// retry: the start is still to be settled, which only task_retry does; a plan would start a second Agent. wait: it is
// running or queued, and both tools wait for how it ends. Neither: nothing of it is left open, and a new plan may take
// the to-do; task_retry takes it as well while it is a failed start with retries left.
//
// gated: prerequisites added since the start take a new plan, as task_retry answers too. keyed: the start's key is kept,
// so whether the computer started an Agent is not known. reconnect: it is queued until its computer is back. remedied: it
// is being remedied, in a tab its computer keeps or as a failed start task_retry marked. queued: it waits in a queue of
// the hub. retries: how many task_retry has made, of most.
func NextStep(inFlight, gated, keyed, reconnect, remedied, queued bool, retries, most int) (retry, wait bool) {
	inLine := remedied && queued && !reconnect
	open := keyed || reconnect || inLine || remedied && retries < most
	wait = open && (inFlight || inLine)
	return open && !wait && !gated, wait
}
