package stages

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/prfacts"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// CILedgerKey is the one record of what was announced of the failing checks of commit head of the PR at url.
func CILedgerKey(url, head string, hash func(string) string) string {
	return "inbox.ci_failed.commit." + hash(taskapp.NormalizePRURL(url)+"\n"+head)
}

// CIEventID names the failure p shows, announced at at.
func (p TodoPRStatus) CIEventID(at time.Time) string {
	return prfacts.CIFailureEventID(p.FailingCheck.Digest, p.FailingCheck.ID, p.FailingCheck.Name, at)
}

// CIFailure is p as a look for the ledger key, after the task's previous one. hash makes an id of a name. Only a look
// that saw every check of the same commit pass counts as a pass.
func (p TodoPRStatus) CIFailure(key string, previous *TodoPRStatus, hash func(string) string) (runtime.Failure, error) {
	detail, err := json.Marshal(p.FailingCheck)
	f := runtime.NewFailure(key, p.CheckedAt, runtime.ActivityChecks(p.CIEventID(time.Time{}))).Row(ciRow(hash, key, p.CheckedAt), detail)
	if previous != nil && previous.HeadOID == p.HeadOID && previous.Checks == "success" {
		f = f.PassedAt(previous.CheckedAt)
	} else if previous != nil && previous.HeadOID == p.HeadOID && previous.Checks == "failure" {
		f = f.SeenAt(previous.CheckedAt)
	}
	return f, err
}

func ciRow(hash func(string) string, key string, at time.Time) string {
	return hash(key + at.UTC().Format(time.RFC3339Nano))
}

// Announced is p with the checks and the time of notice n, which name its event for every look and task that goes on
// with it.
func (p TodoPRStatus) Announced(n runtime.Notice) (TodoPRStatus, error) {
	p.FailingCheck, p.FailureEpisodeAt = PrFailingCheck{}, n.At()
	return p, json.Unmarshal(n.Detail(), &p.FailingCheck)
}

// EarlierCI is what versions without a ledger announced of p's commit. url is the normalized address, page the one their
// receipts were kept under.
func (p TodoPRStatus) EarlierCI(ctx context.Context, box runtime.Outbox, url, page string, hash func(string) string) (runtime.Takeover, error) {
	return box.EarlierActivity(ctx, cmp.Or(url, p.URL), p.HeadOID, p.CIEventID(time.Time{}),
		func(id string) string { return "inbox.ci_failed." + hash(page+"\n"+p.HeadOID+"\n"+id) },
		func(key string, first time.Time) string { return ciRow(hash, key, first) })
}

// CINews is what the supervisor of a task that waits on its owner is told of a failure announced since since.
func (p TodoPRStatus) CINews(url string, since time.Time) (summary, key string) {
	return fmt.Sprintf("PR %s at head %s has a CI failure: %s.", p.URL, textfmt.Short(p.HeadOID), cmp.Or(textfmt.OneLine(p.FailingCheck.Name), "checks failed")),
		"pr:" + cmp.Or(url, p.URL) + ":checks:failure@" + p.HeadOID + ":" + since.UTC().Format(time.RFC3339Nano)
}
