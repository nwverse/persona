package db

import "testing"

func TestHubSendPoolLimitFromEnv(t *testing.T) {
	cases := []struct {
		name string
		env  string
		want int32
	}{
		{name: "default", env: "", want: 4},
		{name: "custom", env: "6", want: 6},
		{name: "clamped", env: "99", want: 16},
		{name: "non-positive fallback", env: "0", want: 4},
		{name: "invalid fallback", env: "bad", want: 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PERSONA_HUB_DB_SEND_CONNS", tc.env)
			if got := HubSendPoolLimitFromEnv(); got != tc.want {
				t.Fatalf("HubSendPoolLimitFromEnv() = %d, want %d", got, tc.want)
			}
		})
	}
}
