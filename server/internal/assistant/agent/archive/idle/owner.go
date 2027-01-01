package idle

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

// Owner owns idle observations, audit persistence and the guarded close serializer. Its audit book and timing are
// private; the root reaches it through the exported operation methods only.
type Owner struct {
	once     sync.Once
	host     Host
	archives Archives
	audit    auditBook
	timing   struct {
		sync.RWMutex
		now       func() time.Time
		retryBase time.Duration
	}
}

// Connect binds the assistant and ledger once. Both interfaces are compile-time checked.
func (o *Owner) Connect(h Host, a Archives) *Owner {
	o.once.Do(func() {
		o.host = h
		o.archives = a
	})
	return o
}

func (o *Owner) now() time.Time {
	o.timing.RLock()
	fn := o.timing.now
	o.timing.RUnlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func (o *Owner) retryBase() time.Duration {
	o.timing.RLock()
	d := o.timing.retryBase
	o.timing.RUnlock()
	return d
}

// SetClockForTest installs the manager clock used by observation and audit timestamps; nil restores time.Now.
func (o *Owner) SetClockForTest(fn func() time.Time) {
	o.timing.Lock()
	o.timing.now = fn
	o.timing.Unlock()
}

// SetRetryBaseForTest shortens the audit retry interval; zero restores the production backoff.
func (o *Owner) SetRetryBaseForTest(d time.Duration) {
	o.timing.Lock()
	o.timing.retryBase = d
	o.timing.Unlock()
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
