package prfacts

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// ReadTaskPR also retains the branch for Inbox correlation. Ordinary ready
// reviews do not request viewer data until there is an actual failure.
func ReadTaskPR(ctx context.Context, get Getter, repo string, number int, feedback bool) (GitHubPRStatus, GitHubFeedback, string, error) {
	var details struct {
		Head struct{ Ref string }
		User struct{ Login string }
	}
	pull := fmt.Sprintf("/repos/%s/pulls/%d", repo, number)
	read := func(ctx context.Context, path string, out any) error {
		if path != pull {
			return get(ctx, path, out)
		}
		var raw json.RawMessage
		if err := get(ctx, path, &raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &details); err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
	st, fb, err := ReadGitHubPRStatus(ctx, read, repo, number, feedback)
	if err == nil && st.checks == "failure" && !st.draft && !st.conflicts && details.User.Login != "" {
		var viewer struct{ Login string }
		if get(ctx, "/user", &viewer) == nil {
			st.own = strings.EqualFold(details.User.Login, viewer.Login)
			if feedback {
				fb.viewer, fb.viewerChecked = viewer.Login, true
			}
		}
	}
	return st, fb, details.Head.Ref, err
}

// FailureReceipt is shared by all tasks observing the same pull request and
// failing checks. Their local episode clocks can start on different polls.
type FailureReceipt struct {
	First     time.Time
	Latest    time.Time
	Owner     string
	Muted     bool
	Filed     bool
	HandedOff bool
}

func (r FailureReceipt) Observe(at, recovered time.Time) FailureReceipt {
	if r.First.IsZero() || recovered.After(r.Latest) {
		return FailureReceipt{First: at, Latest: at}
	}
	if at.After(r.Latest) {
		r.Latest = at
	}
	return r
}
