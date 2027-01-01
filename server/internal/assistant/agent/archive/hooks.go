package archive

import "context"

// InvalidateLoadedForTest forces the next locked ledger read to reload the store. It takes and releases the gate
// itself, so a test coordinates a reload at a precise point without receiving the ledger or its lock.
func (o *Owner) InvalidateLoadedForTest(ctx context.Context) error {
	if err := o.ledger.lock(ctx); err != nil {
		return err
	}
	o.ledger.loaded = false
	o.ledger.unlock()
	return nil
}
