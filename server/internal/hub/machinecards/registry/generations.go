package registry

// DeviceGeneration is the last accepted bus generation for manager owner.
func (s *service[M, C]) DeviceGeneration(owner string) int64 {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.conns[owner]
}

// BeginDeviceConnection records a new active connection before async handshake work.
func (s *service[M, C]) BeginDeviceConnection(owner string, generation int64) {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.reportedForgot, owner)
	delete(d.ownListHeld, owner)
	delete(d.lastNamed, owner)
	if d.fresh == nil {
		d.fresh = map[string]bool{}
	}
	d.fresh[owner] = true
	if d.conns == nil {
		d.conns = map[string]int64{}
	}
	d.conns[owner] = generation
}

// UpGone forgets readiness only for the disconnected generation.
func (s *service[M, C]) UpGone(owner string, conns int64, connected bool) {
	if connected {
		return
	}
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.conns[owner] != conns || !d.upOpen[owner] {
		return
	}
	delete(d.up, owner)
	delete(d.upOpen, owner)
}

// CurrentGeneration is the report-time guard used inside machine and resource locks.
func (s *service[M, C]) CurrentGeneration(owner string, generation int64) bool {
	return s.DeviceGeneration(owner) == generation
}
