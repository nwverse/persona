package models

import "context"

func (pinLeadHost) DirectionKey(_ context.Context, id string) (string, error)       { return id, nil }
func (pinLeadHost) DirectionLead(_ context.Context, key string) (string, bool)      { return key, true }
func (overrideTestHost) DirectionKey(_ context.Context, id string) (string, error)  { return id, nil }
func (overrideTestHost) DirectionLead(_ context.Context, key string) (string, bool) { return key, true }
func (stubDirectionPort) DirectionKey(_ context.Context, id string) (string, error) { return id, nil }
func (stubDirectionPort) DirectionLead(_ context.Context, key string) (string, bool) {
	return key, true
}
func (dirLeadHost) DirectionKey(_ context.Context, id string) (string, error)       { return id, nil }
func (dirLeadHost) DirectionLead(_ context.Context, key string) (string, bool)      { return key, true }
func (sessionRelayHost) DirectionKey(_ context.Context, id string) (string, error)  { return id, nil }
func (sessionRelayHost) DirectionLead(_ context.Context, key string) (string, bool) { return key, true }
