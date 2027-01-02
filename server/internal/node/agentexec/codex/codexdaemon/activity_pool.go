package codexdaemon

// activity is what this connection knows of its threads now.
func (c *Remote) Activity() RemoteState {
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := make([]SeenState, 0, len(c.seen))
	for id, s := range c.seen {
		_, known := c.threads[id]
		seen = append(seen, NewSeenState(s.ephemeral, known, s.cut, s.read))
	}
	threads := make([]ThreadState, 0, len(c.threads))
	for _, t := range c.threads {
		threads = append(threads, NewThreadState(t.status, t.turn, t.startingPersonaTurn))
	}
	return NewRemoteState(c.ready, c.wire != nil, len(c.slow), len(c.asks), seen, threads)
}
