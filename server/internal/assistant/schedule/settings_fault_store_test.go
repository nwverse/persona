package schedule

import (
	"context"
	"errors"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
)

// readCountStore is the part of the root's settingsFaultStore (testkit_models_test.go) that counts reads by key and
// can fail the reads of one key.
type readCountStore struct {
	platformtest.MemStore
	mu       sync.Mutex
	reads    map[string]int
	failRead string
}

func newSettingsFaultStore() *readCountStore { return &readCountStore{reads: map[string]int{}} }

func (st *readCountStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	st.mu.Lock()
	st.reads[key]++
	failRead := st.failRead
	st.mu.Unlock()
	if key == failRead {
		return false, errors.New("database unavailable")
	}
	return st.MemStore.Setting(ctx, key, out)
}

func (st *readCountStore) setFailRead(key string) {
	st.mu.Lock()
	st.failRead = key
	st.mu.Unlock()
}

func (st *readCountStore) readCount(key string) int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.reads[key]
}
