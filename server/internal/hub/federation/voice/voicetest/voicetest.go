// Package voicetest reads the hub's extension lists for the voice integration tests.
//
//persona:layer testkit
package voicetest

import "encoding/json"

// HasRunningVoice reports whether body lists the voice extension as running under key.
func HasRunningVoice(body []byte, key string) bool {
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return false
	}
	var items []struct {
		ID     string `json:"id"`
		Kind   string `json:"kind"`
		Status string `json:"status"`
	}
	if json.Unmarshal(top[key], &items) != nil {
		return false
	}
	for _, item := range items {
		if item.ID == "voice" && item.Kind == "voice" && item.Status == "running" {
			return true
		}
	}
	return false
}
