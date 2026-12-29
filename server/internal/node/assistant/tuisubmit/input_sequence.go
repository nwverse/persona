package tuisubmit

import (
	"cmp"
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
)

// InputBoundary reads the last reservation before the node starts a bridge.
// Zero includes legacy files. A nil boundary retains legacy launch behavior.
func InputBoundary(path string) *uint64 {
	if path == "" {
		return nil
	}
	var n uint64
	raw, err := os.ReadFile(path + ".seq")
	if !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return nil
		}
		n, err = strconv.ParseUint(string(raw), 10, 64)
		if err != nil {
			return nil
		}
	}
	return &n
}

// The bridge holds the journal lock while the node accepts inputs. Serialize
// reservations separately and persist before publishing the file. Gaps are safe.
func reserveInput(path string, in *tuiPendingInput) error {
	ctx, cancel := context.WithTimeout(context.Background(), tuiRecoveryWait)
	defer cancel()
	lock, err := lockTUIInputs(ctx, path+".seq.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	if held, ok := readAccepted(path, in.ID); ok && held.Token == in.Token {
		in.Sequence = held.Sequence
		return nil
	}
	last := InputBoundary(path)
	if last == nil {
		return errors.New("cannot read the input sequence")
	}
	in.Sequence = *last + 1
	return writeTUIInputFile(path+".seq", []byte(strconv.FormatUint(in.Sequence, 10)))
}

// Start with acceptance order. Reorder only the slots with hub times so
// mixed receipts never require a pairwise choice between different clocks.
func orderInputs(inputs []tuiPendingInput) {
	slices.SortFunc(inputs, func(a, b tuiPendingInput) int {
		return cmp.Or(cmp.Compare(a.Sequence, b.Sequence), a.Sent.Compare(b.Sent), cmp.Compare(a.ID, b.ID))
	})
	var known []tuiPendingInput
	for _, in := range inputs {
		if !in.HubAt.IsZero() {
			known = append(known, in)
		}
	}
	slices.SortStableFunc(known, func(a, b tuiPendingInput) int { return a.HubAt.Compare(b.HubAt) })
	for i := range inputs {
		if !inputs[i].HubAt.IsZero() {
			inputs[i], known = known[0], known[1:]
		}
	}
}
