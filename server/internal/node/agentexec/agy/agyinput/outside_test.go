package agyinput

import (
	"slices"
	"testing"
)

func TestAgyTerminalEnv(t *testing.T) {
	env := AgyTerminalEnv([]string{"HOME=/h"}, "abc")
	if len(env) != 2 || env[1] != ServerTokenEnv+"=abc" {
		t.Fatalf("env %v", env)
	}
	kept := []string{ServerTokenEnv + "=old", "HOME=/h"}
	if env := AgyTerminalEnv(kept, "abc"); len(env) != 2 || env[0] != ServerTokenEnv+"=old" {
		t.Fatalf("env %v", env)
	}
}

func TestAgyTerminalEnvReplacesEmptyAndWhitespaceToken(t *testing.T) {
	t.Run("empty_value_is_replaced", func(t *testing.T) {
		got := AgyTerminalEnv([]string{ServerTokenEnv + "=", "HOME=/h"}, "abc")
		want := []string{"HOME=/h", ServerTokenEnv + "=abc"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("whitespace_value_is_replaced", func(t *testing.T) {
		got := AgyTerminalEnv([]string{"HOME=/h", ServerTokenEnv + "=   \t"}, "abc")
		want := []string{"HOME=/h", ServerTokenEnv + "=abc"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("empty_prefix_before_valid_token_is_stripped", func(t *testing.T) {
		got := AgyTerminalEnv([]string{ServerTokenEnv + "=", ServerTokenEnv + "=old", "HOME=/h"}, "abc")
		want := []string{ServerTokenEnv + "=old", "HOME=/h"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("does_not_mutate_caller_backing_array", func(t *testing.T) {
		backing := []string{"HOME=/h", "SENTINEL=keep"}
		got := AgyTerminalEnv(backing[:1], "abc")
		want := []string{"HOME=/h", ServerTokenEnv + "=abc"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		if backing[1] != "SENTINEL=keep" {
			t.Fatalf("caller backing array mutated: backing[1] = %q", backing[1])
		}
	})
}
