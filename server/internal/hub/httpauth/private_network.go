package httpauth

import "net/http"

// PrivateNetworkOnly refuses every request the Hub classifies as public when office network mode is on.
// Source classification and the security failure response stay with the Hub: forwarded headers and mesh verdicts
// carry deployment-specific meaning, while this middleware owns only the refusal rule and its stable code.
func PrivateNetworkOnly(enabled bool, sourcePublic func(*http.Request) bool, reject func(http.ResponseWriter, *http.Request), next http.Handler) http.Handler {
	if !enabled {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sourcePublic(r) {
			reject(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// PrivateNetworkOnlyCode is the stable API error code for a refused public source.
const PrivateNetworkOnlyCode = "private_network_only"
