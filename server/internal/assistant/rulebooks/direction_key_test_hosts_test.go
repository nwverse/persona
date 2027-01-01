package rulebooks

import "context"

// No-takeover identity for the test hosts: the conversation id is the direction key and its lead.
func (leaderHost) DirectionKey(_ context.Context, id string) (string, error)  { return id, nil }
func (leaderHost) DirectionLead(_ context.Context, key string) (string, bool) { return key, true }

func (rbProvHost) DirectionKey(_ context.Context, id string) (string, error)  { return id, nil }
func (rbProvHost) DirectionLead(_ context.Context, key string) (string, bool) { return key, true }

func (fakeHost) DirectionKey(_ context.Context, id string) (string, error)  { return id, nil }
func (fakeHost) DirectionLead(_ context.Context, key string) (string, bool) { return key, true }

func (auditHost) DirectionKey(_ context.Context, id string) (string, error)  { return id, nil }
func (auditHost) DirectionLead(_ context.Context, key string) (string, bool) { return key, true }
