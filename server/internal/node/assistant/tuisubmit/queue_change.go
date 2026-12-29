package tuisubmit

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
)

// StageQueueChange saves a non-replayable copy before the first destructive
// request. The existing reporter sees it only after both locks are released,
// including when a process dies without calling finish.
func StageQueueChange(ctx context.Context, path string, lines []json.RawMessage) (finish func([]string, bool) error, err error) {
	if path == "" {
		return func([]string, bool) error { return nil }, nil
	}
	j, err := OpenInputJournalContext(ctx, path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			j.Close()
		}
	}()
	if j.Quarantined() {
		return nil, errors.New("cannot stage queue change in a damaged input journal")
	}
	wait, cancel := context.WithTimeout(ctx, tuiRecoveryWait)
	defer cancel()
	lock, err := lockTUIInputs(wait, path+".report.lock")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			lock.Close()
		}
	}()
	original := slices.Clone(j.inputs)
	pending := make([]tuiPendingInput, len(lines))
	for i, line := range lines {
		in, ok := ownedInput(line)
		if !ok {
			return nil, errors.New("missing original queue identity")
		}
		in.Status = tuiInputUnconfirmed
		in.QueuePosition = i + 1
		pending[i] = in
	}
	if err = j.save(append(slices.Clone(original), pending...)); err != nil {
		return nil, err
	}
	return func(unresolved []string, accepted bool) error {
		defer j.Close()
		defer lock.Close()
		for _, in := range pending {
			if slices.Contains(unresolved, in.ID) {
				in.UrgentAccepted = accepted
				original = append(original, in)
			}
		}
		return j.save(original)
	}, nil
}
