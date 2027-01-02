package runtimewire

import (
	"encoding/json"
	"testing"
)

func TestToolCallPreservesArguments(t *testing.T) {
	for _, args := range []string{`{"n":9007199254740993,"nested":[true,null]}`, `null`, `{}`} {
		want := `{"name":"example","args":` + args + `,"session_id":"session","assistant":true,"op_id":"call"}`
		input := []byte(want)
		var call ToolCall
		if err := json.Unmarshal(input, &call); err != nil {
			t.Fatal(err)
		}
		clear(input)
		if string(call.Args) != args {
			t.Fatalf("lost the tool's document: %s", call.Args)
		}
		if got, err := json.Marshal(call); err != nil || string(got) != want {
			t.Fatalf("round trip = %s, %v, want %s", got, err, want)
		}
	}
}
