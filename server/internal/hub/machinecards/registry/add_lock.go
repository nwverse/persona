package registry

// BeginSwitchCommit enters the switch commit entry transaction. The caller
// must defer the returned release exactly as the former machineAdd mutex.
func (s *service[M, C]) BeginSwitchCommit() func() { s.machineAdd.Lock(); return s.machineAdd.Unlock }

// BeginSwitchRollback enters the switch rollback entry transaction.
func (s *service[M, C]) BeginSwitchRollback() func() { s.machineAdd.Lock(); return s.machineAdd.Unlock }
