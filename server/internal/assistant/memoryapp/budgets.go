package memoryapp

import "time"

// Automatic context limits count the rendered heading and separators.
const (
	HandoffFactMax  = 1536
	SpaceEntityMax  = 2560
	MainEntityMax   = 1536
	SearchTimeout   = 1500 * time.Millisecond
	SearchBytes     = 6144
	WorkerCount     = 5
	WorkerBytes     = 2048
	InboxBytes      = 1024
	RecallBytes     = 3072
	MainReadTimeout = 1200 * time.Millisecond
	// Handoff is a seconds-scale dispatch action, not a foreground turn, so its
	// read budget can cover a slow semantic source under concurrent load without
	// starving the worker. Caller deadlines do not trip the shared source breaker.
	HandoffReadTimeout = 800 * time.Millisecond
	FactCount          = 3
	FactCandidates     = 2 * FactCount
)
