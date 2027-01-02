package agymodels

import "github.com/nwverse/persona/server/internal/node/agentexec/modelpool"

// pool is this package's typed handle to the modelpool scheduling state machine. The pool core owns slot selection,
// LRU rotation, request-count cooldown and idle-generation eviction; its key types are the shared modelpool values.
type pool struct {
	*modelpool.Pool
}

func newPool() *pool { return &pool{Pool: modelpool.NewPool()} }

func workerFromMP(w modelpool.Worker) *modelpool.AgyWorker {
	if w == nil {
		return nil
	}
	return w.(*modelpool.AgyWorker)
}

func (p *pool) acquire(key modelpool.WarmKey, prompt string) (*modelpool.AgyWorker, *modelpool.AgyWorker, uint64, bool) {
	reused, victim, gen, acquired := p.Pool.Acquire(key, prompt)
	return workerFromMP(reused), workerFromMP(victim), gen, acquired
}
