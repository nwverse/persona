package modelswitch

import "strings"

// joinInstructionRemainderAndPolicy joins a stored instruction remainder with
// a supervision policy using the blank-line separator Claude's single system
// prompt requires.
func joinInstructionRemainderAndPolicy(remainder, policy string) string {
	if remainder == "" {
		return policy
	}
	if policy == "" {
		return remainder
	}
	if !strings.HasSuffix(remainder, "\n\n") {
		if strings.HasSuffix(remainder, "\n") {
			remainder += "\n"
		} else {
			remainder += "\n\n"
		}
	}
	return remainder + policy
}
