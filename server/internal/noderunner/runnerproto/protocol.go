// Package runnerproto defines the node-local runner_v1 frames and runtime metadata.
// It carries no conversation business state or IO implementation.
//
//persona:layer contract
package runnerproto

const Protocol = "runner_v1"

// Config is the reserved node configuration. Its zero value preserves legacy spawning.
// PR-3 deliberately has no caller that enables runner hosting for conversations.
type Config struct {
	RunnerHost bool `json:"runner_host"`
}

type Metadata struct {
	Conv           string `json:"conv"`
	PID            int    `json:"pid"`
	StartTime      string `json:"start_time"`
	RunnerProtocol string `json:"runner_protocol"`
	BinaryVersion  string `json:"binary_version"`
	Socket         string `json:"socket"`
}

type Handshake struct {
	Conv      string `json:"conv"`
	PID       int    `json:"pid"`
	StartTime string `json:"start_time"`
	Protocol  string `json:"protocol"`
	LastSeq   uint64 `json:"last_seq"`
}

// Request types: input (raw bytes encoded as JSON base64), signal (term/kill),
// heartbeat, idle (explicit busy state), exit_idle (only stops an idle child).
type Request struct {
	Type   string `json:"type"`
	Data   []byte `json:"data,omitempty"`
	Signal string `json:"signal,omitempty"`
	Idle   bool   `json:"idle,omitempty"`
}

type Event struct {
	Type   string `json:"type"`
	Seq    uint64 `json:"seq,omitempty"`
	Stream string `json:"stream,omitempty"`
	Data   []byte `json:"data,omitempty"`
	Error  string `json:"error,omitempty"`
}

func (m Metadata) Handshake(last uint64) Handshake {
	return Handshake{m.Conv, m.PID, m.StartTime, m.RunnerProtocol, last}
}
