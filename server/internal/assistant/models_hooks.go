package assistant

// The models component's test hooks (#23574): what only the root's integration tests take of its state, which they
// seed and read through the Service. Each goes when the last test that uses it moves into the component.

// modelsConfigState is the model configuration's state (models.go).
func (s *Service) modelsConfigState() *modelsState { return &s.models }

// healthState is the launchers' health (launcher_health.go).
func (s *Service) healthState() *healthBook { return &s.health }

// purposeHealthState is the API purposes' circuit breaker (purpose_circuit.go).
func (s *Service) purposeHealthState() *purposeHealthBook { return &s.purposeHealth }

// modelPickState is the conversations' model picks (model_pick.go).
func (s *Service) modelPickState() *modelPickBook { return &s.modelPicks }

// execChannelState is the execution channels' catalog (execution_channels.go).
func (s *Service) execChannelState() *execChannelBook { return &s.execChannels }

// setTierRank orders a tier's usable candidates with r instead of the scorer (tier_pick.go); nil: the scorer.
func (s *Service) setTierRank(r tierRanker) { s.tierRank = r }

// allowAllDiscovered lets a fake hub's synthetic launchers start everywhere (execution_discovered.go).
func (s *Service) allowAllDiscovered(on bool) { s.discoveredAllowAll = on }

// discoveredAllowsAll says whether allowAllDiscovered is on.
func (s *Service) discoveredAllowsAll() bool { return s.discoveredAllowAll }
